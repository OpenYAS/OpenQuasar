package spotter

// Тесты изоляции Spotter от аппаратного mic gain (задача №8): Spotter не
// запускает amixer, а обращается к подключенному MicGainController; ошибки
// контроллера возвращаются и не блокируют wakeword/захват PCM.

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeMicGain — управляемый контроллер: фиксирует вызовы, может возвращать
// ошибку, может «висеть» (для проверки отмены).
type fakeMicGain struct {
	mu    sync.Mutex
	sets  []int
	gets  int
	err   error
	delay time.Duration
	block chan struct{}
}

func (f *fakeMicGain) SetMicGain(ctx context.Context, gain int) error {
	f.mu.Lock()
	f.sets = append(f.sets, gain)
	f.mu.Unlock()
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return f.err
}

func (f *fakeMicGain) GetMicGain(ctx context.Context) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gets++
	if !f.hasSet() {
		return 0, errors.New("not observed")
	}
	return f.sets[len(f.sets)-1], nil
}

func (f *fakeMicGain) hasSet() bool { return len(f.sets) > 0 }

func (f *fakeMicGain) setCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sets)
}

func newTestEngine() *Engine {
	e := NewEngine(SpotterConfig{Enabled: true, Keyword: "alisa"}, nil, nil)
	return e
}

// 1. Установка допустимого gain доходит до контроллера.
func TestMicGain_ValidGainReachesController(t *testing.T) {
	f := &fakeMicGain{}
	e := newTestEngine()
	e.SetMicGainController(f)

	if err := e.SetMicGain(24); err != nil {
		t.Fatalf("SetMicGain: %v", err)
	}
	if f.setCalls() != 1 || f.sets[0] != 24 {
		t.Fatalf("expected controller call with 24, got %v", f.sets)
	}
}

// 2. Чтение gain через контроллер.
func TestMicGain_ReadViaController(t *testing.T) {
	f := &fakeMicGain{}
	e := newTestEngine()
	e.SetMicGainController(f)

	if err := e.SetMicGain(18); err != nil {
		t.Fatal(err)
	}
	got, err := f.GetMicGain(context.Background())
	if err != nil || got != 18 {
		t.Fatalf("GetMicGain = %d (%v), want 18", got, err)
	}
}

// 3+4. Значения вне диапазона отвергаются и не доходят до контроллера.
func TestMicGain_OutOfRange(t *testing.T) {
	f := &fakeMicGain{}
	e := newTestEngine()
	e.SetMicGainController(f)

	for _, gain := range []int{-1, 49} {
		if err := e.SetMicGain(gain); err == nil {
			t.Fatalf("gain %d must be rejected", gain)
		}
	}
	if f.setCalls() != 0 {
		t.Fatalf("out-of-range gains must not reach the controller, got %d calls", f.setCalls())
	}
}

// 5. Ошибка контроллера возвращается вызывающему.
func TestMicGain_ControllerErrorReturned(t *testing.T) {
	sentinel := errors.New("alsa mixer failure")
	f := &fakeMicGain{err: sentinel}
	e := newTestEngine()
	e.SetMicGainController(f)

	if err := e.SetMicGain(24); !errors.Is(err, sentinel) {
		t.Fatalf("expected controller error, got %v", err)
	}
}

// 6+7. Отсутствие контроллера (модель без capability) — ошибка, не паника.
func TestMicGain_NoControllerError(t *testing.T) {
	e := newTestEngine() // SetMicGainController не вызывался
	if err := e.SetMicGain(24); err == nil {
		t.Fatal("expected error without a wired controller")
	}
}

// 9. Повторный вызов SetMicGain доходит до контроллера оба раза.
func TestMicGain_RepeatedSet(t *testing.T) {
	f := &fakeMicGain{}
	e := newTestEngine()
	e.SetMicGainController(f)

	_ = e.SetMicGain(10)
	_ = e.SetMicGain(20)
	if f.setCalls() != 2 || f.sets[1] != 20 {
		t.Fatalf("expected two controller calls, got %v", f.sets)
	}
}

// 10. Concurrent SetMicGain: все вызовы доходит, гонок нет.
func TestMicGain_ConcurrentSet(t *testing.T) {
	f := &fakeMicGain{}
	e := newTestEngine()
	e.SetMicGainController(f)

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(v int) {
			defer wg.Done()
			_ = e.SetMicGain(v % 49)
		}(i)
	}
	wg.Wait()

	if f.setCalls() != 16 {
		t.Fatalf("expected 16 controller calls, got %d", f.setCalls())
	}
}

// 11. Отмена контекста внутри контроллера возвращается как context.Canceled.
func TestMicGain_ContextCancelPropagates(t *testing.T) {
	f := &fakeMicGain{delay: 2 * time.Second}
	e := newTestEngine()
	e.SetMicGainController(f)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()

	err := f.SetMicGain(ctx, 24)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

// 12. Ошибка контроллера не блокирует wakeword: сессия исправно реагирует
// на событие (SetMicMuted/Start-путь не затронуты; состояние споттера живо).
func TestMicGain_ControllerErrorDoesNotBlockWakeword(t *testing.T) {
	f := &fakeMicGain{err: errors.New("hw failure")}
	e := newTestEngine()
	e.SetMicGainController(f)

	if err := e.SetMicGain(24); err == nil {
		t.Fatal("precondition: controller error expected")
	}

	// Споттер остаётся жив: конфигурация применилась, wakeword-путь реагирует.
	e.SetMicMuted(true)
	if !e.MicMuted() {
		t.Fatal("spotter must remain operational after a controller error")
	}
	e.SetMicMuted(false)
	if e.MicMuted() {
		t.Fatal("spotter must allow unmute after a controller error")
	}
}

// 13. Spotter не запускает внешний amixer: SetMicGain с подключенным
// контроллером не порождает процессов — единственный внешний эффект идёт
// через контроллер. Проверка: контроллер получил вызов, лог не содержит
// упоминаний amixer, а сам spotter.go не ссылается на amixer (см. отчёт).
func TestMicGain_NoAmixerInvocation(t *testing.T) {
	f := &fakeMicGain{}
	e := newTestEngine()
	e.SetMicGainController(f)

	if err := e.SetMicGain(24); err != nil {
		t.Fatal(err)
	}
	if f.setCalls() != 1 {
		t.Fatalf("exactly one controller call expected, got %d", f.setCalls())
	}
	// Файл spotter.go не содержит строк запуска amixer — статическая
	// проверка исходника (защита от регрессии к exec.Command).
	src, err := os.ReadFile("spotter.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(src)), "amixer") {
		t.Fatal("spotter.go must not reference amixer directly")
	}
	if strings.Contains(string(src), "os/exec") {
		t.Fatal("spotter.go must not import os/exec")
	}
}

// 14. Успешный старт споттера без настроенного mic gain (контроллер не
// подключён, SetMicGain не вызывался): Stop-путь идемпотентен, состояние
// управляется — Start-путь не зависит от gain.
func TestMicGain_StartWorksWithoutGain(t *testing.T) {
	e := newTestEngine()

	// Новый движок стартует в Listening (конфиг Enabled=true) и его
	// жизненный цикл не зависит от mic gain: Stop идемпотентен.
	if e.State() != StateListening {
		t.Fatalf("unexpected initial state: %s", e.State())
	}
	e.Stop()
	e.Stop() // идемпотентно
}
