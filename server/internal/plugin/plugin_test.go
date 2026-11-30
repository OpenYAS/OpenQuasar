package plugin

import (
	"testing"
)

func TestPluginManifestValidation(t *testing.T) {
	// 1. Валидный манифест
	valid := Manifest{
		ID:                   "home-assistant",
		Name:                 "Home Assistant Bridge",
		Version:              "1.0.0",
		Type:                 TypeServer,
		RequestedPermissions: []string{PermHTTPExternal, PermDeviceControl},
		ResourceLimits: ResourceLimits{
			TimeoutSec:           10,
			MaxMemoryMB:          64,
			MaxRequestsPerMinute: 60,
		},
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("expected valid manifest to pass, got: %v", err)
	}

	// 2. Невалидный ID (запрещённые символы, заглавные)
	invalidID := valid
	invalidID.ID = "Invalid!Name"
	if err := invalidID.Validate(); err == nil {
		t.Errorf("expected error for invalid ID, got nil")
	}

	// 3. Неизвестное разрешение (Deny by default)
	unknownPerm := valid
	unknownPerm.RequestedPermissions = []string{"perm:arbitrary_shell_exec"}
	if err := unknownPerm.Validate(); err == nil {
		t.Errorf("expected error for unknown permission, got nil")
	}

	// 4. Отрицательные лимиты
	negativeLimit := valid
	negativeLimit.ResourceLimits.TimeoutSec = -1
	if err := negativeLimit.Validate(); err == nil {
		t.Errorf("expected error for negative resource limit, got nil")
	}
}

func TestPluginManagerLifecycle(t *testing.T) {
	mgr := NewManager()

	manifest := Manifest{
		ID:                   "weather-skill",
		Name:                 "Weather Skill",
		Version:              "0.1.0",
		Type:                 TypeServer,
		RequestedPermissions: []string{PermHTTPExternal},
	}

	// 1. Регистрация нового плагина (переходит в ReviewPending)
	inst, err := mgr.Register(manifest)
	if err != nil {
		t.Fatalf("Register failed: %v", err)
	}
	if inst.State != StateReviewPending {
		t.Errorf("expected StateReviewPending, got %s", inst.State)
	}

	// 2. Попытка активировать без одобрения администратора должна блокироваться
	err = mgr.Activate("weather-skill")
	if err == nil {
		t.Fatal("expected error activating unapproved plugin, got nil")
	}

	// 3. Одобрение администратором
	if err := mgr.Approve("weather-skill"); err != nil {
		t.Fatalf("Approve failed: %v", err)
	}

	// 4. Успешная активация
	if err := mgr.Activate("weather-skill"); err != nil {
		t.Fatalf("Activate failed: %v", err)
	}
	activeInst, _ := mgr.Get("weather-skill")
	if activeInst.State != StateActive {
		t.Errorf("expected StateActive, got %s", activeInst.State)
	}

	// 5. Отключение
	if err := mgr.Deactivate("weather-skill"); err != nil {
		t.Fatalf("Deactivate failed: %v", err)
	}
	disabledInst, _ := mgr.Get("weather-skill")
	if disabledInst.State != StateDisabled {
		t.Errorf("expected StateDisabled, got %s", disabledInst.State)
	}

	// 6. Проверка статуса песочницы
	status := mgr.SandboxStatus()
	if status == "" {
		t.Errorf("expected non-empty sandbox status")
	}
}
