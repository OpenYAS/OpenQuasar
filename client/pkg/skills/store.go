package skills

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	maxShoppingItems = 200
	maxNotes         = 200
	maxCustomPhrases = 100
)

type ShoppingItem struct {
	ID        string    `json:"id"`
	Text      string    `json:"text"`
	Checked   bool      `json:"checked,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

type NoteItem struct {
	ID        string    `json:"id"`
	Text      string    `json:"text"`
	CreatedAt time.Time `json:"created_at"`
}

type CustomPhrase struct {
	Phrase    string    `json:"phrase"`
	Reply     string    `json:"reply"`
	UpdatedAt time.Time `json:"updated_at"`
}

type persistedState struct {
	Shopping []ShoppingItem `json:"shopping,omitempty"`
	Notes    []NoteItem     `json:"notes,omitempty"`
	Phrases  []CustomPhrase `json:"phrases,omitempty"`
}

type StateStore struct {
	mu    sync.Mutex
	path  string
	state persistedState
}

func NewStateStore(path string) *StateStore {
	s := &StateStore{path: path}
	s.loadLocked()
	return s
}

func (s *StateStore) loadLocked() {
	if s.path == "" {
		return
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var loaded persistedState
	if json.Unmarshal(raw, &loaded) == nil {
		s.state = loaded
	}
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	if path == "" {
		return nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func (s *StateStore) saveLocked() error {
	if s.path == "" {
		return nil
	}
	data, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(s.path, append(data, '\n'), 0o600)
}

func newShortID(prefix string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return prefix + "_" + hex.EncodeToString(b[:])
}

func (s *StateStore) ListShopping() []ShoppingItem {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ShoppingItem, len(s.state.Shopping))
	copy(out, s.state.Shopping)
	return out
}

func (s *StateStore) AddShopping(text string) (ShoppingItem, error) {
	text = strings.TrimSpace(text)
	if text == "" || len([]rune(text)) > 160 {
		return ShoppingItem{}, errors.New("пункт списка покупок должен быть от 1 до 160 символов")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, it := range s.state.Shopping {
		if strings.EqualFold(it.Text, text) {
			return it, nil
		}
	}
	if len(s.state.Shopping) >= maxShoppingItems {
		return ShoppingItem{}, fmt.Errorf("достигнут лимит списка покупок (%d)", maxShoppingItems)
	}
	item := ShoppingItem{ID: newShortID("shop"), Text: text, CreatedAt: time.Now()}
	s.state.Shopping = append(s.state.Shopping, item)
	return item, s.saveLocked()
}

func (s *StateStore) RemoveShoppingByQuery(idOrText string) (bool, error) {
	q := strings.ToLower(strings.TrimSpace(idOrText))
	if q == "" {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, it := range s.state.Shopping {
		if strings.ToLower(it.ID) == q || strings.ToLower(it.Text) == q || strings.Contains(strings.ToLower(it.Text), q) {
			s.state.Shopping = append(s.state.Shopping[:i], s.state.Shopping[i+1:]...)
			return true, s.saveLocked()
		}
	}
	return false, nil
}

func (s *StateStore) ToggleShopping(id string, checked bool) (ShoppingItem, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, it := range s.state.Shopping {
		if it.ID == id {
			s.state.Shopping[i].Checked = checked
			return s.state.Shopping[i], true, s.saveLocked()
		}
	}
	return ShoppingItem{}, false, nil
}

func (s *StateStore) ClearShopping() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.Shopping = nil
	return s.saveLocked()
}

func (s *StateStore) ListNotes() []NoteItem {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]NoteItem, len(s.state.Notes))
	copy(out, s.state.Notes)
	return out
}

func (s *StateStore) AddNote(text string) (NoteItem, error) {
	text = strings.TrimSpace(text)
	if text == "" || len([]rune(text)) > 400 {
		return NoteItem{}, errors.New("заметка должна быть от 1 до 400 символов")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.state.Notes) >= maxNotes {
		return NoteItem{}, fmt.Errorf("достигнут лимит заметок (%d)", maxNotes)
	}
	item := NoteItem{ID: newShortID("note"), Text: text, CreatedAt: time.Now()}
	s.state.Notes = append(s.state.Notes, item)
	return item, s.saveLocked()
}

func (s *StateStore) RemoveNoteByQuery(idOrText string) (bool, error) {
	q := strings.ToLower(strings.TrimSpace(idOrText))
	if q == "" {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, it := range s.state.Notes {
		if strings.ToLower(it.ID) == q || strings.Contains(strings.ToLower(it.Text), q) {
			s.state.Notes = append(s.state.Notes[:i], s.state.Notes[i+1:]...)
			return true, s.saveLocked()
		}
	}
	return false, nil
}

func (s *StateStore) ListPhrases() []CustomPhrase {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]CustomPhrase, len(s.state.Phrases))
	copy(out, s.state.Phrases)
	return out
}

func (s *StateStore) SetPhrase(phrase, reply string) (CustomPhrase, error) {
	norm := normalizeSkillPhrase(phrase)
	reply = strings.TrimSpace(reply)
	if norm == "" || reply == "" || len([]rune(reply)) > 400 {
		return CustomPhrase{}, errors.New("укажите непустую фразу и ответ (до 400 символов)")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry := CustomPhrase{Phrase: norm, Reply: reply, UpdatedAt: time.Now()}
	for i, existing := range s.state.Phrases {
		if existing.Phrase == norm {
			s.state.Phrases[i] = entry
			return entry, s.saveLocked()
		}
	}
	if len(s.state.Phrases) >= maxCustomPhrases {
		return CustomPhrase{}, fmt.Errorf("достигнут лимит пользовательских фраз (%d)", maxCustomPhrases)
	}
	s.state.Phrases = append(s.state.Phrases, entry)
	return entry, s.saveLocked()
}

func (s *StateStore) RemovePhrase(phrase string) (bool, error) {
	norm := normalizeSkillPhrase(phrase)
	if norm == "" {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, existing := range s.state.Phrases {
		if existing.Phrase == norm {
			s.state.Phrases = append(s.state.Phrases[:i], s.state.Phrases[i+1:]...)
			return true, s.saveLocked()
		}
	}
	return false, nil
}

func (s *StateStore) MatchPhrase(normalized string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, existing := range s.state.Phrases {
		if existing.Phrase == normalized {
			return existing.Reply, true
		}
	}
	return "", false
}
