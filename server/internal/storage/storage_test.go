package storage

import (
	"encoding/json"
	"testing"
	"time"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestDeviceLifecycle(t *testing.T) {
	s := open(t)
	now := time.Now()
	err := s.UpsertDevice(DeviceRecord{ID: "d1", Name: "Speaker", Model: "m1", Caps: map[string]bool{"audio.volume": true}, FirstSeen: now, LastSeen: now})
	if err != nil {
		t.Fatal(err)
	}
	// Повторный upsert обновляет, не дублирует.
	err = s.UpsertDevice(DeviceRecord{ID: "d1", Name: "Speaker2", Model: "m1", Caps: map[string]bool{"audio.volume": true}, FirstSeen: now, LastSeen: now})
	if err != nil {
		t.Fatal(err)
	}
	rec, ok, err := s.Device("d1")
	if err != nil || !ok {
		t.Fatalf("get: %v ok=%v", err, ok)
	}
	if rec.Name != "Speaker2" || !rec.Caps["audio.volume"] {
		t.Fatalf("unexpected record %+v", rec)
	}
	ds, err := s.Devices()
	if err != nil || len(ds) != 1 {
		t.Fatalf("devices: %v %d", err, len(ds))
	}
}

func TestStateAndEvents(t *testing.T) {
	s := open(t)
	now := time.Now()
	s.UpsertDevice(DeviceRecord{ID: "d1", FirstSeen: now, LastSeen: now})
	if err := s.SaveState("d1", json.RawMessage(`{"volume":35}`), now); err != nil {
		t.Fatal(err)
	}
	st, _, ok, err := s.State("d1")
	if err != nil || !ok || string(st) != `{"volume":35}` {
		t.Fatalf("state: %v ok=%v %s", err, ok, st)
	}
	seq1, _ := s.InsertEvent(now, "device.online", "d1", map[string]int{"n": 1})
	seq2, _ := s.InsertEvent(now, "state.updated", "d1", nil)
	if seq2 <= seq1 {
		t.Fatalf("seq not increasing: %d then %d", seq1, seq2)
	}
	evs, err := s.Events(seq1, 10)
	if err != nil || len(evs) != 1 || evs[0].Seq != seq2 {
		t.Fatalf("events since: %v %+v", err, evs)
	}
}

func TestCommandIdempotency(t *testing.T) {
	s := open(t)
	now := time.Now()
	s.UpsertDevice(DeviceRecord{ID: "d1", FirstSeen: now, LastSeen: now})
	if err := s.InsertCommand("d1", "r1", "volume.set", json.RawMessage(`{"volume":50}`), now); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertCommand("d1", "r1", "volume.set", json.RawMessage(`{"volume":50}`), now); err != ErrConflict {
		t.Fatalf("duplicate insert must conflict, got %v", err)
	}
	if err := s.FinishCommand("d1", "r1", "ok", json.RawMessage(`{"volume":50}`), "", now); err != nil {
		t.Fatal(err)
	}
	rows, err := s.CommandHistory("d1", 10)
	if err != nil || len(rows) != 1 || rows[0].Status != "ok" {
		t.Fatalf("history: %v %+v", err, rows)
	}
}

func TestTokenHash(t *testing.T) {
	s := open(t)
	if err := s.SetDeviceToken("d2", "abc"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetDeviceToken("d2", "def"); err != nil {
		t.Fatal(err) // upsert заменяет
	}
	rec, ok, _ := s.Device("d2")
	if !ok || rec.TokenHash != "def" {
		t.Fatalf("token hash: %+v", rec)
	}
}

// OQ-A32: бенчмарки производительности SQLite и шины событий
func BenchmarkStore_InsertEvent(b *testing.B) {
	s, err := Open(":memory:")
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()

	now := time.Now()
	data := map[string]any{"volume": 50, "status": "playing"}
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_, _ = s.InsertEvent(now, "device.state", "dev-bench", data)
	}
}

func BenchmarkStore_SaveState(b *testing.B) {
	s, err := Open(":memory:")
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()

	now := time.Now()
	_ = s.UpsertDevice(DeviceRecord{ID: "dev-bench", FirstSeen: now, LastSeen: now})
	stateRaw := json.RawMessage(`{"volume":50,"playing":true,"track":"song-123"}`)

	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = s.SaveState("dev-bench", stateRaw, now)
	}
}

func BenchmarkStore_EventsQuery(b *testing.B) {
	s, err := Open(":memory:")
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()

	now := time.Now()
	data := map[string]int{"v": 1}
	for i := 0; i < 500; i++ {
		_, _ = s.InsertEvent(now, "test.event", "dev-1", data)
	}

	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_, _ = s.Events(250, 100)
	}
}

func TestAIProfileStorage(t *testing.T) {
	s := open(t)
	now := time.Now().Truncate(time.Millisecond)

	rec := AIProfileRecord{
		ID:               "custom-alice",
		Name:             "Custom Alice",
		Description:      "Local LLM for Alice personality",
		ProviderID:       "ollama-local",
		ModelID:          "qwen2.5:7b",
		SystemPrompt:     "Ты Алиса, умный голосовой помощник.",
		Temperature:      nil,
		MaxTokens:        512,
		Streaming:        true,
		AllowedToolsJSON: `["get_weather","play_music"]`,
		ContextRetention: 8,
		RoutingMode:      "custom_ai",
		PreferredASR:     "uniproxy",
		PreferredTTS:     "speechkit",
		VoiceJSON:        `{"speaker":"alisa","speed":1.0}`,
		LimitsJSON:       `{"max_tokens":512,"timeout_ms":10000}`,
		IsDefault:        true,
		CreatedAt:        now,
		UpdatedAt:        now,
	}

	// 1. Сохранение нового профиля
	if err := s.SaveAIProfile(rec); err != nil {
		t.Fatalf("SaveAIProfile: %v", err)
	}

	// 2. Чтение списка
	list, err := s.ListAIProfiles()
	if err != nil {
		t.Fatalf("ListAIProfiles: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("expected 1 profile, got %d", len(list))
	}
	got := list[0]
	if got.ID != rec.ID || got.Name != rec.Name || got.ProviderID != rec.ProviderID || got.ModelID != rec.ModelID {
		t.Fatalf("unexpected profile loaded: %+v", got)
	}
	if !got.Streaming || !got.IsDefault || got.ContextRetention != 8 {
		t.Fatalf("unexpected flags or retention: %+v", got)
	}

	// 3. Обновление профиля (upsert)
	rec.Name = "Custom Alice Updated"
	rec.MaxTokens = 1024
	rec.UpdatedAt = now.Add(time.Minute)
	if err := s.SaveAIProfile(rec); err != nil {
		t.Fatalf("SaveAIProfile update: %v", err)
	}

	list, err = s.ListAIProfiles()
	if err != nil || len(list) != 1 {
		t.Fatalf("expected 1 updated profile, got %v (len %d)", err, len(list))
	}
	if list[0].Name != "Custom Alice Updated" || list[0].MaxTokens != 1024 {
		t.Fatalf("profile not updated: %+v", list[0])
	}

	// 4. Удаление профиля
	if err := s.DeleteAIProfile("custom-alice"); err != nil {
		t.Fatalf("DeleteAIProfile: %v", err)
	}
	list, err = s.ListAIProfiles()
	if err != nil {
		t.Fatalf("ListAIProfiles after delete: %v", err)
	}
	if len(list) != 0 {
		t.Fatalf("expected 0 profiles after delete, got %d", len(list))
	}
}

func TestDeviceGroupsCRUD(t *testing.T) {
	s := open(t)
	t0 := time.Now().Add(-time.Minute).UTC().Truncate(time.Millisecond)
	rec := DeviceGroupRecord{
		ID:          "living-room",
		Name:        "Гостиная",
		Description: "Две станции",
		DeviceIDs:   []string{"dev-a", "dev-b", "dev-a", ""},
		CreatedAt:   t0,
		UpdatedAt:   t0,
	}
	if err := s.SaveDeviceGroup(rec); err != nil {
		t.Fatalf("SaveDeviceGroup: %v", err)
	}
	got, ok, err := s.GetDeviceGroup("living-room")
	if err != nil || !ok {
		t.Fatalf("GetDeviceGroup: ok=%v err=%v", ok, err)
	}
	if got.Name != "Гостиная" || len(got.DeviceIDs) != 2 || got.DeviceIDs[0] != "dev-a" || got.DeviceIDs[1] != "dev-b" {
		t.Fatalf("unexpected group: %+v", got)
	}

	// Upsert keeps original CreatedAt and updates fields.
	rec.Name = "Весь дом"
	rec.DeviceIDs = []string{"dev-a", "dev-b", "dev-c"}
	rec.UpdatedAt = t0.Add(30 * time.Second)
	if err := s.SaveDeviceGroup(rec); err != nil {
		t.Fatalf("SaveDeviceGroup update: %v", err)
	}
	list, err := s.ListDeviceGroups()
	if err != nil || len(list) != 1 {
		t.Fatalf("ListDeviceGroups: err=%v len=%d", err, len(list))
	}
	if list[0].Name != "Весь дом" || len(list[0].DeviceIDs) != 3 || !list[0].CreatedAt.Equal(t0) {
		t.Fatalf("unexpected updated group: %+v (want CreatedAt %v)", list[0], t0)
	}

	deleted, err := s.DeleteDeviceGroup("living-room")
	if err != nil || !deleted {
		t.Fatalf("DeleteDeviceGroup: deleted=%v err=%v", deleted, err)
	}
	deletedAgain, err := s.DeleteDeviceGroup("living-room")
	if err != nil || deletedAgain {
		t.Fatalf("second delete expected false, got deleted=%v err=%v", deletedAgain, err)
	}
}
