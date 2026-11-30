// Package alarms реализует чистовую подсистему таймеров и будильников (alarmd)
// для OpenQuasar в соответствии со спецификацией оригинального Quasar.
package alarms

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/led"

	"openquasar/client/adapters"
)

// TimerInfo описывает активный таймер или будильник.
type TimerInfo struct {
	ID               string `json:"id"`
	Kind             string `json:"kind,omitempty"`
	DurationSec      int    `json:"duration"`
	RemainingSec     int    `json:"remaining"`
	Label            string `json:"label,omitempty"`
	Paused           bool   `json:"paused,omitempty"`
	CurrentlyPlaying bool   `json:"currently_playing"`
	TargetTime       string `json:"target_time,omitempty"`
	DaysOfWeek       []int  `json:"days_of_week,omitempty"`
	Timezone         string `json:"timezone,omitempty"`
}

// MissedAlert records a persisted timer or one-shot alarm whose deadline passed
// while the manager was offline. Policy: expired timers and one-shot alarms are
// not rung retroactively on restart; they are surfaced via MissedAlerts until dismissed.
type MissedAlert struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	Label     string    `json:"label,omitempty"`
	ExpiredAt time.Time `json:"expired_at"`
}

// TimerManager управляет таймерами, обратным отсчетом и звуковой тревогой при завершении.
type TimerManager struct {
	audio            adapters.AudioAdapter
	stream           adapters.AudioStreamAdapter
	led              hal.LedController
	lg               *log.Logger
	persistPath      string
	mu               sync.Mutex
	timers           map[string]*timerItem
	alarms           map[string]*alarmItem
	missed           []MissedAlert
	ringQueue        []ringItem
	activeRingID     string
	ringing          bool
	ringStop         context.CancelFunc
	nextID           int
	persistErr       error
	ringGeneration   uint64
	ringWorker       sync.Mutex
	ringWG           sync.WaitGroup
	onChange         func()
	onRingFocus      func() func()
	releaseRingFocus func()
	closed           bool
}

// SetOnChange registers a callback invoked outside TimerManager's lock when timers
// or alarms are created, modified, fired, cancelled, or stopped ringing.
func (m *TimerManager) SetOnChange(fn func()) {
	m.mu.Lock()
	m.onChange = fn
	m.mu.Unlock()
}

// SetOnRingFocus registers an audio-focus hook called before ringing starts.
// The returned release function (if non-nil) is invoked once after ringing
// ends or all queued alarms finish, without holding TimerManager's lock.
func (m *TimerManager) SetOnRingFocus(fn func() func()) {
	m.mu.Lock()
	m.onRingFocus = fn
	m.mu.Unlock()
}

type ringItem struct {
	id      string
	label   string
	isAlarm bool
}

type timerItem struct {
	id          string
	durationSec int
	deadline    time.Time
	paused      bool
	pauseRemain time.Duration
	label       string
	seq         uint64
	timer       *time.Timer
}

type alarmItem struct {
	id         string
	hours      int
	minutes    int
	daysOfWeek []int
	timezone   string
	targetTime time.Time
	label      string
	seq        uint64
	timer      *time.Timer
}

type PersistedTimer struct {
	ID             string    `json:"id"`
	DurationSec    int       `json:"duration_sec"`
	Deadline       time.Time `json:"deadline"`
	Label          string    `json:"label"`
	Paused         bool      `json:"paused,omitempty"`
	PauseRemainSec int       `json:"pause_remain_sec,omitempty"`
}

type PersistedAlarm struct {
	ID         string    `json:"id"`
	Hours      int       `json:"hours"`
	Minutes    int       `json:"minutes"`
	DaysOfWeek []int     `json:"days_of_week,omitempty"`
	Timezone   string    `json:"timezone,omitempty"`
	TargetTime time.Time `json:"target_time"`
	Label      string    `json:"label"`
}

type PersistedState struct {
	Timers       []PersistedTimer `json:"timers"`
	Alarms       []PersistedAlarm `json:"alarms"`
	MissedAlerts []MissedAlert    `json:"missed_alerts,omitempty"`
}

var knownIDPrefixes = []string{"timer_", "alarm_rec_", "alarm_", "snooze_"}

func (m *TimerManager) advanceNextIDLocked(id string) {
	for _, prefix := range knownIDPrefixes {
		if strings.HasPrefix(id, prefix) {
			if n, err := strconv.Atoi(strings.TrimPrefix(id, prefix)); err == nil && n >= m.nextID {
				m.nextID = n + 1
			}
			return
		}
	}
}

func (m *TimerManager) idInUseLocked(id string) bool {
	if _, ok := m.timers[id]; ok {
		return true
	}
	if _, ok := m.alarms[id]; ok {
		return true
	}
	if m.ringing && m.activeRingID == id {
		return true
	}
	for _, q := range m.ringQueue {
		if q.id == id {
			return true
		}
	}
	return false
}

func (m *TimerManager) nextFreeIDLocked(prefix string) string {
	for {
		if m.nextID < 1 {
			m.nextID = 1
		}
		candidate := fmt.Sprintf("%s%d", prefix, m.nextID)
		m.nextID++
		if !m.idInUseLocked(candidate) {
			return candidate
		}
	}
}

func NewTimerManager(
	audio adapters.AudioAdapter,
	stream adapters.AudioStreamAdapter,
	led hal.LedController,
	lg *log.Logger,
) *TimerManager {
	if lg == nil {
		lg = log.Default()
	}
	return &TimerManager{
		audio:       audio,
		stream:      stream,
		led:         led,
		lg:          lg,
		persistPath: "",
		timers:      make(map[string]*timerItem),
		alarms:      make(map[string]*alarmItem),
		nextID:      1,
	}
}

// Persistence is opt-in. Missing initial files are normal; corrupt files are errors.
func (m *TimerManager) SetPersistPath(path string) error {
	m.mu.Lock()
	m.persistPath = path
	m.mu.Unlock()
	return m.Load()
}

func (m *TimerManager) PersistenceError() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.persistErr
}

func (m *TimerManager) saveLocked() {
	m.persistErr = m.writeLocked()
	if m.persistErr != nil {
		m.lg.Printf("[alarmd] persistence: %v", m.persistErr)
	}
}

func (m *TimerManager) writeLocked() error {
	if m.persistPath == "" {
		return nil
	}
	state := PersistedState{
		Timers:       make([]PersistedTimer, 0, len(m.timers)),
		Alarms:       make([]PersistedAlarm, 0, len(m.alarms)),
		MissedAlerts: append([]MissedAlert(nil), m.missed...),
	}

	for _, it := range m.timers {
		pauseSec := 0
		if it.paused {
			pauseSec = int(math.Ceil(it.pauseRemain.Seconds()))
			if pauseSec <= 0 {
				pauseSec = 1
			}
		}
		state.Timers = append(state.Timers, PersistedTimer{
			ID:             it.id,
			DurationSec:    it.durationSec,
			Deadline:       it.deadline,
			Label:          it.label,
			Paused:         it.paused,
			PauseRemainSec: pauseSec,
		})
	}

	for _, a := range m.alarms {
		state.Alarms = append(state.Alarms, PersistedAlarm{
			ID:         a.id,
			Hours:      a.hours,
			Minutes:    a.minutes,
			DaysOfWeek: a.daysOfWeek,
			Timezone:   a.timezone,
			TargetTime: a.targetTime,
			Label:      a.label,
		})
	}

	sort.Slice(state.Timers, func(i, j int) bool { return state.Timers[i].ID < state.Timers[j].ID })
	sort.Slice(state.Alarms, func(i, j int) bool { return state.Alarms[i].ID < state.Alarms[j].ID })

	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(m.persistPath), ".alarms-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), m.persistPath)
}

func (m *TimerManager) MissedAlerts() []MissedAlert {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.missed) == 0 {
		return nil
	}
	out := make([]MissedAlert, len(m.missed))
	copy(out, m.missed)
	return out
}

func (m *TimerManager) DismissMissedAlerts() int {
	m.mu.Lock()
	n := len(m.missed)
	if n == 0 {
		m.mu.Unlock()
		return 0
	}
	m.missed = nil
	m.saveLocked()
	cb := m.onChange
	m.mu.Unlock()
	if cb != nil {
		cb()
	}
	return n
}

func (m *TimerManager) Load() (err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	defer func() { m.persistErr = err }()
	if m.closed {
		return fmt.Errorf("timer manager closed")
	}
	if m.persistPath == "" {
		return nil
	}
	data, err := os.ReadFile(m.persistPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}

	var state PersistedState
	// Попытка разобрать новый формат { "timers": [...], "alarms": [...] }
	if errState := json.Unmarshal(data, &state); errState != nil || (len(state.Timers) == 0 && len(state.Alarms) == 0 && len(state.MissedAlerts) == 0) {
		// Совместимость со старым форматом: плоский массив []PersistedTimer (OQ-A10)
		var list []PersistedTimer
		if errLegacy := json.Unmarshal(data, &list); errLegacy == nil {
			state.Timers = list
		} else if errState != nil {
			return errState
		}
	}

	for _, it := range m.timers {
		it.seq++
		if it.timer != nil {
			it.timer.Stop()
		}
	}
	for _, it := range m.alarms {
		it.seq++
		if it.timer != nil {
			it.timer.Stop()
		}
	}
	m.timers = make(map[string]*timerItem)
	m.alarms = make(map[string]*alarmItem)
	m.missed = append([]MissedAlert(nil), state.MissedAlerts...)

	now := time.Now()
	prunedExpired := false

	// Восстановление таймеров
	for _, p := range state.Timers {
		if p.ID == "" || p.DurationSec <= 0 {
			continue
		}
		m.advanceNextIDLocked(p.ID)

		it := &timerItem{
			id:          p.ID,
			durationSec: p.DurationSec,
			deadline:    p.Deadline,
			label:       p.Label,
		}

		if p.Paused {
			// OQ-A10: корректное восстановление паузы и оставшегося времени
			it.paused = true
			remSec := p.PauseRemainSec
			if remSec <= 0 {
				remSec = p.DurationSec
			}
			it.pauseRemain = time.Duration(remSec) * time.Second
			it.deadline = now.Add(it.pauseRemain)
			m.timers[it.id] = it
			// Таймер на паузе — не запускаем AfterFunc
		} else {
			rem := p.Deadline.Sub(now)
			if rem <= 0 {
				m.missed = append(m.missed, MissedAlert{
					ID:        p.ID,
					Kind:      "timer",
					Label:     p.Label,
					ExpiredAt: p.Deadline,
				})
				prunedExpired = true
				continue
			}
			it.seq++
			seq := it.seq
			id := it.id
			it.timer = time.AfterFunc(rem, func() { m.onTimerFired(id, it, seq) })
			m.timers[it.id] = it
		}
	}

	// Восстановление будильников (OQ-A36)
	for _, a := range state.Alarms {
		if a.ID == "" {
			continue
		}
		m.advanceNextIDLocked(a.ID)
		item := &alarmItem{
			id:         a.ID,
			hours:      a.Hours,
			minutes:    a.Minutes,
			daysOfWeek: a.DaysOfWeek,
			timezone:   a.Timezone,
			targetTime: a.TargetTime,
			label:      a.Label,
		}
		target := a.TargetTime
		if len(a.DaysOfWeek) > 0 {
			target = calculateNextTrigger(a.Hours, a.Minutes, a.DaysOfWeek, a.Timezone, now)
			item.targetTime = target
		}
		rem := target.Sub(now)
		if rem <= 0 {
			m.missed = append(m.missed, MissedAlert{
				ID:        a.ID,
				Kind:      "alarm",
				Label:     a.Label,
				ExpiredAt: target,
			})
			prunedExpired = true
			continue
		}
		item.seq++
		seq := item.seq
		id := item.id
		item.timer = time.AfterFunc(rem, func() { m.onAlarmFired(id, item, seq) })
		m.alarms[item.id] = item
	}

	for _, ma := range m.missed {
		m.advanceNextIDLocked(ma.ID)
	}
	if prunedExpired {
		return m.writeLocked()
	}
	return nil
}

// SetTimer создает и запускает новый таймер на durationSec секунд.
func (m *TimerManager) SetTimer(durationSec int, label string) string {
	return m.SetTimerWithID("", durationSec, label)
}

// SetTimerWithID создает или заменяет таймер с фиксированным ID (из директивы timer_set_directive).
func (m *TimerManager) SetTimerWithID(id string, durationSec int, label string) string {
	if durationSec <= 0 {
		durationSec = 60
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return ""
	}
	if id == "" {
		id = m.nextFreeIDLocked("timer_")
	} else {
		m.advanceNextIDLocked(id)
	}
	if old, exists := m.timers[id]; exists {
		old.seq++
		if old.timer != nil {
			old.timer.Stop()
		}
	}

	item := &timerItem{
		id:          id,
		durationSec: durationSec,
		deadline:    time.Now().Add(time.Duration(durationSec) * time.Second),
		label:       label,
		seq:         1,
	}

	seq := item.seq
	item.timer = time.AfterFunc(time.Duration(durationSec)*time.Second, func() {
		m.onTimerFired(id, item, seq)
	})

	m.timers[id] = item
	m.saveLocked()
	cb := m.onChange
	m.lg.Printf("[alarmd] timer set: id=%s, duration=%ds, label=%q", id, durationSec, label)
	m.mu.Unlock()
	if cb != nil {
		cb()
	}
	return id
}

// PauseTimer ставит таймер на паузу с сохранением оставшегося времени (OQ-A10).
func (m *TimerManager) PauseTimer(id string) bool {
	m.mu.Lock()
	item, exists := m.timers[id]
	if !exists || item.paused {
		m.mu.Unlock()
		return false
	}

	item.seq++
	if item.timer != nil {
		item.timer.Stop()
	}
	rem := time.Until(item.deadline)
	if rem < 0 {
		rem = 0
	}
	item.paused = true
	item.pauseRemain = rem
	m.saveLocked()
	cb := m.onChange
	m.lg.Printf("[alarmd] timer paused: id=%s, remaining=%v", id, rem)
	m.mu.Unlock()
	if cb != nil {
		cb()
	}
	return true
}

// ResumeTimer возобновляет отсчет времени таймера с паузы (OQ-A10).
func (m *TimerManager) ResumeTimer(id string) bool {
	m.mu.Lock()
	item, exists := m.timers[id]
	if !exists || !item.paused {
		m.mu.Unlock()
		return false
	}

	rem := item.pauseRemain
	if rem <= 0 {
		rem = time.Second
	}
	item.paused = false
	item.deadline = time.Now().Add(rem)
	item.seq++
	seq := item.seq
	item.timer = time.AfterFunc(rem, func() {
		m.onTimerFired(id, item, seq)
	})
	m.saveLocked()
	cb := m.onChange
	m.lg.Printf("[alarmd] timer resumed: id=%s, deadline=%v", id, item.deadline)
	m.mu.Unlock()
	if cb != nil {
		cb()
	}
	return true
}

// SetAlarm планирует будильник на абсолютное время targetTime.
func (m *TimerManager) SetAlarm(targetTime time.Time, label string) string {
	return m.SetAlarmWithID("", targetTime, label)
}

// SetAlarmWithID ставит будильник с серверным ID (alarm_id из директивы):
// сохраняет абсолютное время будильника БЕЗ искусственного ограничения до 7 дней (OQ-A12).
func (m *TimerManager) SetAlarmWithID(id string, targetTime time.Time, label string) string {
	dur := time.Until(targetTime)
	if dur <= 0 {
		return ""
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return ""
	}
	if id == "" {
		id = m.nextFreeIDLocked("alarm_")
	} else {
		m.advanceNextIDLocked(id)
	}
	if old, exists := m.alarms[id]; exists {
		old.seq++
		if old.timer != nil {
			old.timer.Stop()
		}
	}

	if label == "" {
		label = "Будильник"
	}

	item := &alarmItem{
		id:         id,
		hours:      targetTime.Hour(),
		minutes:    targetTime.Minute(),
		targetTime: targetTime,
		label:      label,
		seq:        1,
	}

	seq := item.seq
	item.timer = time.AfterFunc(dur, func() {
		m.onAlarmFired(id, item, seq)
	})

	m.alarms[id] = item
	m.saveLocked()
	cb := m.onChange
	m.lg.Printf("[alarmd] alarm set with id: id=%s, target=%s, label=%q", id, targetTime.Format(time.RFC3339), label)
	m.mu.Unlock()
	if cb != nil {
		cb()
	}
	return id
}

// SetRecurringAlarm настраивает повторяющийся будильник по дням недели и часовому поясу (OQ-A36).
func (m *TimerManager) SetRecurringAlarm(id string, hours, minutes int, daysOfWeek []int, tz string, label string) (string, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return "", errors.New("timer manager closed")
	}
	if id == "" {
		id = m.nextFreeIDLocked("alarm_rec_")
	} else {
		m.advanceNextIDLocked(id)
	}
	if old, exists := m.alarms[id]; exists {
		old.seq++
		if old.timer != nil {
			old.timer.Stop()
		}
	}
	if label == "" {
		label = "Повторяющийся будильник"
	}

	now := time.Now()
	next := calculateNextTrigger(hours, minutes, daysOfWeek, tz, now)
	dur := time.Until(next)

	item := &alarmItem{
		id:         id,
		hours:      hours,
		minutes:    minutes,
		daysOfWeek: append([]int(nil), daysOfWeek...),
		timezone:   tz,
		targetTime: next,
		label:      label,
		seq:        1,
	}

	seq := item.seq
	item.timer = time.AfterFunc(dur, func() {
		m.onAlarmFired(id, item, seq)
	})

	m.alarms[id] = item
	m.saveLocked()
	cb := m.onChange
	m.lg.Printf("[alarmd] recurring alarm set: id=%s, next=%s, days=%v, tz=%s", id, next.Format(time.RFC3339), daysOfWeek, tz)
	m.mu.Unlock()
	if cb != nil {
		cb()
	}
	return id, nil
}

// Snooze откладывает текущий или указанный будильник на durationSec секунд (OQ-A36).
func (m *TimerManager) Snooze(id string, durationSec int) bool {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return false
	}

	targetID := strings.TrimSpace(id)
	origLabel := ""
	found := false

	if targetID == "" {
		if !m.ringing {
			m.mu.Unlock()
			return false
		}
		targetID = m.activeRingID
		found = true
	} else {
		if m.ringing && m.activeRingID == targetID {
			found = true
		}
		if a, ok := m.alarms[targetID]; ok {
			origLabel = a.label
			found = true
		}
		if tItem, ok := m.timers[targetID]; ok {
			origLabel = tItem.label
			found = true
		}
		for _, q := range m.ringQueue {
			if q.id == targetID {
				if origLabel == "" {
					origLabel = q.label
				}
				found = true
				break
			}
		}
	}
	if !found {
		m.mu.Unlock()
		return false
	}

	if durationSec <= 0 {
		durationSec = 10 * 60 // 10 минут
	}

	if len(m.ringQueue) > 0 && targetID != "" {
		filtered := m.ringQueue[:0]
		for _, q := range m.ringQueue {
			if q.id != targetID {
				filtered = append(filtered, q)
			}
		}
		m.ringQueue = filtered
	}
	if m.ringing && (id == "" || m.activeRingID == targetID) {
		m.stopRingingLocked()
	}

	snoozeID := m.nextFreeIDLocked("snooze_")
	label := "Отложенный будильник"
	if origLabel != "" && !strings.HasPrefix(origLabel, "Отложен") {
		label = "Отложенный: " + origLabel
	}
	snoozeDeadline := time.Now().Add(time.Duration(durationSec) * time.Second)

	item := &timerItem{
		id:          snoozeID,
		durationSec: durationSec,
		deadline:    snoozeDeadline,
		label:       label,
		seq:         1,
	}
	seq := item.seq
	item.timer = time.AfterFunc(time.Duration(durationSec)*time.Second, func() {
		m.onTimerFired(snoozeID, item, seq)
	})

	m.timers[snoozeID] = item
	m.saveLocked()
	cb := m.onChange
	m.lg.Printf("[alarmd] alarm snoozed: source=%s snooze_id=%s for %ds", targetID, snoozeID, durationSec)
	m.mu.Unlock()
	if cb != nil {
		cb()
	}
	return true
}

func calculateNextTrigger(hours, minutes int, daysOfWeek []int, tz string, now time.Time) time.Time {
	loc := time.Local
	if tz != "" {
		if l, err := time.LoadLocation(tz); err == nil {
			loc = l
		}
	}
	nowInLoc := now.In(loc)
	allowedDays := make(map[int]bool)
	for _, d := range daysOfWeek {
		allowedDays[d] = true
	}

	for dayOffset := 0; dayOffset <= 8; dayOffset++ {
		candidateDate := nowInLoc.AddDate(0, 0, dayOffset)
		candidate := time.Date(candidateDate.Year(), candidateDate.Month(), candidateDate.Day(),
			hours, minutes, 0, 0, loc)

		if candidate.Before(nowInLoc) || candidate.Equal(nowInLoc) {
			continue
		}

		weekday := int(candidate.Weekday())
		if weekday == 0 {
			weekday = 7 // Sunday = 7
		}

		if len(allowedDays) == 0 || allowedDays[weekday] {
			return candidate
		}
	}
	return nowInLoc.Add(24 * time.Hour)
}

// CancelTimer отменяет таймер или будильник по ID.
func (m *TimerManager) CancelTimer(id string) bool {
	m.mu.Lock()

	found := false
	if item, exists := m.timers[id]; exists {
		item.seq++
		if item.timer != nil {
			item.timer.Stop()
		}
		delete(m.timers, id)
		found = true
	}
	if item, exists := m.alarms[id]; exists {
		item.seq++
		if item.timer != nil {
			item.timer.Stop()
		}
		delete(m.alarms, id)
		found = true
	}

	// Удаляем из очереди ожидания звонка, если он там был
	filtered := m.ringQueue[:0]
	for _, q := range m.ringQueue {
		if q.id != id {
			filtered = append(filtered, q)
		}
	}
	m.ringQueue = filtered

	cb := m.onChange
	if found {
		m.saveLocked()
		m.lg.Printf("[alarmd] timer/alarm cancelled: id=%s", id)
	}
	m.mu.Unlock()
	if found && cb != nil {
		cb()
	}
	return found
}

// CancelAllTimers отменяет все активные таймеры и будильники.
func (m *TimerManager) CancelAllTimers() int {
	m.mu.Lock()

	count := len(m.timers) + len(m.alarms)
	for id, item := range m.timers {
		item.seq++
		if item.timer != nil {
			item.timer.Stop()
		}
		delete(m.timers, id)
	}
	for id, item := range m.alarms {
		item.seq++
		if item.timer != nil {
			item.timer.Stop()
		}
		delete(m.alarms, id)
	}
	m.ringQueue = nil
	stopped := m.stopRingingLocked()
	m.saveLocked()
	cb := m.onChange
	m.lg.Printf("[alarmd] all timers/alarms cancelled (%d)", count)
	m.mu.Unlock()
	if (count > 0 || stopped) && cb != nil {
		cb()
	}
	return count
}

// StopRinging останавливает текущий звенящий сигнал будильника/таймера.
func (m *TimerManager) StopRinging() bool {
	m.mu.Lock()
	stopped := m.stopRingingLocked()
	cb := m.onChange
	m.mu.Unlock()
	if stopped && cb != nil {
		cb()
	}
	return stopped
}

func (m *TimerManager) stopRingingLocked() bool {
	if !m.ringing {
		return false
	}
	m.ringGeneration++
	if m.ringStop != nil {
		m.ringStop()
		m.ringStop = nil
	}
	if len(m.ringQueue) > 0 && !m.closed {
		next := m.ringQueue[0]
		m.ringQueue = m.ringQueue[1:]
		m.startRingingLocked(next.id, next.label)
		m.lg.Printf("[alarmd] current alarm ringing stopped; advancing queue to id=%s", next.id)
		return true
	}
	m.ringing = false
	m.activeRingID = ""
	if m.led != nil {
		_ = m.led.SetState(string(led.StateOff))
	}
	m.lg.Printf("[alarmd] current alarm ringing stopped")
	return true
}

// IsRinging возвращает true, если прямо сейчас звенит таймер или будильник.
func (m *TimerManager) IsRinging() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ringing
}

// ActiveRingID returns the ID of the currently ringing timer or alarm, or empty if silent.
func (m *TimerManager) ActiveRingID() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.ringing {
		return ""
	}
	return m.activeRingID
}

// ActiveTimers возвращает список активных таймеров для формирования device_state.
func (m *TimerManager) ActiveTimers() []TimerInfo {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()
	res := make([]TimerInfo, 0, len(m.timers)+len(m.alarms))
	for _, it := range m.timers {
		rem := 0
		if !it.paused {
			d := it.deadline.Sub(now)
			if d > 0 {
				rem = int(d.Seconds())
			}
		} else {
			rem = int(it.pauseRemain.Seconds())
		}
		res = append(res, TimerInfo{
			ID:               it.id,
			Kind:             "timer",
			DurationSec:      it.durationSec,
			RemainingSec:     rem,
			Label:            it.label,
			Paused:           it.paused,
			CurrentlyPlaying: m.ringing && m.activeRingID == it.id,
			TargetTime:       it.deadline.Format(time.RFC3339),
		})
	}
	for _, a := range m.alarms {
		rem := 0
		d := a.targetTime.Sub(now)
		if d > 0 {
			rem = int(d.Seconds())
		}
		res = append(res, TimerInfo{
			ID:               a.id,
			Kind:             "alarm",
			DurationSec:      rem,
			RemainingSec:     rem,
			Label:            a.label,
			CurrentlyPlaying: m.ringing && m.activeRingID == a.id,
			TargetTime:       a.targetTime.Format(time.RFC3339),
			DaysOfWeek:       append([]int(nil), a.daysOfWeek...),
			Timezone:         a.timezone,
		})
	}
	sort.Slice(res, func(i, j int) bool { return res[i].ID < res[j].ID })
	return res
}

func (m *TimerManager) onTimerFired(id string, expected *timerItem, seq uint64) {
	m.mu.Lock()
	if m.closed || m.timers[id] != expected || expected.paused || expected.seq != seq {
		m.mu.Unlock()
		return
	}
	delete(m.timers, id)
	m.saveLocked()
	cb := m.onChange

	// OQ-A11: Очередь звонков — если уже звенит другой таймер, этот НЕ теряется
	if m.ringing {
		m.ringQueue = append(m.ringQueue, ringItem{id: id, label: expected.label, isAlarm: false})
		m.lg.Printf("[alarmd] TIMER EXPIRED during active ring: id=%s queued (queue size: %d)", id, len(m.ringQueue))
		m.mu.Unlock()
		if cb != nil {
			cb()
		}
		return
	}

	m.startRingingLocked(id, expected.label)
	m.mu.Unlock()
	if cb != nil {
		cb()
	}
}

func (m *TimerManager) onAlarmFired(id string, expected *alarmItem, seq uint64) {
	m.mu.Lock()
	if m.closed || m.alarms[id] != expected || expected.seq != seq {
		m.mu.Unlock()
		return
	}

	if len(expected.daysOfWeek) > 0 {
		nextTarget := calculateNextTrigger(expected.hours, expected.minutes, expected.daysOfWeek, expected.timezone, time.Now())
		expected.targetTime = nextTarget
		expected.seq++
		nextSeq := expected.seq
		rem := time.Until(nextTarget)
		expected.timer = time.AfterFunc(rem, func() { m.onAlarmFired(id, expected, nextSeq) })
	} else {
		delete(m.alarms, id)
	}
	m.saveLocked()
	cb := m.onChange

	// OQ-A11: Очередь звонков
	if m.ringing {
		m.ringQueue = append(m.ringQueue, ringItem{id: id, label: expected.label, isAlarm: true})
		m.lg.Printf("[alarmd] ALARM EXPIRED during active ring: id=%s queued (queue size: %d)", id, len(m.ringQueue))
		m.mu.Unlock()
		if cb != nil {
			cb()
		}
		return
	}

	m.startRingingLocked(id, expected.label)
	m.mu.Unlock()
	if cb != nil {
		cb()
	}
}

func (m *TimerManager) startRingingLocked(id, label string) {
	m.ringing = true
	m.activeRingID = id
	m.ringGeneration++
	generation := m.ringGeneration

	ctx, cancel := context.WithCancel(context.Background())
	m.ringStop = cancel
	m.ringWG.Add(1)

	m.lg.Printf("[alarmd] RINGING: id=%s (label: %q)", id, label)

	go func() {
		defer m.ringWG.Done()
		m.ringWorker.Lock()
		defer m.ringWorker.Unlock()
		if ctx.Err() != nil {
			return
		}
		m.mu.Lock()
		var acquireFocus func() func()
		if m.releaseRingFocus == nil && m.onRingFocus != nil {
			acquireFocus = m.onRingFocus
		}
		m.mu.Unlock()
		if acquireFocus != nil {
			if rel := acquireFocus(); rel != nil {
				m.mu.Lock()
				if m.closed || !m.ringing {
					m.mu.Unlock()
					rel()
					return
				}
				m.releaseRingFocus = rel
				m.mu.Unlock()
			}
		}
		defer func() {
			m.mu.Lock()
			var cb func()
			var relToCall func()
			notify := false
			if m.ringGeneration == generation {
				// OQ-A11: Проверяем очередь ожидающих звонков
				if len(m.ringQueue) > 0 && !m.closed {
					next := m.ringQueue[0]
					m.ringQueue = m.ringQueue[1:]
					m.startRingingLocked(next.id, next.label)
					cb = m.onChange
					m.mu.Unlock()
					if cb != nil {
						cb()
					}
					return
				}
				m.ringing = false
				m.activeRingID = ""
				m.ringStop = nil
				relToCall = m.releaseRingFocus
				m.releaseRingFocus = nil
				if m.led != nil {
					_ = m.led.SetState(string(led.StateOff))
				}
				cb = m.onChange
				notify = true
			} else if m.closed || !m.ringing {
				relToCall = m.releaseRingFocus
				m.releaseRingFocus = nil
			}
			m.mu.Unlock()
			if relToCall != nil {
				relToCall()
			}
			if notify && cb != nil {
				cb()
			}
		}()

		// Звучит максимум 60 секунд или пока пользователь не остановит
		alarmDeadline := time.After(60 * time.Second)
		chimePcm := generateAlarmChime()

		for {
			select {
			case <-ctx.Done():
				return
			case <-alarmDeadline:
				m.lg.Printf("[alarmd] alarm ringing auto-timeout (60s)")
				return
			default:
				if m.led != nil {
					_ = m.led.SetState(string(led.StateListening))
				}
				if m.stream != nil {
					playCtx, pCancel := context.WithTimeout(ctx, 3*time.Second)
					_ = m.stream.PlayAudioStream(playCtx, chimePcm, "audio/x-pcm;rate=48000;channels=2")
					pCancel()
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(300 * time.Millisecond):
				}
			}
		}
	}()
}

// Close stops owned workers without changing persisted timers.
func (m *TimerManager) Close() error {
	m.mu.Lock()
	m.closed = true
	for id, it := range m.timers {
		it.seq++
		if it.timer != nil {
			it.timer.Stop()
		}
		delete(m.timers, id)
	}
	for id, it := range m.alarms {
		it.seq++
		if it.timer != nil {
			it.timer.Stop()
		}
		delete(m.alarms, id)
	}
	m.ringQueue = nil
	m.stopRingingLocked()
	m.mu.Unlock()
	m.ringWG.Wait()
	return nil
}

// generateAlarmChime генерирует двухтональный пульсирующий звуковой сигнал таймера (587 Гц -> 880 Гц).
func generateAlarmChime() []byte {
	rate := 48000
	tone1Samples := rate * 120 / 1000                              // 120 мс
	tone2Samples := rate * 180 / 1000                              // 180 мс
	gapSamples := rate * 50 / 1000                                 // 50 мс
	totalSamples := (tone1Samples + gapSamples + tone2Samples) * 2 // Два импульса
	buf := make([]byte, totalSamples*4)                            // 16-бит стерео (4 байта на фрейм)

	offset := 0
	for pulse := 0; pulse < 2; pulse++ {
		// Тон 1: 587 Гц (D5)
		for i := 0; i < tone1Samples; i++ {
			phase := 2.0 * math.Pi * 587.0 * float64(i) / float64(rate)
			env := math.Sin(math.Pi * float64(i) / float64(tone1Samples)) // Hanning envelope
			sample := int16(env * 16000.0 * math.Sin(phase))
			offset = writeStereoSample(buf, offset, sample)
		}
		// Пауза
		for i := 0; i < gapSamples; i++ {
			offset = writeStereoSample(buf, offset, 0)
		}
		// Тон 2: 880 Гц (A5)
		for i := 0; i < tone2Samples; i++ {
			phase := 2.0 * math.Pi * 880.0 * float64(i) / float64(rate)
			env := math.Sin(math.Pi * float64(i) / float64(tone2Samples))
			sample := int16(env * 18000.0 * math.Sin(phase))
			offset = writeStereoSample(buf, offset, sample)
		}
	}
	return buf[:offset]
}

func writeStereoSample(buf []byte, offset int, sample int16) int {
	if offset+4 > len(buf) {
		return offset
	}
	buf[offset] = byte(sample)
	buf[offset+1] = byte(sample >> 8)
	buf[offset+2] = byte(sample)
	buf[offset+3] = byte(sample >> 8)
	return offset + 4
}
