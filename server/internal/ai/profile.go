package ai

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// VoiceProfile — конфигурация синтеза голоса ассистента.
type VoiceProfile struct {
	Speaker string  `json:"speaker,omitempty"` // голос (напр. alena, filipp, ermil)
	Speed   float64 `json:"speed,omitempty"`   // скорость речи (0.5 .. 2.0)
	Emotion string  `json:"emotion,omitempty"` // окраска (good, evil, neutral)
	Pitch   float64 `json:"pitch,omitempty"`   // высота тона
}

// ProfileLimits — ограничения профиля ассистента.
type ProfileLimits struct {
	MaxRequestsPerMinute int `json:"max_requests_per_minute,omitempty"`
	MaxTokensPerRequest  int `json:"max_tokens_per_request,omitempty"`
}

// Profile — профиль ИИ-ассистента в OpenQuasar.
type Profile struct {
	ID               string        `json:"id"`
	Name             string        `json:"name"`
	Description      string        `json:"description,omitempty"`
	ProviderID       string        `json:"provider_id"`
	ModelID          string        `json:"model_id"`
	SystemPrompt     string        `json:"system_prompt,omitempty"`
	Temperature      *float64      `json:"temperature,omitempty"`
	MaxTokens        int           `json:"max_tokens,omitempty"`
	Streaming        bool          `json:"streaming"`
	AllowedTools     []string      `json:"allowed_tools,omitempty"`
	ContextRetention int           `json:"context_retention,omitempty"` // число запоминаемых сообщений (0 = без памяти)
	RoutingMode      string        `json:"routing_mode,omitempty"`      // custom_ai, original_alice, hybrid
	PreferredASR     string        `json:"preferred_asr,omitempty"`     // local, speechkit, cloud
	PreferredTTS     string        `json:"preferred_tts,omitempty"`     // local, speechkit, cloud
	Voice            VoiceProfile  `json:"voice,omitempty"`
	Limits           ProfileLimits `json:"limits,omitempty"`
	IsDefault        bool          `json:"is_default"`
	CreatedAt        time.Time     `json:"created_at"`
	UpdatedAt        time.Time     `json:"updated_at"`
}

// Clone создаёт глубокую копию профиля.
func (p *Profile) Clone() *Profile {
	c := *p
	if p.Temperature != nil {
		t := *p.Temperature
		c.Temperature = &t
	}
	if len(p.AllowedTools) > 0 {
		c.AllowedTools = append([]string(nil), p.AllowedTools...)
	}
	return &c
}

// Validate проверяет корректность параметров профиля.
func (p *Profile) Validate() error {
	p.ID = strings.TrimSpace(p.ID)
	if p.ID == "" {
		return fmt.Errorf("profile ID cannot be empty")
	}
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" {
		return fmt.Errorf("profile name cannot be empty")
	}
	if p.ProviderID == "" {
		return fmt.Errorf("profile provider_id is required")
	}
	if p.ModelID == "" {
		return fmt.Errorf("profile model_id is required")
	}
	if p.Temperature != nil && (*p.Temperature < 0.0 || *p.Temperature > 2.0) {
		return fmt.Errorf("temperature must be between 0.0 and 2.0")
	}
	if p.MaxTokens < 0 {
		return fmt.Errorf("max_tokens cannot be negative")
	}
	if p.ContextRetention < 0 {
		return fmt.Errorf("context_retention cannot be negative")
	}
	return nil
}

// ProfileStore — интерфейс персистентного хранения профилей ассистентов (SQLite).
type ProfileStore interface {
	SaveProfile(p *Profile) error
	ListProfiles() ([]*Profile, error)
	DeleteProfile(id string) error
}

// ProfileManager — потокобезопасный менеджер профилей ассистентов.
type ProfileManager struct {
	mu        sync.RWMutex
	profiles  map[string]*Profile
	defaultID string
	store     ProfileStore
}

// NewProfileManager создаёт новый ProfileManager с начальными профилями в памяти.
func NewProfileManager(initialProfiles []*Profile, defaultID string) (*ProfileManager, error) {
	return NewProfileManagerWithStore(initialProfiles, defaultID, nil)
}

// NewProfileManagerWithStore создаёт ProfileManager с поддержкой персистентного хранилища.
func NewProfileManagerWithStore(initialProfiles []*Profile, defaultID string, store ProfileStore) (*ProfileManager, error) {
	pm := &ProfileManager{
		profiles:  make(map[string]*Profile),
		defaultID: defaultID,
		store:     store,
	}

	for _, p := range initialProfiles {
		if err := p.Validate(); err != nil {
			return nil, fmt.Errorf("initial profile %q: %w", p.ID, err)
		}
		if p.CreatedAt.IsZero() {
			p.CreatedAt = time.Now().UTC()
		}
		if p.UpdatedAt.IsZero() {
			p.UpdatedAt = p.CreatedAt
		}
		pm.profiles[p.ID] = p.Clone()
	}

	// Загружаем сохранённые профили из базы данных (поверх конфигурации)
	if store != nil {
		stored, err := store.ListProfiles()
		if err == nil {
			for _, p := range stored {
				pm.profiles[p.ID] = p.Clone()
				if p.IsDefault {
					pm.defaultID = p.ID
				}
			}
		}
	}

	if pm.defaultID != "" && pm.profiles[pm.defaultID] != nil {
		pm.profiles[pm.defaultID].IsDefault = true
	}

	return pm, nil
}

// Get возвращает копию профиля по ID.
func (pm *ProfileManager) Get(id string) (*Profile, error) {
	pm.mu.RLock()
	defer pm.mu.RUnlock()

	p, ok := pm.profiles[id]
	if !ok {
		return nil, ErrProfileNotFound
	}
	return p.Clone(), nil
}

// GetDefault возвращает профиль по умолчанию или первый доступный.
func (pm *ProfileManager) GetDefault() (*Profile, error) {
	pm.mu.RLock()
	defer pm.mu.RUnlock()

	if pm.defaultID != "" {
		if p, ok := pm.profiles[pm.defaultID]; ok {
			return p.Clone(), nil
		}
	}
	for _, p := range pm.profiles {
		if p.IsDefault {
			return p.Clone(), nil
		}
	}
	for _, p := range pm.profiles {
		return p.Clone(), nil
	}
	return nil, ErrProfileNotFound
}

// List возвращает список всех зарегистрированных профилей.
func (pm *ProfileManager) List() []*Profile {
	pm.mu.RLock()
	defer pm.mu.RUnlock()

	result := make([]*Profile, 0, len(pm.profiles))
	for _, p := range pm.profiles {
		result = append(result, p.Clone())
	}
	return result
}

// Create регистрирует новый профиль.
func (pm *ProfileManager) Create(p *Profile) (*Profile, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}

	pm.mu.Lock()
	defer pm.mu.Unlock()

	if _, exists := pm.profiles[p.ID]; exists {
		return nil, fmt.Errorf("profile %q already exists", p.ID)
	}

	cp := p.Clone()
	cp.CreatedAt = time.Now().UTC()
	cp.UpdatedAt = cp.CreatedAt

	if cp.IsDefault {
		for _, existing := range pm.profiles {
			existing.IsDefault = false
		}
		pm.defaultID = cp.ID
	}

	pm.profiles[cp.ID] = cp

	if pm.store != nil {
		_ = pm.store.SaveProfile(cp)
	}

	return cp.Clone(), nil
}

// Update обновляет существующий профиль.
func (pm *ProfileManager) Update(id string, p *Profile) (*Profile, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}

	pm.mu.Lock()
	defer pm.mu.Unlock()

	existing, exists := pm.profiles[id]
	if !exists {
		return nil, ErrProfileNotFound
	}

	cp := p.Clone()
	cp.ID = id
	cp.CreatedAt = existing.CreatedAt
	cp.UpdatedAt = time.Now().UTC()

	if cp.IsDefault {
		for _, ex := range pm.profiles {
			ex.IsDefault = false
		}
		pm.defaultID = cp.ID
	}

	pm.profiles[id] = cp

	if pm.store != nil {
		_ = pm.store.SaveProfile(cp)
	}

	return cp.Clone(), nil
}

// Delete удаляет профиль по ID.
func (pm *ProfileManager) Delete(id string) error {
	pm.mu.Lock()
	defer pm.mu.Unlock()

	if _, exists := pm.profiles[id]; !exists {
		return ErrProfileNotFound
	}

	delete(pm.profiles, id)
	if pm.defaultID == id {
		pm.defaultID = ""
		for _, p := range pm.profiles {
			p.IsDefault = true
			pm.defaultID = p.ID
			break
		}
	}

	if pm.store != nil {
		_ = pm.store.DeleteProfile(id)
	}

	return nil
}
