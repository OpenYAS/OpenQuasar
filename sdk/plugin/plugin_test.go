package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/OpenYAS/yass/pkg/hal"
)

type mockTestPlugin struct {
	id              string
	initCalled      bool
	startCalled     bool
	stopCalled      bool
	directiveCalled bool
	wakeWordCalled  bool
}

func (p *mockTestPlugin) ID() string      { return p.id }
func (p *mockTestPlugin) Name() string    { return "Mock Plugin " + p.id }
func (p *mockTestPlugin) Version() string { return "1.0.0" }

func (p *mockTestPlugin) Init(ctx context.Context, env Environment) error {
	p.initCalled = true

	// Регистрируем тестовую команду
	env.RegisterCommand(p.id+".ping", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		return json.Marshal(map[string]string{"reply": "pong-" + p.id})
	})

	// Регистрируем перехватчик директивы
	env.OnDirective("test_directive", func(d Directive) {
		p.directiveCalled = true
	})

	// Регистрируем перехватчик wake-word
	env.OnWakeWord(func(keyword string, confidence float32) {
		p.wakeWordCalled = true
	})

	return nil
}

func (p *mockTestPlugin) Start(ctx context.Context) error {
	p.startCalled = true
	return nil
}

func (p *mockTestPlugin) Stop() error {
	p.stopCalled = true
	return nil
}

func TestPluginManager_Lifecycle(t *testing.T) {
	h := hal.NewMockStationHAL("generic", "generic", "Generic Station")
	defer h.Close()

	mgr := NewManager(h, nil)
	p1 := &mockTestPlugin{id: "p1"}
	p2 := &mockTestPlugin{id: "p2"}

	if err := mgr.Register(p1); err != nil {
		t.Fatalf("register p1: %v", err)
	}
	if err := mgr.Register(p2); err != nil {
		t.Fatalf("register p2: %v", err)
	}

	// Повторная регистрация должна вернуть ошибку
	if err := mgr.Register(p1); err == nil {
		t.Fatal("expected error on duplicate plugin registration")
	}

	ctx := context.Background()

	// 1. Init
	if err := mgr.Init(ctx); err != nil {
		t.Fatalf("Init error: %v", err)
	}
	if !p1.initCalled || !p2.initCalled {
		t.Fatal("expected all plugins to be initialized")
	}

	// 2. Start
	if err := mgr.Start(ctx); err != nil {
		t.Fatalf("Start error: %v", err)
	}
	if !p1.startCalled || !p2.startCalled {
		t.Fatal("expected all plugins to be started")
	}

	// 3. Command Routing
	res, handled, err := mgr.HandleCommand(ctx, "p1.ping", nil)
	if err != nil || !handled {
		t.Fatalf("HandleCommand error: %v, handled: %v", err, handled)
	}
	var resMap map[string]string
	_ = json.Unmarshal(res, &resMap)
	if resMap["reply"] != "pong-p1" {
		t.Errorf("unexpected command result: %+v", resMap)
	}

	// Несуществующая команда
	_, handled, _ = mgr.HandleCommand(ctx, "unknown.command", nil)
	if handled {
		t.Fatal("unknown command must not be handled")
	}

	// 4. Directive Dispatching
	mgr.DispatchDirective(Directive{
		Name: "test_directive",
	})
	if !p1.directiveCalled {
		t.Fatal("expected directive handler to be invoked")
	}

	// 5. WakeWord Dispatching
	mgr.DispatchWakeWord("alisa", 0.95)
	if !p1.wakeWordCalled {
		t.Fatal("expected wake-word handler to be invoked")
	}

	// 6. Stop
	if err := mgr.Stop(); err != nil {
		t.Fatalf("Stop error: %v", err)
	}
	if !p1.stopCalled || !p2.stopCalled {
		t.Fatal("expected all plugins to be stopped")
	}
	if len(mgr.Commands()) != 0 {
		t.Fatal("stopped plugins still advertise commands")
	}
	if _, found, err := mgr.HandleCommand(ctx, "p1.ping", nil); found || err != nil {
		t.Fatal("stopped command retained a handler")
	}
}

type failingPlugin struct {
	mockTestPlugin
}

func (f *failingPlugin) Init(ctx context.Context, env Environment) error {
	return errors.New("init failure")
}

func TestPluginManager_InitErrorPropagated(t *testing.T) {
	h := hal.NewMockStationHAL("generic", "generic", "Generic Station")
	defer h.Close()

	mgr := NewManager(h, nil)
	_ = mgr.RegisterRequired(&failingPlugin{mockTestPlugin{id: "bad"}})

	if err := mgr.Init(context.Background()); err == nil {
		t.Fatal("expected Init to return error for failing plugin")
	}
}

type orderedPlugin struct {
	id     string
	log    *[]string
	failAt string // "init" or "start"
}

func (p *orderedPlugin) ID() string      { return p.id }
func (p *orderedPlugin) Name() string    { return p.id }
func (p *orderedPlugin) Version() string { return "1.0.0" }
func (p *orderedPlugin) Init(ctx context.Context, env Environment) error {
	*p.log = append(*p.log, p.id+":init")
	if p.failAt == "init" {
		return errors.New("init error: " + p.id)
	}
	env.RegisterCommand("cmd."+p.id, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		return nil, nil
	})
	return nil
}
func (p *orderedPlugin) Start(ctx context.Context) error {
	*p.log = append(*p.log, p.id+":start")
	if p.failAt == "start" {
		return errors.New("start error: " + p.id)
	}
	return nil
}
func (p *orderedPlugin) Stop() error {
	*p.log = append(*p.log, p.id+":stop")
	return nil
}

// TestPluginManager_LifecycleRollbackAndRestart verifies OQ-A20:
// 1. Детерминированный порядок запуска (FIFO)
// 2. Откат запущенных плагинов при сбое старта
// 3. Остановка в обратном порядке (LIFO)
// 4. Корректный повторный запуск (Start -> Stop -> Start)
func TestPluginManager_LifecycleRollbackAndRestart(t *testing.T) {
	h := hal.NewMockStationHAL("generic", "generic", "Generic Station")
	defer h.Close()

	// Сценарий 1: Сбой при старте 2-го плагина -> откат 1-го
	var logTrace []string
	mgr := NewManager(h, nil)
	p1 := &orderedPlugin{id: "p1", log: &logTrace}
	p2 := &orderedPlugin{id: "p2", log: &logTrace, failAt: "start"}

	_ = mgr.Register(p1)
	_ = mgr.RegisterRequired(p2)

	ctx := context.Background()
	if err := mgr.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if err := mgr.Start(ctx); err == nil {
		t.Fatalf("expected Start error for p2")
	}

	// Должен быть запуск p1, попытка p2 и откат p1:stop!
	hasP1Stop := false
	for _, entry := range logTrace {
		if entry == "p1:stop" {
			hasP1Stop = true
		}
	}
	if !hasP1Stop {
		t.Fatalf("p1 was not rolled back after p2 failure! Log trace: %v", logTrace)
	}

	// Сценарий 2: Нормальный цикл с остановкой LIFO и повторным стартом
	var normalTrace []string
	mgrNormal := NewManager(h, nil)
	np1 := &orderedPlugin{id: "np1", log: &normalTrace}
	np2 := &orderedPlugin{id: "np2", log: &normalTrace}
	np3 := &orderedPlugin{id: "np3", log: &normalTrace}

	_ = mgrNormal.Register(np1)
	_ = mgrNormal.Register(np2)
	_ = mgrNormal.Register(np3)

	_ = mgrNormal.Init(ctx)
	if err := mgrNormal.Start(ctx); err != nil {
		t.Fatalf("start normal: %v", err)
	}

	// Остановка в LIFO порядке
	normalTrace = nil
	if err := mgrNormal.Stop(); err != nil {
		t.Fatalf("stop normal: %v", err)
	}

	// Порядок остановки должен быть np3, затем np2, затем np1
	wantStop := []string{"np3:stop", "np2:stop", "np1:stop"}
	if len(normalTrace) != 3 || normalTrace[0] != wantStop[0] || normalTrace[1] != wantStop[1] || normalTrace[2] != wantStop[2] {
		t.Fatalf("expected LIFO stop order %v, got %v", wantStop, normalTrace)
	}

	// Повторный запуск должен пройти успешно
	if err := mgrNormal.Start(ctx); err != nil {
		t.Fatalf("clean restart failed: %v", err)
	}
	_ = mgrNormal.Stop()
}

// TestPluginManager_CommandCollision verifies OQ-A20:
// Выявление конфликтов регистрации команд несколькими плагинами.
func TestPluginManager_CommandCollision(t *testing.T) {
	h := hal.NewMockStationHAL("generic", "generic", "Generic Station")
	defer h.Close()

	mgr := NewManager(h, nil)

	if err := mgr.Register(&mockTestPlugin{id: "pluginA"}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer mgr.Stop()

	env1 := mgr.plugins["pluginA"].env
	env1.RegisterCommand("shared.action", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		return json.Marshal("pluginA")
	})

	env2 := &pluginEnv{mgr: mgr, pluginID: "pluginB"}
	// Попытка зарегистрировать ту же команду
	env2.RegisterCommand("shared.action", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		return json.Marshal("pluginB")
	})

	// Проверяем, что коллизия зафиксирована
	conflicts := mgr.CommandConflicts()
	if len(conflicts) != 1 {
		t.Fatalf("expected 1 conflict recorded, got %d", len(conflicts))
	}
	if conflicts[0].Command != "shared.action" || conflicts[0].ExistingPlugin != "pluginA" || conflicts[0].AttemptedPlugin != "pluginB" {
		t.Fatalf("unexpected conflict details: %+v", conflicts[0])
	}

	// Исходный плагин A не был затерт
	res, handled, err := mgr.HandleCommand(context.Background(), "shared.action", nil)
	if err != nil || !handled || string(res) != `"pluginA"` {
		t.Fatalf("command was improperly overwritten: handled=%v res=%s", handled, string(res))
	}
}

type isolationPlugin struct {
	orderedPlugin
	env        Environment
	deliveries int
	value      int
}

func (p *isolationPlugin) Init(ctx context.Context, env Environment) error {
	p.env = env
	env.OnDirective("*", func(Directive) { p.deliveries++ })
	env.OnWakeWord(func(string, float32) { p.deliveries++ })
	env.SubscribeEvents(func(string, any) { p.deliveries++ })
	env.RegisterCommand(p.id+".late", func(context.Context, json.RawMessage) (json.RawMessage, error) { return nil, nil })
	return p.orderedPlugin.Init(ctx, env)
}

func (p *isolationPlugin) Settings() []Setting {
	return []Setting{IntSetting("count", "Count", 1, 1, 5)}
}

func (p *isolationPlugin) ApplySetting(_ string, value json.RawMessage) error {
	return json.Unmarshal(value, &p.value)
}

func TestOptionalFailuresReleaseRegistrationsAndHealthyPluginsRestart(t *testing.T) {
	var trace []string
	m := NewManager(nil, nil)
	badInit := &isolationPlugin{orderedPlugin: orderedPlugin{id: "badInit", log: &trace, failAt: "init"}}
	badStart := &isolationPlugin{orderedPlugin: orderedPlugin{id: "badStart", log: &trace, failAt: "start"}}
	good := &isolationPlugin{orderedPlugin: orderedPlugin{id: "good", log: &trace}}
	disabled := &isolationPlugin{orderedPlugin: orderedPlugin{id: "disabled", log: &trace}}
	for _, p := range []*isolationPlugin{badInit, badStart, good, disabled} {
		if err := m.RegisterOptional(p, p != disabled); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	var old Environment
	for i := 1; i <= 2; i++ {
		if err := m.Start(ctx); err != nil {
			t.Fatal(err)
		}
		info := m.ListPlugins()
		if info[0].Status != Failed || info[0].FailureStage != "init" || info[1].Status != Failed || info[1].FailureStage != "start" || info[2].Status != Running || info[3].Status != Disabled || len(m.Commands()) != 2 {
			t.Fatalf("unexpected inventory: %+v", info)
		}
		if err := m.ApplySetting("good", "count", json.RawMessage("4")); err != nil || good.value != 4 {
			t.Fatalf("runtime plugin setting: %v, value=%d", err, good.value)
		}
		if err := m.ApplySetting("good", "count", json.RawMessage("6")); err == nil || good.value != 4 {
			t.Fatal("invalid setting was applied")
		}
		m.DispatchDirective(Directive{Name: "test"})
		m.DispatchWakeWord("test", 1)
		_ = good.env.EmitEvent("test", nil)
		if old != nil {
			_ = old.EmitEvent("stale", nil)
		}
		if badInit.deliveries != 0 || badStart.deliveries != 0 || good.deliveries != i*3 {
			t.Fatalf("unexpected deliveries: %d %d %d", badInit.deliveries, badStart.deliveries, good.deliveries)
		}
		old = good.env
		if err := m.Stop(); err != nil {
			t.Fatal(err)
		}
		old.RegisterCommand("stale", nil)
		if m.HasCommand("stale") || len(m.Commands()) != 0 {
			t.Fatal("stale registrations")
		}
	}
}

type explicitAPIPlugin struct {
	mockTestPlugin
	api int
}

func (p *explicitAPIPlugin) APIVersion() int { return p.api }

func TestPluginAPIVersionCompatibility(t *testing.T) {
	m := NewManager(nil, nil)
	bad := &explicitAPIPlugin{mockTestPlugin: mockTestPlugin{id: "future"}, api: APIVersion + 1}
	var versionErr *APIVersionError
	if err := m.Register(bad); !errors.As(err, &versionErr) || versionErr.PluginID != "future" {
		t.Fatalf("unexpected version error: %v", err)
	}
	if err := m.Register(&explicitAPIPlugin{mockTestPlugin: mockTestPlugin{id: "explicit"}, api: APIVersion}); err != nil {
		t.Fatal(err)
	}
	if err := m.Register(&mockTestPlugin{id: "legacy"}); err != nil {
		t.Fatal(err)
	}
	if err := m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer m.Stop()
	info := m.ListPlugins()
	if len(info) != 2 || info[0].APIVersion != APIVersion || info[1].APIVersion != APIVersion || bad.initCalled {
		t.Fatalf("unexpected compatible plugins: %+v", info)
	}
}
