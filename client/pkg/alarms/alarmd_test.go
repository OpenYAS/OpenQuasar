package alarms

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestTimerManager_Lifecycle(t *testing.T) {
	tm := NewTimerManager(nil, nil, nil, nil)

	// 1. Установка таймера
	id := tm.SetTimer(10, "Тестовый таймер")
	if id == "" {
		t.Fatalf("expected non-empty timer id")
	}

	active := tm.ActiveTimers()
	if len(active) != 1 {
		t.Fatalf("expected 1 active timer, got %d", len(active))
	}
	if active[0].ID != id {
		t.Errorf("expected timer id %s, got %s", id, active[0].ID)
	}
	if active[0].DurationSec != 10 {
		t.Errorf("expected duration 10, got %d", active[0].DurationSec)
	}

	// 2. Отмена таймера
	if !tm.CancelTimer(id) {
		t.Errorf("failed to cancel timer %s", id)
	}

	activeAfter := tm.ActiveTimers()
	if len(activeAfter) != 0 {
		t.Errorf("expected 0 active timers after cancel, got %d", len(activeAfter))
	}
}

func TestTimerManager_ExpirationAndStop(t *testing.T) {
	tm := NewTimerManager(nil, nil, nil, nil)

	// Устанавливаем таймер на 1 секунду
	id := tm.SetTimer(1, "Быстрый таймер")
	_ = id

	time.Sleep(1200 * time.Millisecond)

	if !tm.IsRinging() {
		t.Errorf("expected timer to be ringing after expiration")
	}

	// Остановка звонка
	if !tm.StopRinging() {
		t.Errorf("expected StopRinging to return true")
	}

	if tm.IsRinging() {
		t.Errorf("expected timer ringing to be stopped")
	}
}

func TestTimerManager_Persistence(t *testing.T) {
	tmpDir := t.TempDir()
	p := tmpDir + "/alarms.json"

	tm1 := NewTimerManager(nil, nil, nil, nil)
	tm1.SetPersistPath(p)

	id := tm1.SetTimer(300, "Чай")
	if id == "" {
		t.Fatalf("expected timer id")
	}

	// Создаем второй менеджер и загружаем состояние из того же файла
	tm2 := NewTimerManager(nil, nil, nil, nil)
	tm2.SetPersistPath(p)

	active := tm2.ActiveTimers()
	if len(active) != 1 {
		t.Fatalf("expected 1 active timer restored, got %d", len(active))
	}
	if active[0].ID != id || active[0].Label != "Чай" {
		t.Errorf("unexpected restored timer: %+v", active[0])
	}

	// Verify next issued timer ID does not collide with restored timer ID
	newID := tm2.SetTimer(120, "Кофе")
	if newID == id {
		t.Fatalf("tm2 issued occupied id %s", newID)
	}
}

func TestTimerManager_CancelledTimerDoesNotRing(t *testing.T) {
	tm := NewTimerManager(nil, nil, nil, nil)
	id := tm.SetTimer(1, "Отменяемый")
	if !tm.CancelTimer(id) {
		t.Fatalf("expected CancelTimer to succeed")
	}

	time.Sleep(1200 * time.Millisecond)

	if tm.IsRinging() {
		t.Fatal("cancelled timer must not start ringing")
	}
}

// TestTimerManager_PausePreservedAcrossRestart verifies OQ-A10:
// Поставленный на паузу таймер сохраняет статус паузы и оставшееся время при перезапуске,
// не исчезая и не начиная звонить преждевременно.
func TestTimerManager_PausePreservedAcrossRestart(t *testing.T) {
	tmpDir := t.TempDir()
	p := tmpDir + "/alarms.json"

	tm1 := NewTimerManager(nil, nil, nil, nil)
	tm1.SetPersistPath(p)

	id := tm1.SetTimer(300, "Пауза-Тест")
	if !tm1.PauseTimer(id) {
		t.Fatalf("expected PauseTimer to succeed")
	}

	active1 := tm1.ActiveTimers()
	if len(active1) != 1 || active1[0].RemainingSec <= 0 {
		t.Fatalf("unexpected active1: %+v", active1)
	}
	rem1 := active1[0].RemainingSec

	// Перезапуск: поднимаем новый менеджер с тем же файлом
	tm2 := NewTimerManager(nil, nil, nil, nil)
	tm2.SetPersistPath(p)

	active2 := tm2.ActiveTimers()
	if len(active2) != 1 {
		t.Fatalf("paused timer was lost on restart! active count = %d", len(active2))
	}
	if active2[0].ID != id {
		t.Errorf("expected id %s, got %s", id, active2[0].ID)
	}
	if active2[0].RemainingSec < rem1-2 || active2[0].RemainingSec > rem1+2 {
		t.Errorf("remaining seconds drifted: before=%d, after=%d", rem1, active2[0].RemainingSec)
	}

	// Возобновление работы после перезапуска
	if !tm2.ResumeTimer(id) {
		t.Fatalf("expected ResumeTimer to succeed after restart")
	}
}

// TestTimerManager_ConcurrentExpiringTimersQueue verifies OQ-A11:
// Если таймер срабатывает во время активного звонка другого таймера, он встает в очередь
// и начинает звонить после остановки первого, а не теряется навсегда.
func TestTimerManager_ConcurrentExpiringTimersQueue(t *testing.T) {
	tm := NewTimerManager(nil, nil, nil, nil)
	defer tm.Close()

	// Таймер 1 срабатывает через 200 мс
	tm.SetTimerWithID("t1", 1, "Первый")
	// Таймер 2 срабатывает через 400 мс (в период 60-сек окна звонка t1)
	tm.SetTimerWithID("t2", 1, "Второй")

	// Даем таймерам истечь
	deadline := time.Now().Add(3 * time.Second)
	for tm.ActiveRingID() == "" && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
	firstID := tm.ActiveRingID()
	if firstID != "t1" && firstID != "t2" {
		t.Fatalf("expected active ring id t1 or t2, got %q", firstID)
	}
	wantSecond := "t2"
	if firstID == "t2" {
		wantSecond = "t1"
	}
	// Ensure the second 1s timer has also expired and entered the queue.
	for time.Now().Before(deadline) {
		if len(tm.ActiveTimers()) == 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Первый звонок останавливаем
	if !tm.StopRinging() {
		t.Fatal("expected first StopRinging to return true")
	}

	// Благодаря очереди (OQ-A11) второй сработавший таймер должен сразу начать звонить под своим ID
	secondID := tm.ActiveRingID()
	if !tm.IsRinging() || secondID != wantSecond {
		t.Fatalf("expected queued timer %q to ring after stopping %q, got ringing=%v id=%q",
			wantSecond, firstID, tm.IsRinging(), secondID)
	}

	if !tm.StopRinging() {
		t.Fatal("expected second StopRinging to return true")
	}
	if tm.IsRinging() || tm.ActiveRingID() != "" {
		t.Fatalf("expected ringing stopped after clearing queue, got ringing=%v id=%q",
			tm.IsRinging(), tm.ActiveRingID())
	}
}

// TestTimerManager_FarFutureAlarm verifies OQ-A12:
// Будильник на дальнюю дату (например, 30 дней) не усекается до 7 дней.
func TestTimerManager_FarFutureAlarm(t *testing.T) {
	tm := NewTimerManager(nil, nil, nil, nil)
	defer tm.Close()

	target := time.Now().Add(30 * 24 * time.Hour)
	id := tm.SetAlarmWithID("alarm_far", target, "Отпуск")
	if id == "" {
		t.Fatalf("failed to set far future alarm")
	}

	active := tm.ActiveTimers()
	if len(active) != 1 {
		t.Fatalf("expected 1 active alarm, got %d", len(active))
	}

	// 30 дней ~ 2,592,000 секунд. Раньше было усечение до 604,800 сек (7 дней).
	if active[0].RemainingSec < 20*24*3600 {
		t.Fatalf("alarm was truncated! Remaining = %d seconds, expected ~30 days", active[0].RemainingSec)
	}
}

// TestTimerManager_RecurringAlarmsAndSnooze verifies OQ-A36:
// Повторяющиеся будильники по дням недели и откладывание будильника (snooze).
func TestTimerManager_RecurringAlarmsAndSnooze(t *testing.T) {
	tm := NewTimerManager(nil, nil, nil, nil)
	defer tm.Close()

	// 1. Повторяющийся будильник на 08:30 по будням (1..5)
	id, err := tm.SetRecurringAlarm("workdays", 8, 30, []int{1, 2, 3, 4, 5}, "Europe/Moscow", "Работа")
	if err != nil {
		t.Fatalf("SetRecurringAlarm: %v", err)
	}
	if id != "workdays" {
		t.Errorf("expected id workdays, got %s", id)
	}

	active := tm.ActiveTimers()
	if len(active) != 1 {
		t.Fatalf("expected 1 active recurring alarm, got %d", len(active))
	}

	// 2. Snooze (откладывание на 1 сек для проверки)
	if !tm.Snooze("workdays", 1) {
		t.Fatalf("expected Snooze to succeed")
	}

	ringing := false
	for i := 0; i < 40; i++ {
		if tm.IsRinging() {
			ringing = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !ringing {
		t.Fatalf("snoozed alarm should start ringing after snooze duration")
	}
	tm.StopRinging()
}

func TestTimerManager_OnChangeNotifiesOutsideLock(t *testing.T) {
	tm := NewTimerManager(nil, nil, nil, nil)
	defer tm.Close()

	changes := make(chan int, 16)
	tm.SetOnChange(func() {
		// Calling ActiveTimers and IsRinging from inside OnChange verifies no deadlock.
		_ = tm.IsRinging()
		changes <- len(tm.ActiveTimers())
	})

	id := tm.SetTimer(30, "Чай")
	if id == "" {
		t.Fatal("expected non-empty timer ID")
	}
	if !tm.PauseTimer(id) {
		t.Fatal("expected PauseTimer true")
	}
	if !tm.ResumeTimer(id) {
		t.Fatal("expected ResumeTimer true")
	}
	if !tm.CancelTimer(id) {
		t.Fatal("expected CancelTimer true")
	}

	got := make([]int, 0, 4)
	for i := 0; i < 4; i++ {
		select {
		case c := <-changes:
			got = append(got, c)
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for change #%d, got %v", i, got)
		}
	}
	if got[0] != 1 || got[3] != 0 {
		t.Fatalf("expected active counts [1 1 1 0], got %v", got)
	}
}

func TestTimerManager_SnoozePreservesRecurringAndRejectsUnknown(t *testing.T) {
	tm := NewTimerManager(nil, nil, nil, nil)
	defer tm.Close()

	if tm.Snooze("", 5) {
		t.Fatal("empty-id Snooze must fail when nothing is ringing")
	}
	if tm.Snooze("missing", 5) {
		t.Fatal("Snooze must reject unknown timer/alarm ID")
	}

	id, err := tm.SetRecurringAlarm("workdays", 8, 30, []int{1, 2, 3, 4, 5}, "Europe/Moscow", "Будни")
	if err != nil || id != "workdays" {
		t.Fatalf("SetRecurringAlarm failed: id=%q err=%v", id, err)
	}
	if !tm.Snooze("workdays", 60) {
		t.Fatal("Snooze on existing recurring alarm must succeed")
	}

	items := tm.ActiveTimers()
	if len(items) != 2 {
		t.Fatalf("expected both recurring alarm and snooze timer active, got %+v", items)
	}
	hasRecurring := false
	hasSnooze := false
	for _, it := range items {
		if it.ID == "workdays" && it.Kind == "alarm" {
			hasRecurring = true
		}
		if strings.HasPrefix(it.ID, "snooze_") && it.Kind == "timer" {
			hasSnooze = true
		}
	}
	if !hasRecurring || !hasSnooze {
		t.Fatalf("expected preserved recurring alarm + distinct snooze_* timer, got %+v", items)
	}
}

func TestTimerManager_LoadIDCollisionsAcrossPrefixes(t *testing.T) {
	p := filepath.Join(t.TempDir(), "alarms.json")
	future := time.Now().Add(2 * time.Hour)
	state := PersistedState{
		Timers: []PersistedTimer{
			{ID: "timer_4", DurationSec: 300, Deadline: future, Label: "T"},
			{ID: "snooze_9", DurationSec: 120, Deadline: future, Label: "S"},
		},
		Alarms: []PersistedAlarm{
			{ID: "alarm_6", Hours: future.Hour(), Minutes: future.Minute(), TargetTime: future, Label: "A"},
			{ID: "alarm_rec_12", Hours: 8, Minutes: 0, DaysOfWeek: []int{1, 2, 3}, TargetTime: future, Label: "R"},
		},
	}
	raw, _ := json.Marshal(state)
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	tm := NewTimerManager(nil, nil, nil, nil)
	defer tm.Close()
	if err := tm.SetPersistPath(p); err != nil {
		t.Fatal(err)
	}

	tID := tm.SetTimer(30, "new")
	aID := tm.SetAlarm(future, "new-a")
	recID, err := tm.SetRecurringAlarm("", 9, 0, []int{4}, "UTC", "new-r")
	if err != nil {
		t.Fatal(err)
	}
	if tID != "timer_13" || aID != "alarm_14" || recID != "alarm_rec_15" {
		t.Fatalf("unexpected generated IDs after mixed-prefix load: t=%q a=%q r=%q", tID, aID, recID)
	}

	// Pre-occupying the next number via explicit ID must be skipped by generator.
	if got := tm.SetTimerWithID("timer_16", 30, "fixed"); got != "timer_16" {
		t.Fatalf("SetTimerWithID returned %q", got)
	}
	if next := tm.SetTimer(30, "after-fixed"); next != "timer_17" {
		t.Fatalf("expected generator to skip occupied timer_16, got %q", next)
	}
}

func TestTimerManager_StaleCallbackIgnoredAfterPauseAndResume(t *testing.T) {
	tm := NewTimerManager(nil, nil, nil, nil)
	defer tm.Close()

	id := tm.SetTimer(60, "Tea")
	tm.mu.Lock()
	it := tm.timers[id]
	oldSeq := it.seq
	tm.mu.Unlock()

	if !tm.PauseTimer(id) {
		t.Fatal("PauseTimer failed")
	}
	// Stale pre-pause timer callback arriving right after Pause must be ignored.
	tm.onTimerFired(id, it, oldSeq)
	if tm.IsRinging() || len(tm.ActiveTimers()) != 1 {
		t.Fatalf("stale pre-pause callback corrupted state: ringing=%v active=%+v", tm.IsRinging(), tm.ActiveTimers())
	}

	if !tm.ResumeTimer(id) {
		t.Fatal("ResumeTimer failed")
	}
	// Pre-resume sequence is still stale even after Resume reused the same timerItem pointer.
	tm.onTimerFired(id, it, oldSeq)
	if tm.IsRinging() || len(tm.ActiveTimers()) != 1 {
		t.Fatalf("stale pre-resume callback corrupted state: ringing=%v active=%+v", tm.IsRinging(), tm.ActiveTimers())
	}

	tm.mu.Lock()
	curSeq := it.seq
	tm.mu.Unlock()
	tm.onTimerFired(id, it, curSeq)
	if !tm.IsRinging() || tm.ActiveRingID() != id {
		t.Fatalf("current callback must trigger ringing for %s, got ringing=%v id=%q", id, tm.IsRinging(), tm.ActiveRingID())
	}
}

func TestTimerManager_PersistenceErrorAndMissedAlertsOnRestart(t *testing.T) {
	p := filepath.Join(t.TempDir(), "alarms.json")
	past := time.Now().Add(-5 * time.Minute)
	future := time.Now().Add(2 * time.Hour)
	state := PersistedState{
		Timers: []PersistedTimer{
			{ID: "timer_1", DurationSec: 60, Deadline: past, Label: "Яйца"},
		},
		Alarms: []PersistedAlarm{
			{ID: "alarm_2", Hours: past.Hour(), Minutes: past.Minute(), TargetTime: past, Label: "Разовый"},
			{ID: "alarm_rec_3", Hours: 8, Minutes: 15, DaysOfWeek: []int{1, 3, 5}, TargetTime: future, Label: "Будний"},
		},
	}
	raw, _ := json.Marshal(state)
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	tm1 := NewTimerManager(nil, nil, nil, nil)
	if err := tm1.SetPersistPath(p); err != nil {
		t.Fatalf("SetPersistPath: %v", err)
	}
	if tm1.IsRinging() {
		t.Fatal("expired offline alerts must not auto-ring on startup")
	}
	if active := tm1.ActiveTimers(); len(active) != 1 || active[0].ID != "alarm_rec_3" {
		t.Fatalf("expected only recurring alarm active, got %+v", active)
	}
	if missed := tm1.MissedAlerts(); len(missed) != 2 {
		t.Fatalf("expected 2 missed alerts recorded, got %+v", missed)
	}
	_ = tm1.Close()

	// Missed alerts stay surfaced across another restart until explicitly dismissed.
	tm2 := NewTimerManager(nil, nil, nil, nil)
	defer tm2.Close()
	if err := tm2.SetPersistPath(p); err != nil {
		t.Fatal(err)
	}
	if missed := tm2.MissedAlerts(); len(missed) != 2 {
		t.Fatalf("expected 2 missed alerts preserved across restart, got %+v", missed)
	}
	if dismissed := tm2.DismissMissedAlerts(); dismissed != 2 || len(tm2.MissedAlerts()) != 0 {
		t.Fatalf("expected 2 dismissed, remaining=%+v", tm2.MissedAlerts())
	}

	// Persistence write errors must be recorded honestly via PersistenceError.
	tmErr := NewTimerManager(nil, nil, nil, nil)
	defer tmErr.Close()
	badPath := filepath.Join(t.TempDir(), "missing_parent", "sub", "alarms.json")
	if err := tmErr.SetPersistPath(badPath); err != nil {
		t.Fatalf("missing initial file is non-fatal, got %v", err)
	}
	tmErr.SetTimer(30, "test")
	if tmErr.PersistenceError() == nil {
		t.Fatal("expected non-nil PersistenceError when write directory does not exist")
	}
}

func TestTimerManager_RingFocusSuspendsOnceAcrossQueueAndRestoresOnStop(t *testing.T) {
	tm := NewTimerManager(nil, nil, nil, nil)
	defer tm.Close()

	var acquired, released atomic.Int32
	tm.SetOnRingFocus(func() func() {
		acquired.Add(1)
		return func() {
			released.Add(1)
		}
	})

	tm.SetTimerWithID("t1", 1, "First")
	tm.SetTimerWithID("t2", 1, "Second")

	deadline := time.Now().Add(3 * time.Second)
	for (tm.ActiveRingID() == "" || len(tm.ActiveTimers()) > 0) && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
	if !tm.IsRinging() {
		t.Fatal("expected ringing after timers expired")
	}
	// Focus acquired once while first rings and second waits in queue.
	for acquired.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if acquired.Load() != 1 || released.Load() != 0 {
		t.Fatalf("expected acquired=1 released=0 on first ring, got acquired=%d released=%d", acquired.Load(), released.Load())
	}

	// Stopping first timer advances to second queued timer without dropping/re-acquiring focus.
	if !tm.StopRinging() {
		t.Fatal("expected first StopRinging true")
	}
	time.Sleep(50 * time.Millisecond)
	if !tm.IsRinging() || released.Load() != 0 || acquired.Load() != 1 {
		t.Fatalf("expected focus retained across queued alarm transition, got ringing=%v acq=%d rel=%d",
			tm.IsRinging(), acquired.Load(), released.Load())
	}

	// Stopping final queued alarm releases focus exactly once.
	if !tm.StopRinging() {
		t.Fatal("expected second StopRinging true")
	}
	for released.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if acquired.Load() != 1 || released.Load() != 1 {
		t.Fatalf("expected acquired=1 released=1 after final stop, got acquired=%d released=%d", acquired.Load(), released.Load())
	}
}
