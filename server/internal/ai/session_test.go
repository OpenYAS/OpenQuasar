package ai

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestSessionManager(t *testing.T) {
	sm := NewSessionManager(10*time.Minute, 4)
	defer sm.Close()

	// 1. Создание сессии для Device A
	sessA, err := sm.GetOrCreate("device-A", "", "profile-1", 4)
	if err != nil || sessA.ID == "" || sessA.DeviceID != "device-A" {
		t.Fatalf("unexpected created session: %+v, %v", sessA, err)
	}

	// 2. Добавление сообщений
	for i := 1; i <= 6; i++ {
		err := sm.AppendMessages(sessA, Message{
			Role:    RoleUser,
			Content: fmt.Sprintf("msg %d", i),
		})
		if err != nil {
			t.Fatalf("AppendMessages failed: %v", err)
		}
	}

	// 3. Проверка FIFO-ограничения истории (лимит 4 сообщения)
	s, err := sm.Get("device-A", sessA.ID)
	if err != nil {
		t.Fatalf("Get session failed: %v", err)
	}
	if len(s.Messages) != 4 {
		t.Fatalf("expected 4 retained messages, got %d", len(s.Messages))
	}
	if s.Messages[0].Content != "msg 3" || s.Messages[3].Content != "msg 6" {
		t.Errorf("unexpected message retention contents: %+v", s.Messages)
	}

	// 4. ИЗОЛЯЦИЯ: Device B НЕ может получить доступ к сессии Device A!
	_, err = sm.Get("device-B", sessA.ID)
	if !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("security violation: Device B accessed Device A's session! err: %v", err)
	}

	// 5. ИЗОЛЯЦИЯ: Device B НЕ может удалить сессию Device A!
	err = sm.Delete("device-B", sessA.ID)
	if !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("security violation: Device B deleted Device A's session! err: %v", err)
	}
	if _, err := sm.GetOrCreate("device-B", sessA.ID, "profile-1", 4); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("session ownership changed: %v", err)
	}

	// 6. Device A успешно удаляет свою сессию
	if err := sm.Delete("device-A", sessA.ID); err != nil {
		t.Fatalf("Device A delete failed: %v", err)
	}
	recreated, err := sm.GetOrCreate("device-A", sessA.ID, "profile-1", 4)
	if err != nil {
		t.Fatal(err)
	}
	if err := sm.AppendMessages(sessA, Message{Content: "previous turn"}); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("an outstanding request wrote to a replaced session: %v", err)
	}
	if current, err := sm.Get("device-A", recreated.ID); err != nil || len(current.Messages) != 0 {
		t.Fatalf("expected empty replacement session: %+v, %v", current, err)
	}
}

func TestSessionCleanupExpired(t *testing.T) {
	sm := NewSessionManager(50*time.Millisecond, 5)
	defer sm.Close()

	s, err := sm.GetOrCreate("device-1", "sess-expire", "p1", 5)
	if err != nil {
		t.Fatal(err)
	}
	// Искусственно состариваем сессию
	sm.mu.Lock()
	sm.sessions[s.ID].LastActive = time.Now().UTC().Add(-100 * time.Millisecond)
	sm.mu.Unlock()

	removed := sm.CleanupExpired(50 * time.Millisecond)
	if removed != 1 {
		t.Errorf("expected 1 removed session, got %d", removed)
	}

	_, err = sm.Get("device-1", "sess-expire")
	if !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("expected session to be cleaned up, got %v", err)
	}
}
