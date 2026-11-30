package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"openquasar/pkg/wire"
	"openquasar/server/internal/config"
	"openquasar/server/internal/metrics"
	"openquasar/server/internal/registry"
	"openquasar/server/internal/storage"
)

type dummyBus struct{}

func (dummyBus) Publish(typ, deviceID string, data any) (int64, error) {
	return 1, nil
}

type mockSender struct {
	sessID   string
	devID    string
	sendFunc func(env *wire.Envelope) error
}

func (m *mockSender) Send(env *wire.Envelope) error {
	if m.sendFunc != nil {
		return m.sendFunc(env)
	}
	return nil
}
func (m *mockSender) SessionID() string { return m.sessID }
func (m *mockSender) DeviceID() string  { return m.devID }

func setupTestRouter(t *testing.T) (*Router, *registry.Registry, *storage.Store) {
	st, err := storage.Open(":memory:")
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	cfg := config.Default()
	met := metrics.New()
	reg, err := registry.New(cfg, st, dummyBus{}, met)
	if err != nil {
		t.Fatalf("new registry: %v", err)
	}
	r := New(st, dummyBus{}, met, 128)
	return r, reg, st
}

// TestConcurrentOnResultVsFailPending verifica OQ-A01:
// Одновременное завершение через OnResult и FailPending не должно вызывать panic (send on closed channel)
// и должно корректно завершать все ожидания.
func TestConcurrentOnResultVsFailPending(t *testing.T) {
	r, _, _ := setupTestRouter(t)

	const iterations = 500
	for i := 0; i < iterations; i++ {
		devID := fmt.Sprintf("dev-%d", i)
		reqID := fmt.Sprintf("req-%d", i)
		k := key(devID, reqID)

		p := &pending{
			ch:        make(chan *wire.Envelope, 1),
			sessionID: "sess-1",
			command:   "test.cmd",
		}

		r.mu.Lock()
		r.pend[k] = p
		r.mu.Unlock()

		var wg sync.WaitGroup
		wg.Add(2)

		go func() {
			defer wg.Done()
			r.OnResult(devID, reqID, wire.CommandResultOK(reqID, json.RawMessage(`{"ok":true}`)))
		}()

		go func() {
			defer wg.Done()
			r.FailPending(devID, "sess-1")
		}()

		wg.Wait()

		// Проверяем, что в канал доставлено ровно одно значение (либо OK, либо nil)
		select {
		case env := <-p.ch:
			if env != nil && env.Status != wire.StatusOK {
				t.Fatalf("unexpected envelope: %+v", env)
			}
		default:
			t.Fatalf("iteration %d: pending channel received no result", i)
		}

		r.mu.Lock()
		if _, stillPending := r.pend[k]; stillPending {
			t.Fatalf("iteration %d: request still in pend map", i)
		}
		r.mu.Unlock()
	}
}

// TestReconnectGenerationSafety verifies OQ-A02:
// Завершение старой сессии (FailPending с sess-old) не отменяет запросы,
// отправленные в новую сессию (sess-new).
func TestReconnectGenerationSafety(t *testing.T) {
	r, reg, _ := setupTestRouter(t)

	devID := "dev-reconnect"
	info := wire.DeviceInfo{ID: devID, Platform: "linux"}

	// Сессия 1
	sender1 := &mockSender{sessID: "sess-1", devID: devID}
	if err := reg.Attach(sender1, info, "127.0.0.1:1001"); err != nil {
		t.Fatalf("attach sender1: %v", err)
	}

	// Сессия 2 замещает сессию 1
	var sentToS2 atomic.Bool
	sender2 := &mockSender{
		sessID: "sess-2",
		devID:  devID,
		sendFunc: func(env *wire.Envelope) error {
			sentToS2.Store(true)
			return nil
		},
	}
	if err := reg.Attach(sender2, info, "127.0.0.1:1002"); err != nil {
		t.Fatalf("attach sender2: %v", err)
	}

	// Отправляем команду — она должна привязаться к активной сессии 2
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	cmdDone := make(chan error, 1)
	reqID := "req-new-sess"
	go func() {
		_, err := r.Submit(ctx, reg, devID, reqID, "volume.set", json.RawMessage(`{"volume":50}`), time.Second)
		cmdDone <- err
	}()

	// Ждем, пока команда уйдет в sender2
	time.Sleep(50 * time.Millisecond)
	if !sentToS2.Load() {
		t.Fatalf("command was not sent to sender2")
	}

	// Старая сессия 1 завершается и вызывает FailPending со своим sessID ("sess-1")
	r.FailPending(devID, "sess-1")

	// Команда для sess-2 НЕ должна отмениться ошибкой offline!
	select {
	case err := <-cmdDone:
		t.Fatalf("command failed prematurely due to old session disconnect: %v", err)
	case <-time.After(100 * time.Millisecond):
		// Команда все еще ждет ответа от сессии 2 — это корректное поведение
	}

	// Сессия 2 присылает результат
	r.OnResult(devID, reqID, wire.CommandResultOK(reqID, json.RawMessage(`{"volume":50}`)))

	select {
	case err := <-cmdDone:
		if err != nil {
			t.Fatalf("expected success, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for command completion")
	}
}

// TestIdempotencyAndMismatch verifies OQ-A06:
// 1. Повторный Submit с тем же request_id возвращает кэшированный результат.
// 2. Повторный Submit с отличающейся командой или параметрами возвращает ошибку несовпадения.
// 3. Поздний ответ после тайм-аута кэшируется в dedup.
func TestIdempotencyAndMismatch(t *testing.T) {
	r, reg, _ := setupTestRouter(t)
	devID := "dev-idem"
	info := wire.DeviceInfo{ID: devID, Platform: "linux"}

	sender := &mockSender{sessID: "sess-1", devID: devID}
	if err := reg.Attach(sender, info, "127.0.0.1:1001"); err != nil {
		t.Fatalf("attach sender: %v", err)
	}

	reqID := "req-idem-1"
	// Первый вызов в фоновой горутине
	go func() {
		time.Sleep(20 * time.Millisecond)
		r.OnResult(devID, reqID, wire.CommandResultOK(reqID, json.RawMessage(`{"status":"done"}`)))
	}()

	ctx := context.Background()
	res1, err := r.Submit(ctx, reg, devID, reqID, "system.ping", json.RawMessage(`{"v":1}`), time.Second)
	if err != nil {
		t.Fatalf("submit 1 failed: %v", err)
	}
	if string(res1.Result) != `{"status":"done"}` {
		t.Fatalf("unexpected result 1: %s", string(res1.Result))
	}

	// Повторный вызов с теми же параметрами — мгновенно из dedup
	res2, err := r.Submit(ctx, reg, devID, reqID, "system.ping", json.RawMessage(`{"v":1}`), time.Second)
	if err != nil {
		t.Fatalf("submit 2 (retry) failed: %v", err)
	}
	if string(res2.Result) != `{"status":"done"}` {
		t.Fatalf("unexpected result 2: %s", string(res2.Result))
	}

	// Вызов с тем же request_id, но другой командой — ошибка несоответствия
	_, err = r.Submit(ctx, reg, devID, reqID, "system.reboot", json.RawMessage(`{"v":1}`), time.Second)
	if err == nil {
		t.Fatalf("expected error on command mismatch, got nil")
	}

	// Вызов с теми же request_id и командой, но другими параметрами — ошибка несоответствия
	_, err = r.Submit(ctx, reg, devID, reqID, "system.ping", json.RawMessage(`{"v":2}`), time.Second)
	if err == nil {
		t.Fatalf("expected error on payload mismatch, got nil")
	}

	// Проверка позднего ответа
	lateReqID := "req-late"
	r.OnResult(devID, lateReqID, wire.CommandResultOK(lateReqID, json.RawMessage(`{"late":true}`)))
	// Теперь Submit для lateReqID должен сразу вернуть кэшированный результат
	resLate, err := r.Submit(ctx, reg, devID, lateReqID, "any.cmd", nil, time.Second)
	if err != nil {
		t.Fatalf("submit for late result failed: %v", err)
	}
	if string(resLate.Result) != `{"late":true}` {
		t.Fatalf("unexpected late result: %s", string(resLate.Result))
	}
}

type settingsAuditSpy struct{ count int }

func (b *settingsAuditSpy) Publish(string, string, any) (int64, error) {
	b.count++
	return int64(b.count), nil
}

func TestSettingsRouterRejectsGenericAndDropsLateReplies(t *testing.T) {
	router, reg, store := setupTestRouter(t)
	defer store.Close()
	bus := &settingsAuditSpy{}
	router.bus = bus
	sender := &mockSender{sessID: "active-session", devID: "settings-device"}
	if err := reg.Attach(sender, wire.DeviceInfo{ID: sender.devID}, "127.0.0.1:10001", true); err != nil {
		t.Fatal(err)
	}
	var id string
	sender.sendFunc = func(env *wire.Envelope) error {
		id = env.RequestID
		router.OnResult(sender.devID, id, wire.CommandResultOK(id, json.RawMessage(`"wrong-session"`)), "previous-session")
		router.OnResult(sender.devID, id, wire.CommandResultOK(id, json.RawMessage(`"applied"`)), sender.sessID)
		return nil
	}
	result, err := router.SubmitSettings(context.Background(), reg, sender.devID, sender.sessID, wire.CmdSettingsGet, nil, time.Second)
	if err != nil || string(result.Result) != `"applied"` {
		t.Fatalf("settings response: %v %v", result, err)
	}
	router.OnResult(sender.devID, id, wire.CommandResultOK(id, json.RawMessage(`"late-private-data"`)), sender.sessID)
	if _, err := router.Submit(context.Background(), reg, sender.devID, "generic", wire.CmdSettingsApply, nil, time.Second); err != ErrReserved {
		t.Fatalf("generic submit: %v", err)
	}
	if _, err := router.Submit(context.Background(), reg, sender.devID, id, wire.CmdPing, nil, time.Second); err != ErrReserved {
		t.Fatalf("reserved request id: %v", err)
	}
	history, err := store.CommandHistory(sender.devID, 10)
	if err != nil || len(history) != 0 || bus.count != 0 {
		t.Fatalf("private result reached audit: history=%v bus=%d err=%v", history, bus.count, err)
	}
}
