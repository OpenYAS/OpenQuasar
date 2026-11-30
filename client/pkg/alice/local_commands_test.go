package alice

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"openquasar/client/adapters"
	"openquasar/client/pkg/alarms"
	"openquasar/client/pkg/bluetooth"
	"openquasar/client/pkg/media"
	"openquasar/client/pkg/skills"
	"openquasar/compatibility/uniproxy"
)

func TestLocalVoiceCommands_TimersAlarmsRemindersVolume(t *testing.T) {
	audio := &testAudio{vol: 40}
	tm := alarms.NewTimerManager(nil, nil, nil, nil)
	defer tm.Close()

	coord := NewCoordinator(nil, audio, nil, nil, discardLoggerForTest())
	coord.SetTimerManager(tm)
	coord.SetTTSProvider("none")
	coord.SetAssistantPolicy(AssistantPolicy{Mode: LocalCommands})
	ctx := context.Background()

	// Exact volume (scale 0..10 and percent) + speaker mute/unmute
	if reply, err := coord.Ask(ctx, "поставь громкость семь"); err != nil || audio.vol != 70 || !strings.Contains(reply, "Громкость 7") {
		t.Fatalf("word volume failed: vol=%d reply=%q err=%v", audio.vol, reply, err)
	}
	if reply, err := coord.Ask(ctx, "громкость на 25 процентов"); err != nil || audio.vol != 25 || !strings.Contains(reply, "Громкость 2") {
		t.Fatalf("percent volume failed: vol=%d reply=%q err=%v", audio.vol, reply, err)
	}
	if reply, err := coord.Ask(ctx, "выключи звук"); err != nil || audio.vol != 0 || reply != "Звук выключен" {
		t.Fatalf("mute volume failed: vol=%d reply=%q err=%v", audio.vol, reply, err)
	}
	if reply, err := coord.Ask(ctx, "включи звук"); err != nil || audio.vol != 25 || reply != "Звук включен" {
		t.Fatalf("unmute restore failed: vol=%d reply=%q err=%v", audio.vol, reply, err)
	}

	// Timer with Russian number words and reminder with label
	if reply, err := coord.Ask(ctx, "поставь таймер на пять минут паста"); err != nil || !strings.Contains(reply, "5 мин") {
		t.Fatalf("word timer failed: reply=%q err=%v", reply, err)
	}
	if reply, err := coord.Ask(ctx, "напомни через полчаса выключить духовку"); err != nil || !strings.Contains(reply, "30 мин") {
		t.Fatalf("reminder failed: reply=%q err=%v", reply, err)
	}

	items := tm.ActiveTimers()
	if len(items) != 2 {
		t.Fatalf("expected 2 timers/reminders, got %+v", items)
	}
	hasPasta, hasOven := false, false
	for _, it := range items {
		if it.Label == "паста" && it.DurationSec == 300 {
			hasPasta = true
		}
		if it.Label == "Напоминание: выключить духовку" && it.DurationSec == 1800 {
			hasOven = true
		}
	}
	if !hasPasta || !hasOven {
		t.Fatalf("unexpected timer items: %+v", items)
	}

	// Pause, query remaining, and cancel all timers
	if reply, err := coord.Ask(ctx, "поставь таймер на паузу"); err != nil || reply != "Таймер на паузе" {
		t.Fatalf("pause timer failed: %q err=%v", reply, err)
	}
	if reply, err := coord.Ask(ctx, "сколько на таймере"); err != nil || !strings.Contains(reply, "на паузе") {
		t.Fatalf("timer query failed: %q err=%v", reply, err)
	}
	if reply, err := coord.Ask(ctx, "отмени все таймеры"); err != nil || reply != "Все таймеры отменены" {
		t.Fatalf("cancel all timers failed: %q err=%v", reply, err)
	}

	// Alarm creation with Russian time words + weekday schedule, query, cancel
	if reply, err := coord.Ask(ctx, "поставь будильник на семь часов тридцать минут утра по будням"); err != nil || !strings.Contains(reply, "07:30") {
		t.Fatalf("recurring alarm failed: %q err=%v", reply, err)
	}
	if reply, err := coord.Ask(ctx, "будильник на 8 вечера"); err != nil || !strings.Contains(reply, "20:00") {
		t.Fatalf("pm alarm failed: %q err=%v", reply, err)
	}
	if reply, err := coord.Ask(ctx, "какие будильники"); err != nil || !strings.Contains(reply, "07:30") || !strings.Contains(reply, "20:00") {
		t.Fatalf("list alarms failed: %q err=%v", reply, err)
	}
	if reply, err := coord.Ask(ctx, "отмени все будильники"); err != nil || reply != "Будильник отменён" {
		t.Fatalf("cancel alarms failed: %q err=%v", reply, err)
	}

	// Conversational phrases MUST pass through (not falsely captured locally)
	for _, query := range []string{
		"почему таймер полезен",
		"расскажи о громкости звука",
		"как устроен будильник",
	} {
		if _, err := coord.Ask(ctx, query); !errors.Is(err, ErrLocalCommandUnknown) {
			t.Fatalf("conversational phrase %q was wrongly intercepted locally: err=%v", query, err)
		}
	}
}

func TestLocalVoiceCommands_StopAndSnoozeRinging(t *testing.T) {
	tm := alarms.NewTimerManager(nil, nil, nil, nil)
	defer tm.Close()

	coord := NewCoordinator(nil, &testAudio{vol: 50}, nil, nil, discardLoggerForTest())
	coord.SetTimerManager(tm)
	coord.SetTTSProvider("none")
	coord.SetAssistantPolicy(AssistantPolicy{Mode: LocalCommands})
	ctx := context.Background()

	tm.SetTimer(1, "Пирог")
	deadline := time.Now().Add(3 * time.Second)
	for !tm.IsRinging() && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
	if !tm.IsRinging() {
		t.Fatal("expected timer to start ringing")
	}

	if reply, err := coord.Ask(ctx, "отложи на 10 минут"); err != nil || !strings.Contains(reply, "10 мин") {
		t.Fatalf("snooze voice command failed: %q err=%v", reply, err)
	}
	if tm.IsRinging() {
		t.Fatal("snooze must stop current ringing")
	}
	if len(tm.ActiveTimers()) != 1 {
		t.Fatalf("expected 1 snooze timer, got %+v", tm.ActiveTimers())
	}
}

func TestLocalVoiceCommands_ExtendedIntentsAndDisambiguation(t *testing.T) {
	audio := &testAudio{vol: 30}
	tm := alarms.NewTimerManager(nil, nil, nil, nil)
	defer tm.Close()

	bt := bluetooth.NewManager(t.TempDir()+"/bt.json", nil, nil, nil)
	bt.SetMockStatus(bluetooth.Status{Powered: true, Connected: true})

	coord := NewCoordinator(nil, audio, nil, nil, discardLoggerForTest())
	coord.SetTimerManager(tm)
	coord.SetBluetoothManager(bt)
	coord.SetTTSProvider("none")
	coord.SetAssistantPolicy(AssistantPolicy{Mode: LocalCommands})
	ctx := context.Background()

	// Date & volume & bluetooth status queries
	if reply, err := coord.Ask(ctx, "какое сегодня число"); err != nil || !strings.HasPrefix(reply, "Сегодня ") {
		t.Fatalf("date query failed: %q err=%v", reply, err)
	}
	if reply, err := coord.Ask(ctx, "какая громкость"); err != nil || !strings.Contains(reply, "30 процентов") {
		t.Fatalf("volume query failed: %q err=%v", reply, err)
	}
	if reply, err := coord.Ask(ctx, "статус блютуз"); err != nil || !strings.Contains(reply, "подключено") {
		t.Fatalf("bluetooth status failed: %q err=%v", reply, err)
	}

	// Now-playing track reporting from MediaPlayer
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()
	mp := media.NewMediaPlayer(audio, nil, nil, nil)
	mp.SetHTTPClient(srv.Client())
	if err := mp.PlayURL(ctx, srv.URL+"/stream", media.TrackMetadata{Artist: "Тест", Title: "Радио"}); err != nil {
		t.Fatal(err)
	}
	defer mp.Stop()
	coord.SetMediaPlayer(mp)
	if reply, err := coord.Ask(ctx, "что сейчас играет"); err != nil || !strings.Contains(reply, "Тест — Радио") {
		t.Fatalf("now playing query failed: %q err=%v", reply, err)
	}

	// Ambiguous unlabeled timer cancel MUST NOT blindly delete when 2 timers exist
	tm.SetTimer(300, "паста")
	tm.SetTimer(600, "чай")
	if reply, err := coord.Ask(ctx, "сколько осталось до таймера чай"); err != nil || !strings.Contains(reply, "чай") || strings.Contains(reply, "паста") {
		t.Fatalf("named timer query failed: %q err=%v", reply, err)
	}
	if reply, err := coord.Ask(ctx, "отмени таймер"); err != nil || !strings.Contains(reply, "Найдено несколько таймеров") || len(tm.ActiveTimers()) != 2 {
		t.Fatalf("ambiguous cancel should clarify without deleting: reply=%q count=%d err=%v", reply, len(tm.ActiveTimers()), err)
	}
	if reply, err := coord.Ask(ctx, "отмени таймер паста"); err != nil || reply != "Таймер отменён" || len(tm.ActiveTimers()) != 1 {
		t.Fatalf("named cancel failed: reply=%q count=%d err=%v", reply, len(tm.ActiveTimers()), err)
	}

	// Clock-time reminder + reminder query/cancel
	if reply, err := coord.Ask(ctx, "напомни в 23 59 выпить воду"); err != nil || !strings.Contains(reply, "23:59") {
		t.Fatalf("clock reminder failed: reply=%q err=%v", reply, err)
	}
	if reply, err := coord.Ask(ctx, "какие напоминания"); err != nil || !strings.Contains(reply, "выпить воду") {
		t.Fatalf("reminder list failed: reply=%q err=%v", reply, err)
	}

	// Specific weekday alarms + targeted alarm cancel + configurable snooze
	if reply, err := coord.Ask(ctx, "поставь будильник на 7 15 в понедельник среду и пятницу"); err != nil || !strings.Contains(reply, "07:15") {
		t.Fatalf("weekday alarm failed: reply=%q err=%v", reply, err)
	}
	if reply, err := coord.Ask(ctx, "будильник на 8 45"); err != nil || !strings.Contains(reply, "08:45") {
		t.Fatalf("second alarm failed: reply=%q err=%v", reply, err)
	}
	var foundWeekdays bool
	for _, it := range tm.ActiveTimers() {
		if it.Kind == "alarm" && slices.Equal(it.DaysOfWeek, []int{1, 3, 5}) {
			foundWeekdays = true
		}
	}
	if !foundWeekdays {
		t.Fatalf("expected weekday alarm [1,3,5], got %+v", tm.ActiveTimers())
	}
	if reply, err := coord.Ask(ctx, "отмени будильник"); err != nil || !strings.Contains(reply, "Найдено несколько будильников") {
		t.Fatalf("ambiguous alarm cancel failed: %q err=%v", reply, err)
	}
	if reply, err := coord.Ask(ctx, "отмени будильник на 7 15"); err != nil || !strings.Contains(reply, "07:15 отменён") {
		t.Fatalf("specific alarm cancel failed: %q err=%v", reply, err)
	}

	// Configurable default snooze
	if reply, err := coord.Ask(ctx, "установи повтор на 5 минут"); err != nil || coord.DefaultSnoozeSec() != 300 || !strings.Contains(reply, "5 мин") {
		t.Fatalf("default snooze setting failed: %q snooze=%d err=%v", reply, coord.DefaultSnoozeSec(), err)
	}

	// Voice internet radio starter
	coord.SetRadioStarter(stubRadioStarter{name: "Ретро ФМ"})
	if reply, err := coord.Ask(ctx, "включи радио ретро"); err != nil || !strings.Contains(reply, "Ретро ФМ") {
		t.Fatalf("radio voice intent failed: %q err=%v", reply, err)
	}
}

type stubRadioStarter struct {
	name string
	err  error
}

func (s stubRadioStarter) PlayRadioByName(_ context.Context, _ string) (string, error) {
	return s.name, s.err
}

type mutableLocalTestAudio struct {
	testAudio
	muteAvail bool
	muted     bool
	setErr    error
	isErr     error
}

func (m *mutableLocalTestAudio) MuteAvailable() bool    { return m.muteAvail }
func (m *mutableLocalTestAudio) IsMuted() (bool, error) { return m.muted, m.isErr }
func (m *mutableLocalTestAudio) SetMuted(v bool) error {
	if m.setErr != nil {
		return m.setErr
	}
	return nil // intentionally allow testing readback mismatch if m.muted wasn't flipped
}

type failSetVolLocalAudio struct {
	adapters.NoopAudio
	vol int
	err error
}

func (f *failSetVolLocalAudio) AudioAvailable() bool { return true }
func (f *failSetVolLocalAudio) Volume() (int, error) { return f.vol, nil }
func (f *failSetVolLocalAudio) SetVolume(v int) error {
	if f.err != nil {
		return f.err
	}
	f.vol = v
	return nil
}

type stubRadioBrowser struct {
	names []string
	idx   int
}

func (s *stubRadioBrowser) PlayRadioByName(_ context.Context, q string) (string, error) {
	for i, n := range s.names {
		if strings.Contains(strings.ToLower(n), strings.ToLower(q)) {
			s.idx = i
			return n, nil
		}
	}
	return "", errors.New("not found")
}

func (s *stubRadioBrowser) ListRadioStations() []string { return s.names }

func (s *stubRadioBrowser) NextRadioStation(_ context.Context) (string, error) {
	if len(s.names) == 0 {
		return "", errors.New("empty")
	}
	s.idx = (s.idx + 1) % len(s.names)
	return s.names[s.idx], nil
}

type stubMusicAddon struct{ id string }

func (s stubMusicAddon) ID() string                                   { return s.id }
func (s stubMusicAddon) Suspend() func()                              { return func() {} }
func (s stubMusicAddon) Playing() (bool, error)                       { return false, nil }
func (s stubMusicAddon) Play() error                                  { return nil }
func (s stubMusicAddon) Pause() error                                 { return nil }
func (s stubMusicAddon) Stop() error                                  { return nil }
func (s stubMusicAddon) Next() error                                  { return nil }
func (s stubMusicAddon) Prev() error                                  { return nil }
func (s stubMusicAddon) Seek(context.Context, int64) error            { return nil }
func (s stubMusicAddon) SetVolume(int) error                          { return nil }
func (s stubMusicAddon) State() adapters.AddonState                   { return adapters.AddonState{} }
func (s stubMusicAddon) RouteUserQuery(string) (string, string, bool) { return "", "", false }
func (s stubMusicAddon) PlayQuery(context.Context, string) error      { return nil }

func TestLocalStopDoesNotResumeRadioAfterVoiceFocus(t *testing.T) {
	stream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer stream.Close()

	audio := &testAudio{vol: 20}
	player := media.NewMediaPlayer(audio, nil, nil, nil)
	player.SetHTTPClient(stream.Client())
	defer player.Stop()
	if err := player.PlayURL(t.Context(), stream.URL, media.TrackMetadata{Type: "stream", Title: "Radio"}); err != nil {
		t.Fatal(err)
	}

	coord := NewCoordinator(nil, audio, nil, nil, discardLoggerForTest())
	defer coord.Close()
	coord.SetMediaPlayer(player)
	coord.SetPlaybackAddon(stubMusicAddon{id: "spotify"})
	coord.SetAssistantPolicy(AssistantPolicy{Mode: LocalCommands})
	release := player.Suspend()
	defer release()
	if state, _ := player.GetState(); state != media.StatePaused {
		t.Fatalf("expected voice focus to suspend radio, got %v", state)
	}
	if _, err := coord.Ask(t.Context(), "стоп"); err != nil {
		t.Fatal(err)
	}
	release()
	if state, _ := player.GetState(); state != media.StateStopped {
		t.Fatalf("radio after releasing voice focus = %v, want stopped", state)
	}
}

func TestLocalVoiceCommands_DatesNextAlarmRadioBrowserMusicSource(t *testing.T) {
	tm := alarms.NewTimerManager(nil, nil, nil, nil)
	defer tm.Close()

	radio := &stubRadioBrowser{names: []string{"Jazz FM", "Retro FM"}}
	coord := NewCoordinator(nil, &testAudio{vol: 40}, nil, nil, discardLoggerForTest())
	defer coord.Close()
	coord.SetTimerManager(tm)
	coord.SetRadioStarter(radio)
	coord.SetPlaybackAddon(stubMusicAddon{id: "spotify"})
	coord.SetTTSProvider("none")
	coord.SetAssistantPolicy(AssistantPolicy{Mode: LocalCommands})
	ctx := context.Background()

	if reply, err := coord.Ask(ctx, "поставь будильник на завтра в 7 30"); err != nil || !strings.Contains(reply, "завтра") || !strings.Contains(reply, "07:30") {
		t.Fatalf("tomorrow alarm failed: %q err=%v", reply, err)
	}
	if reply, err := coord.Ask(ctx, "через сколько будильник"); err != nil || !strings.Contains(reply, "До будильника") {
		t.Fatalf("next alarm query failed: %q err=%v", reply, err)
	}
	if reply, err := coord.Ask(ctx, "напомни послезавтра в 10 утра проверить почту"); err != nil || !strings.Contains(reply, "послезавтра") || !strings.Contains(reply, "10:00") {
		t.Fatalf("after-tomorrow reminder failed: %q err=%v", reply, err)
	}
	if reply, err := coord.Ask(ctx, "поставь будильник на 15 мая в 8 часов"); err != nil || !strings.Contains(reply, "15 мая") || !strings.Contains(reply, "08:00") {
		t.Fatalf("calendar date alarm failed: %q err=%v", reply, err)
	}
	if reply, err := coord.Ask(ctx, "какие будильники"); err != nil || !strings.Contains(reply, "08:00 (15 мая)") {
		t.Fatalf("date formatting in list failed: %q err=%v", reply, err)
	}
	if reply, err := coord.Ask(ctx, "какие радиостанции"); err != nil || !strings.Contains(reply, "Jazz FM, Retro FM") {
		t.Fatalf("radio list failed: %q err=%v", reply, err)
	}
	if reply, err := coord.Ask(ctx, "следующее радио"); err != nil || !strings.Contains(reply, "Retro FM") {
		t.Fatalf("next radio failed: %q err=%v", reply, err)
	}
	if reply, err := coord.Ask(ctx, "переключи музыку на спотифай"); err != nil || !strings.Contains(reply, "Spotify") {
		t.Fatalf("music source switch spotify failed: %q err=%v", reply, err)
	}
	if reply, err := coord.Ask(ctx, "повтори"); err != nil || reply != "Основной источник музыки — Spotify" {
		t.Fatalf("local repeat failed: %q err=%v", reply, err)
	}
	if reply, err := coord.Ask(ctx, "переключи музыку на яндекс"); err != nil || !strings.Contains(reply, "Яндекс") {
		t.Fatalf("music source switch yandex failed: %q err=%v", reply, err)
	}
	if reply, err := coord.Ask(ctx, "сделай потише"); err != nil || !strings.Contains(reply, "Громкость 3") {
		t.Fatalf("relative quieter command failed: %q err=%v", reply, err)
	}
}

func TestLocalVoiceCommands_SpeakerMuteSafety(t *testing.T) {
	ctx := context.Background()

	// 1. Unknown previous volume on unmute (vol=0, no prior mute) must NOT jump to 50%.
	aZero := &testAudio{vol: 0}
	cZero := NewCoordinator(nil, aZero, nil, nil, discardLoggerForTest())
	cZero.SetTTSProvider("none")
	cZero.SetAssistantPolicy(AssistantPolicy{Mode: LocalCommands})
	if reply, err := cZero.Ask(ctx, "включи звук"); err != nil || aZero.vol != 0 || !strings.Contains(reply, "неизвестна") {
		t.Fatalf("expected unknown prior volume error and vol=0, got vol=%d reply=%q err=%v", aZero.vol, reply, err)
	}

	// 2. When SetMuted returns nil but IsMuted readback stays false, MUST NOT report "Звук выключен".
	aMismatch := &mutableLocalTestAudio{testAudio: testAudio{vol: 20}, muteAvail: true, muted: false}
	cMismatch := NewCoordinator(nil, aMismatch, nil, nil, discardLoggerForTest())
	cMismatch.SetTTSProvider("none")
	cMismatch.SetAssistantPolicy(AssistantPolicy{Mode: LocalCommands})
	if reply, err := cMismatch.Ask(ctx, "выключи звук"); err != nil || reply == "Звук выключен" || aMismatch.vol != 20 {
		t.Fatalf("expected honest failure on unverified SetMuted mismatch without falling back to SetVolume(0), got vol=%d reply=%q err=%v",
			aMismatch.vol, reply, err)
	}

	// 3. When SetVolume(0) fails in fallback mode, MUST NOT report "Звук выключен".
	aFailVol := &mutableLocalTestAudio{testAudio: testAudio{vol: 25}, muteAvail: false, setErr: errors.New("mixer io failed")}
	_ = aFailVol // use setVolume failure below via failSetVolAudio
	aFailSetVol := &failSetVolLocalAudio{vol: 25, err: errors.New("mixer io failed")}
	cFailVol := NewCoordinator(nil, aFailSetVol, nil, nil, discardLoggerForTest())
	cFailVol.SetTTSProvider("none")
	cFailVol.SetAssistantPolicy(AssistantPolicy{Mode: LocalCommands})
	if reply, err := cFailVol.Ask(ctx, "выключи звук"); err != nil || reply == "Звук выключен" {
		t.Fatalf("expected failure when SetVolume(0) fails, got reply=%q err=%v", reply, err)
	}

	// 4. sound_mute / sound_unmute directives preserve saved volume and never invent 50%.
	aDir := &testAudio{vol: 30}
	cDir := NewCoordinator(nil, aDir, nil, nil, discardLoggerForTest())
	cDir.handleDirective(uniproxy.Directive{Name: "sound_mute"})
	if aDir.vol != 0 {
		t.Fatalf("expected sound_mute to set vol 0, got %d", aDir.vol)
	}
	cDir.handleDirective(uniproxy.Directive{Name: "sound_unmute"})
	if aDir.vol != 30 {
		t.Fatalf("expected sound_unmute to restore 30, got %d", aDir.vol)
	}
}

func TestLocalVoiceCommands_SkillsAndMediaExtensions(t *testing.T) {
	ctx := context.Background()
	mp := media.NewMediaPlayer(nil, nil, nil, discardLoggerForTest())
	mPlug := media.NewPlugin(mp, "")
	sPlug := skills.NewPlugin("")

	coord := NewCoordinator(nil, &testAudio{vol: 30}, nil, nil, discardLoggerForTest())
	coord.SetTTSProvider("none")
	coord.SetAssistantPolicy(AssistantPolicy{Mode: LocalCommands})
	coord.SetRadioStarter(mPlug)
	coord.SetSkillHandler(sPlug)

	if reply, err := coord.Ask(ctx, "перемешай треки"); err != nil || !mp.Shuffle() || !strings.Contains(reply, "Перемешивание включено") {
		t.Fatalf("shuffle voice command failed: reply=%q shuffle=%v err=%v", reply, mp.Shuffle(), err)
	}
	if reply, err := coord.Ask(ctx, "повтор трека"); err != nil || mp.RepeatMode() != media.RepeatOne || !strings.Contains(reply, "Повтор") {
		t.Fatalf("repeat voice command failed: reply=%q repeat=%s err=%v", reply, mp.RepeatMode(), err)
	}
	if reply, err := coord.Ask(ctx, "посчитай 12 умножить на 4"); err != nil || reply != "Получится 48" {
		t.Fatalf("skills calc via Ask failed: reply=%q err=%v", reply, err)
	}
	if reply, err := coord.Ask(ctx, "добавь хлеб в список покупок"); err != nil || !strings.Contains(reply, "хлеб") {
		t.Fatalf("skills shopping via Ask failed: reply=%q err=%v", reply, err)
	}
}
