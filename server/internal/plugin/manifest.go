// Package plugin реализует проектную модель серверных расширений OpenQuasar,
// включая спецификацию манифестов, модель разрешений (deny by default),
// жизненный цикл расширений и задел под интеграцию MCP-инструментов.
package plugin

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Типы плагинов.
const (
	TypeServer = "server" // серверный плагин (расширение OpenQuasar Server)
	TypeClient = "client" // клиентский плагин (выполняется на Станции через YASS/HAL)
	TypeHybrid = "hybrid" // гибридный плагин (согласованные части на клиенте и сервере)
)

// Статусы жизненного цикла плагина (DuoWave Skill Workshop Lifecycle).
const (
	StateDraft         = "draft"          // черновик (создан ИИ или разработчиком)
	StateValidated     = "validated"      // синтаксически и структурно проверен
	StateSandboxTested = "sandbox_tested" // проверен в изолированном тестовом стенде
	StateReviewPending = "review_pending" // ожидает проверки разрешений администратором
	StateApproved      = "approved"       // одобрен администратором
	StateActive        = "active"         // активен
	StateDisabled      = "disabled"       // отключён администратором
	StateError         = "error"          // ошибка выполнения или проверки
)

// Разрешения плагина (принцип Deny by Default).
const (
	PermHTTPExternal  = "perm:http_external"  // право исходящих сетевых запросов
	PermDeviceControl = "perm:device_control" // управление громкостью, LED, воспроизведением
	PermToolsExecute  = "perm:tools_execute"  // вызов серверных инструментов
	PermSystemInfo    = "perm:system_info"    // чтение телеметрии и версии
	PermStateRead     = "perm:state_read"     // чтение состояния устройств
)

var validPermissions = map[string]bool{
	PermHTTPExternal:  true,
	PermDeviceControl: true,
	PermToolsExecute:  true,
	PermSystemInfo:    true,
	PermStateRead:     true,
}

var idRegex = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{2,63}$`)

// ResourceLimits — квоты и ограничения ресурсов плагина.
type ResourceLimits struct {
	TimeoutSec           int `json:"timeout_sec"`
	MaxMemoryMB          int `json:"max_memory_mb"`
	MaxRequestsPerMinute int `json:"max_requests_per_minute"`
}

// Manifest — манифест серверного плагина OpenQuasar.
type Manifest struct {
	ID                   string         `json:"id"`
	Name                 string         `json:"name"`
	Version              string         `json:"version"`
	Type                 string         `json:"type"` // server, client, hybrid
	Description          string         `json:"description,omitempty"`
	Author               string         `json:"author,omitempty"`
	License              string         `json:"license,omitempty"`
	MinServerVersion     string         `json:"min_server_version,omitempty"`
	RequiredCapabilities []string       `json:"required_capabilities,omitempty"`
	RequestedPermissions []string       `json:"requested_permissions"`
	ResourceLimits       ResourceLimits `json:"resource_limits"`
	EntryPoint           string         `json:"entry_point,omitempty"`
	ConfigSchema         map[string]any `json:"config_schema,omitempty"`
}

// Validate проверяет валидность манифеста плагина.
func (m *Manifest) Validate() error {
	m.ID = strings.ToLower(strings.TrimSpace(m.ID))
	if !idRegex.MatchString(m.ID) {
		return fmt.Errorf("invalid plugin ID %q: must match %s", m.ID, idRegex.String())
	}
	m.Name = strings.TrimSpace(m.Name)
	if m.Name == "" {
		return errors.New("plugin name cannot be empty")
	}
	m.Version = strings.TrimSpace(m.Version)
	if m.Version == "" {
		return errors.New("plugin version cannot be empty")
	}

	switch m.Type {
	case TypeServer, TypeClient, TypeHybrid:
	default:
		return fmt.Errorf("unsupported plugin type %q (allowed: server, client, hybrid)", m.Type)
	}

	for _, perm := range m.RequestedPermissions {
		if !validPermissions[perm] {
			return fmt.Errorf("unknown or unsupported permission %q", perm)
		}
	}

	if m.ResourceLimits.TimeoutSec < 0 {
		return errors.New("timeout_sec cannot be negative")
	}
	if m.ResourceLimits.MaxMemoryMB < 0 {
		return errors.New("max_memory_mb cannot be negative")
	}
	if m.ResourceLimits.MaxRequestsPerMinute < 0 {
		return errors.New("max_requests_per_minute cannot be negative")
	}

	return nil
}
