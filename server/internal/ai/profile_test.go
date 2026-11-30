package ai

import (
	"errors"
	"testing"
)

func TestProfileManager(t *testing.T) {
	temp := 0.7
	initial := []*Profile{
		{
			ID:          "fast",
			Name:        "Быстрый",
			ProviderID:  "openai-1",
			ModelID:     "gpt-4o-mini",
			Temperature: &temp,
			MaxTokens:   200,
			IsDefault:   true,
		},
		{
			ID:         "reasoning",
			Name:       "Рассуждающий",
			ProviderID: "openai-1",
			ModelID:    "gpt-4o",
			MaxTokens:  1000,
		},
	}

	pm, err := NewProfileManager(initial, "fast")
	if err != nil {
		t.Fatalf("NewProfileManager failed: %v", err)
	}

	// 1. Получение профиля по умолчанию
	def, err := pm.GetDefault()
	if err != nil || def.ID != "fast" {
		t.Fatalf("expected default profile 'fast', got %+v, err: %v", def, err)
	}

	// 2. Список профилей
	list := pm.List()
	if len(list) != 2 {
		t.Fatalf("expected 2 profiles, got %d", len(list))
	}

	// 3. Создание нового профиля
	newP := &Profile{
		ID:         "local",
		Name:       "Локальный",
		ProviderID: "ollama-1",
		ModelID:    "qwen2.5:7b",
	}
	created, err := pm.Create(newP)
	if err != nil {
		t.Fatalf("Create profile failed: %v", err)
	}
	if created.ID != "local" {
		t.Errorf("expected ID 'local', got %s", created.ID)
	}

	// 4. Попытка создать дубликат ID
	_, err = pm.Create(newP)
	if err == nil {
		t.Fatal("expected conflict error on duplicate profile ID, got nil")
	}

	// 5. Обновление профиля
	created.Name = "Локальный (Обновлённый)"
	updated, err := pm.Update("local", created)
	if err != nil {
		t.Fatalf("Update failed: %v", err)
	}
	if updated.Name != "Локальный (Обновлённый)" {
		t.Errorf("unexpected updated name: %s", updated.Name)
	}

	// 6. Удаление профиля
	if err := pm.Delete("local"); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	_, err = pm.Get("local")
	if !errors.Is(err, ErrProfileNotFound) {
		t.Fatalf("expected ErrProfileNotFound, got: %v", err)
	}
}

func TestProfileValidation(t *testing.T) {
	badTemp := 3.5
	invalidCases := []*Profile{
		{ID: "", Name: "No ID", ProviderID: "p", ModelID: "m"},
		{ID: "valid", Name: "", ProviderID: "p", ModelID: "m"},
		{ID: "valid", Name: "Valid", ProviderID: "", ModelID: "m"},
		{ID: "valid", Name: "Valid", ProviderID: "p", ModelID: ""},
		{ID: "valid", Name: "Valid", ProviderID: "p", ModelID: "m", Temperature: &badTemp},
		{ID: "valid", Name: "Valid", ProviderID: "p", ModelID: "m", MaxTokens: -5},
	}

	for i, tc := range invalidCases {
		if err := tc.Validate(); err == nil {
			t.Errorf("case %d: expected validation error for %+v, got nil", i, tc)
		}
	}
}
