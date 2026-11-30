package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"sync"

	"github.com/OpenYAS/yass/pkg/hal"
)

type CommandConflict struct {
	Command         string `json:"command"`
	ExistingPlugin  string `json:"existing_plugin"`
	AttemptedPlugin string `json:"attempted_plugin"`
}

type commandOwner struct {
	handler CommandHandler
	env     *pluginEnv
}

type entry struct {
	p              Plugin
	info           PluginInfo
	retry          bool
	defaultEnabled bool
	cleanupFailed  bool
	env            *pluginEnv
}

type Manager struct {
	hal       hal.StationHAL
	lg        *log.Logger
	lifecycle sync.Mutex
	mu        sync.Mutex
	plugins   map[string]*entry
	order     []*entry
	commands  map[string]commandOwner
	conflicts []CommandConflict
	started   bool
}

func NewManager(h hal.StationHAL, lg *log.Logger) *Manager {
	if lg == nil {
		lg = log.Default()
	}
	return &Manager{hal: h, lg: lg, plugins: make(map[string]*entry), commands: make(map[string]commandOwner)}
}

func (m *Manager) Register(p Plugin) error         { return m.register(p, true, false) }
func (m *Manager) RegisterRequired(p Plugin) error { return m.register(p, true, true) }
func (m *Manager) RegisterOptional(p Plugin, enabled bool) error {
	return m.register(p, enabled, false)
}

func (m *Manager) register(p Plugin, enabled, required bool) error {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	id := p.ID()
	api := APIVersion
	if v, ok := p.(Versioned); ok {
		api = v.APIVersion()
	}
	if api != APIVersion {
		return &APIVersionError{PluginID: id, Requested: api}
	}
	if _, exists := m.plugins[id]; exists {
		return fmt.Errorf("plugin %q already registered", id)
	}
	if m.started {
		return errors.New("cannot register while plugins are started")
	}
	status := Stopped
	if !enabled {
		status = Disabled
	}
	e := &entry{p: p, defaultEnabled: enabled, info: PluginInfo{ID: id, APIVersion: api, Name: p.Name(), Version: p.Version(), Status: status, Required: required, Enabled: enabled}}
	m.plugins[id] = e
	m.order = append(m.order, e)
	return nil
}

func (m *Manager) Init(ctx context.Context) error {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	return m.init(ctx)
}

func (m *Manager) init(ctx context.Context) error {
	for _, e := range m.order {
		if !e.info.Enabled || e.env != nil || (e.info.Status == Failed && !e.retry) {
			continue
		}
		e.retry = false
		runCtx, cancel := context.WithCancel(ctx)
		env := &pluginEnv{mgr: m, pluginID: e.info.ID, initCancel: cancel, directives: make(map[string][]DirectiveHandler), events: make(map[int]EventHandler)}
		m.mu.Lock()
		e.env = env
		e.info.Status, e.info.FailureStage = Starting, ""
		m.mu.Unlock()
		if err := e.p.Init(runCtx, env); err != nil {
			err = m.fail(e, "init", err)
			if e.info.Required {
				return errors.Join(err, m.stop())
			}
		}
	}
	return nil
}

func (m *Manager) Start(ctx context.Context) error {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	if m.started {
		return errors.New("plugins already started")
	}
	if err := m.init(ctx); err != nil {
		return err
	}
	m.started = true
	for _, e := range m.order {
		if e.info.Required && e.info.Status == Failed {
			return errors.Join(fmt.Errorf("required plugin %q failed", e.info.ID), m.stop())
		}
		if e.env == nil {
			continue
		}
		e.env.ctx, e.env.startCancel = context.WithCancel(ctx)
		if err := e.p.Start(e.env.ctx); err != nil {
			err = m.fail(e, "start", err)
			if e.info.Required {
				return errors.Join(err, m.stop())
			}
			continue
		}
		m.mu.Lock()
		e.env.running = true
		e.info.Status, e.info.Active = Running, true
		m.mu.Unlock()
	}
	return nil
}

func (m *Manager) fail(e *entry, stage string, err error) error {
	m.lg.Printf("[plugin-mgr] plugin=%q lifecycle=%s: %v", e.info.ID, stage, err)
	return errors.Join(fmt.Errorf("%s plugin %q: %w", stage, e.info.ID, err), m.closeEntry(e, Failed, stage))
}

func (m *Manager) closeEntry(e *entry, status Status, stage string) error {
	m.mu.Lock()
	env := e.env
	e.env = nil
	env.closed, env.running = true, false
	clear(env.directives)
	clear(env.events)
	env.wakeWords = nil
	e.info.Status, e.info.FailureStage, e.info.Active = status, stage, false
	for cmd, owner := range m.commands {
		if owner.env == env {
			delete(m.commands, cmd)
		}
	}
	m.mu.Unlock()
	env.initCancel()
	if env.startCancel != nil {
		env.startCancel()
	}
	env.calls.Wait()
	if err := e.p.Stop(); err != nil {
		e.cleanupFailed = true
		m.lg.Printf("[plugin-mgr] plugin=%q lifecycle=stop: %v", e.info.ID, err)
		if status != Failed {
			m.mu.Lock()
			e.info.Status, e.info.FailureStage = Failed, "stop"
			m.mu.Unlock()
		}
		return fmt.Errorf("stop plugin %q: %w", e.info.ID, err)
	}
	return nil
}

func (m *Manager) Stop() error {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	return m.stop()
}

func (m *Manager) stop() error {
	m.started = false
	var errs []error
	for i := len(m.order) - 1; i >= 0; i-- {
		e := m.order[i]
		if e.env != nil {
			errs = append(errs, m.closeEntry(e, Stopped, ""))
		} else if e.info.Status == Failed && !e.cleanupFailed && e.info.FailureStage != "configuration" {
			// A clean shutdown enables a fresh initialization on the next start.
			e.retry = true
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) HandleCommand(ctx context.Context, command string, params json.RawMessage) (json.RawMessage, bool, error) {
	m.mu.Lock()
	owner, exists := m.commands[command]
	if !exists || !owner.env.running {
		m.mu.Unlock()
		return nil, false, nil
	}
	owner.env.calls.Add(1)
	m.mu.Unlock()
	defer owner.env.calls.Done()
	callCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(owner.env.ctx, cancel)
	defer cancel()
	defer stop()
	result, err := owner.handler(callCtx, params)
	return result, true, err
}

func (m *Manager) dispatch(collect func(*pluginEnv) []func()) {
	m.mu.Lock()
	var calls []func()
	for _, e := range m.order {
		env := e.env
		if env == nil || !env.running {
			continue
		}
		for _, call := range collect(env) {
			env.calls.Add(1)
			calls = append(calls, func() { defer env.calls.Done(); call() })
		}
	}
	m.mu.Unlock()
	for _, call := range calls {
		call()
	}
}

func (m *Manager) DispatchDirective(d Directive) {
	name := d.Name
	if name == "" {
		name = d.Namespace
	}
	m.dispatch(func(env *pluginEnv) []func() {
		var calls []func()
		for _, h := range env.directives[name] {
			calls = append(calls, func() { h(d) })
		}
		if name != "*" {
			for _, h := range env.directives["*"] {
				calls = append(calls, func() { h(d) })
			}
		}
		return calls
	})
}

func (m *Manager) DispatchWakeWord(keyword string, confidence float32) {
	m.dispatch(func(env *pluginEnv) []func() {
		var calls []func()
		for _, h := range env.wakeWords {
			calls = append(calls, func() { h(keyword, confidence) })
		}
		return calls
	})
}

func (m *Manager) ListPlugins() []PluginInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	res := make([]PluginInfo, 0, len(m.order))
	for _, e := range m.order {
		info := e.info
		info.Commands = []string{}
		for name, owner := range m.commands {
			if owner.env == e.env && owner.env.running {
				info.Commands = append(info.Commands, name)
			}
		}
		slices.Sort(info.Commands)
		res = append(res, info)
	}
	return res
}

func (m *Manager) HasCommand(command string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.commands[command]
	return ok
}

func (m *Manager) Commands() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	res := make([]string, 0, len(m.commands))
	for name, owner := range m.commands {
		if owner.env.running {
			res = append(res, name)
		}
	}
	slices.Sort(res)
	return res
}

func (m *Manager) CommandConflicts() []CommandConflict {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.conflicts)
}

type pluginEnv struct {
	mgr      *Manager
	pluginID string
	ctx      context.Context

	initCancel  context.CancelFunc
	startCancel context.CancelFunc
	calls       sync.WaitGroup
	closed      bool
	running     bool
	directives  map[string][]DirectiveHandler
	wakeWords   []WakeWordHandler
	events      map[int]EventHandler
	eventSeq    int
}

func (e *pluginEnv) HAL() hal.StationHAL            { return e.mgr.hal }
func (e *pluginEnv) Audio() hal.AudioController     { return e.mgr.hal.Audio() }
func (e *pluginEnv) LED() hal.LedController         { return e.mgr.hal.LED() }
func (e *pluginEnv) Input() hal.InputController     { return e.mgr.hal.Input() }
func (e *pluginEnv) Display() hal.DisplayController { return e.mgr.hal.Display() }
func (e *pluginEnv) System() hal.SystemController   { return e.mgr.hal.System() }
func (e *pluginEnv) Logger() *log.Logger            { return e.mgr.lg }

func (e *pluginEnv) RegisterCommand(name string, handler CommandHandler) {
	e.mgr.mu.Lock()
	defer e.mgr.mu.Unlock()
	if e.closed {
		return
	}
	if existing, ok := e.mgr.commands[name]; ok {
		e.mgr.conflicts = append(e.mgr.conflicts, CommandConflict{name, existing.env.pluginID, e.pluginID})
		e.mgr.lg.Printf("[plugin-mgr] command %q: plugin %q conflicts with %q", name, e.pluginID, existing.env.pluginID)
		return
	}
	e.mgr.commands[name] = commandOwner{handler, e}
}

func (e *pluginEnv) HasCommand(name string) bool { return e.mgr.HasCommand(name) }

func (e *pluginEnv) OnDirective(name string, handler DirectiveHandler) {
	e.mgr.mu.Lock()
	defer e.mgr.mu.Unlock()
	if !e.closed {
		e.directives[name] = append(e.directives[name], handler)
	}
}

func (e *pluginEnv) OnWakeWord(handler WakeWordHandler) {
	e.mgr.mu.Lock()
	defer e.mgr.mu.Unlock()
	if !e.closed {
		e.wakeWords = append(e.wakeWords, handler)
	}
}

func (e *pluginEnv) EmitEvent(kind string, data any) error {
	e.mgr.dispatch(func(env *pluginEnv) []func() {
		if e.closed {
			return nil
		}
		var calls []func()
		for _, h := range env.events {
			calls = append(calls, func() { h(kind, data) })
		}
		return calls
	})
	return nil
}

func (e *pluginEnv) SubscribeEvents(handler EventHandler) func() {
	e.mgr.mu.Lock()
	defer e.mgr.mu.Unlock()
	if e.closed {
		return func() {}
	}
	e.eventSeq++
	id := e.eventSeq
	e.events[id] = handler
	return func() {
		e.mgr.mu.Lock()
		defer e.mgr.mu.Unlock()
		delete(e.events, id)
	}
}

func (m *Manager) IsRunning(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.plugins[id]
	return e != nil && e.info.Active
}
