package ai

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"slices"
	"sync"
	"time"
)

// Session — изолированная диалоговая сессия устройства.
type Session struct {
	ID           string    `json:"id"`
	DeviceID     string    `json:"device_id"`
	ProfileID    string    `json:"profile_id"`
	CreatedAt    time.Time `json:"created_at"`
	LastActive   time.Time `json:"last_active"`
	MaxRetention int       `json:"max_retention"`
	Messages     []Message `json:"messages"`
	generation   uint64
}

// SessionSummary — сводка сессии без полного текста сообщений (для списков).
type SessionSummary struct {
	ID           string    `json:"id"`
	DeviceID     string    `json:"device_id"`
	ProfileID    string    `json:"profile_id"`
	CreatedAt    time.Time `json:"created_at"`
	LastActive   time.Time `json:"last_active"`
	MessageCount int       `json:"message_count"`
}

// SessionManager управляет диалоговыми сессиями в оперативной памяти с изоляцией
// по устройствам, ограничением истории (FIFO) и автоматической очисткой по TTL.
type SessionManager struct {
	mu           sync.RWMutex
	sessions     map[string]*Session // sessionID -> Session
	defaultTTL   time.Duration
	maxRetention int
	stopCh       chan struct{}
	generation   uint64
}

// NewSessionManager создаёт менеджер сессий.
func NewSessionManager(defaultTTL time.Duration, defaultRetention int) *SessionManager {
	if defaultTTL <= 0 {
		defaultTTL = 30 * time.Minute
	}
	if defaultRetention <= 0 {
		defaultRetention = 10
	}

	sm := &SessionManager{
		sessions:     make(map[string]*Session),
		defaultTTL:   defaultTTL,
		maxRetention: defaultRetention,
		stopCh:       make(chan struct{}),
	}

	// Фоновая очистка устаревших сессий раз в 5 минут
	go sm.cleanupLoop(5 * time.Minute)

	return sm
}

func (sm *SessionManager) Close() {
	select {
	case <-sm.stopCh:
	default:
		close(sm.stopCh)
	}
}

func (sm *SessionManager) cleanupLoop(interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-sm.stopCh:
			return
		case <-ticker.C:
			sm.CleanupExpired(sm.defaultTTL)
		}
	}
}

// GenerateSessionID создаёт случайный безопасный идентификатор сессии.
func GenerateSessionID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("sess_%d", time.Now().UnixNano())
	}
	return "sess_" + hex.EncodeToString(b)
}

// GetOrCreate возвращает существующую сессию или создаёт новую для данного устройства.
func (sm *SessionManager) GetOrCreate(deviceID, sessionID, profileID string, retention int) (*Session, error) {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	now := time.Now().UTC()

	if sessionID != "" {
		if s, ok := sm.sessions[sessionID]; ok {
			if s.DeviceID != deviceID {
				return nil, ErrSessionNotFound
			}
			s.LastActive = now
			if profileID != "" {
				s.ProfileID = profileID
			}
			return sessionSnapshot(s), nil
		}
	}

	if sessionID == "" {
		for {
			sessionID = GenerateSessionID()
			if sm.sessions[sessionID] == nil {
				break
			}
		}
	}

	if retention <= 0 {
		retention = sm.maxRetention
	}

	sm.generation++
	newSession := &Session{
		ID:           sessionID,
		DeviceID:     deviceID,
		ProfileID:    profileID,
		CreatedAt:    now,
		LastActive:   now,
		MaxRetention: retention,
		Messages:     make([]Message, 0, retention),
		generation:   sm.generation,
	}

	sm.sessions[sessionID] = newSession
	return sessionSnapshot(newSession), nil
}

func sessionSnapshot(session *Session) *Session {
	snapshot := *session
	snapshot.Messages = slices.Clone(session.Messages)
	return &snapshot
}

// Get возвращает сессию с проверкой прав устройства.
func (sm *SessionManager) Get(deviceID, sessionID string) (*Session, error) {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	s, ok := sm.sessions[sessionID]
	if !ok {
		return nil, ErrSessionNotFound
	}
	// Изоляция: устройство может получить доступ только к своей сессии
	if deviceID != "" && s.DeviceID != deviceID {
		return nil, ErrSessionNotFound
	}
	return sessionSnapshot(s), nil
}

// AppendMessages добавляет сообщения в историю сессии с соблюдением лимита MaxRetention.
func (sm *SessionManager) AppendMessages(session *Session, msgs ...Message) error {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	s := sm.sessions[session.ID]
	if s == nil || s.generation != session.generation {
		return ErrSessionNotFound
	}

	s.LastActive = time.Now().UTC()
	for _, m := range msgs {
		if m.CreatedAt.IsZero() {
			m.CreatedAt = s.LastActive
		}
		s.Messages = append(s.Messages, m)
	}

	// Truncate to MaxRetention (FIFO)
	if s.MaxRetention > 0 && len(s.Messages) > s.MaxRetention {
		excess := len(s.Messages) - s.MaxRetention
		s.Messages = s.Messages[excess:]
	}
	return nil
}

// ListForDevice возвращает сводки сессий конкретного устройства (или всех при deviceID == "").
func (sm *SessionManager) ListForDevice(deviceID string) []SessionSummary {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	var result []SessionSummary
	for _, s := range sm.sessions {
		if deviceID == "" || s.DeviceID == deviceID {
			result = append(result, SessionSummary{
				ID:           s.ID,
				DeviceID:     s.DeviceID,
				ProfileID:    s.ProfileID,
				CreatedAt:    s.CreatedAt,
				LastActive:   s.LastActive,
				MessageCount: len(s.Messages),
			})
		}
	}
	return result
}

// Delete удаляет сессию с проверкой владения устройством.
func (sm *SessionManager) Delete(deviceID, sessionID string) error {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	s, ok := sm.sessions[sessionID]
	if !ok {
		return ErrSessionNotFound
	}
	if deviceID != "" && s.DeviceID != deviceID {
		return ErrSessionNotFound
	}

	delete(sm.sessions, sessionID)
	return nil
}

// CleanupExpired удаляет сессии, время неактивности которых превысило ttl.
func (sm *SessionManager) CleanupExpired(ttl time.Duration) int {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	now := time.Now().UTC()
	removed := 0

	for id, s := range sm.sessions {
		if now.Sub(s.LastActive) > ttl {
			delete(sm.sessions, id)
			removed++
		}
	}
	return removed
}
