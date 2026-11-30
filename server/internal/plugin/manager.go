package plugin

import (
	"errors"
	"fmt"
	"sync"
	"time"
)

// Instance — зарегистрированный экземпляр плагина в сервере.
type Instance struct {
	Manifest    Manifest  `json:"manifest"`
	State       string    `json:"state"`
	Approved    bool      `json:"approved"`
	Registered  time.Time `json:"registered_at"`
	LastUpdated time.Time `json:"last_updated"`
}

// Manager управляет манифестами, разрешениями и жизненным циклом плагинов.
// Исполнение стороннего исполняемого кода строго отключено до внедрения
// проверенного безопасного runtime (Wasm/gVisor/контейнеров).
type Manager struct {
	mu      sync.RWMutex
	plugins map[string]*Instance
}

// NewManager создаёт новый менеджер плагинов.
func NewManager() *Manager {
	return &Manager{
		plugins: make(map[string]*Instance),
	}
}

// SandboxStatus сообщает о текущем состоянии изоляции.
func (m *Manager) SandboxStatus() string {
	return "execution_disabled: third-party code execution is isolated and disabled pending secure Wasm/container sandbox"
}

// Register регистрирует плагин на основе проверенного манифеста.
func (m *Manager) Register(manifest Manifest) (*Instance, error) {
	if err := manifest.Validate(); err != nil {
		return nil, fmt.Errorf("manifest validation: %w", err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now().UTC()
	inst := &Instance{
		Manifest:    manifest,
		State:       StateReviewPending,
		Approved:    false,
		Registered:  now,
		LastUpdated: now,
	}

	m.plugins[manifest.ID] = inst
	return inst, nil
}

// Get возвращает плагин по ID.
func (m *Manager) Get(id string) (*Instance, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	inst, ok := m.plugins[id]
	if !ok {
		return nil, errors.New("plugin not found")
	}
	cp := *inst
	return &cp, nil
}

// List возвращает список всех плагинов.
func (m *Manager) List() []*Instance {
	m.mu.RLock()
	defer m.mu.RUnlock()

	result := make([]*Instance, 0, len(m.plugins))
	for _, inst := range m.plugins {
		cp := *inst
		result = append(result, &cp)
	}
	return result
}

// Approve переводит плагин в одобренное администратором состояние.
func (m *Manager) Approve(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	inst, ok := m.plugins[id]
	if !ok {
		return errors.New("plugin not found")
	}

	inst.Approved = true
	inst.State = StateApproved
	inst.LastUpdated = time.Now().UTC()
	return nil
}

// Activate включает плагин (требует предварительного одобрения).
func (m *Manager) Activate(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	inst, ok := m.plugins[id]
	if !ok {
		return errors.New("plugin not found")
	}
	if !inst.Approved {
		return errors.New("plugin cannot be activated without admin approval")
	}

	inst.State = StateActive
	inst.LastUpdated = time.Now().UTC()
	return nil
}

// Deactivate отключает плагин.
func (m *Manager) Deactivate(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	inst, ok := m.plugins[id]
	if !ok {
		return errors.New("plugin not found")
	}

	inst.State = StateDisabled
	inst.LastUpdated = time.Now().UTC()
	return nil
}
