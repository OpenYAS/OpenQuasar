package wakeword

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// SanitizeWordName валидирует и очищает имя ключевого слова от разделителей путей,
// точек, управляющих символов и попыток path traversal (OQ-A03).
func SanitizeWordName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." {
		return ""
	}
	for _, r := range name {
		if r == '/' || r == '\\' || r == 0 || r == ':' || r == '*' || r == '?' || r == '"' || r == '<' || r == '>' || r == '|' {
			return ""
		}
		if r < 32 && r != '\t' {
			return ""
		}
	}
	clean := filepath.Clean(name)
	if clean == "." || clean == ".." || strings.Contains(clean, "..") {
		return ""
	}
	return clean
}

// Store — персистентность слов и шаблонов на flash
// (/data/openquasar/wakeword/templates.json переживает перезагрузку).
type Store struct {
	dir    string
	saveMu sync.Mutex // атомарная запись: конкурентные Save пишут один tmp
}

// NewStore создает хранилище в каталоге dir.
func NewStore(dir string) *Store {
	return &Store{dir: dir}
}

// StoreDoc — формат файла templates.json.
type StoreDoc struct {
	Words []Word `json:"words"`
}

// Load читает слова из templates.json (пустой набор, если файла нет).
func (s *Store) Load() ([]Word, error) {
	b, err := os.ReadFile(s.docPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var doc StoreDoc
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, fmt.Errorf("wakeword store: parse %s: %w", s.docPath(), err)
	}
	return doc.Words, nil
}

// Save атомарно пишет слова (tmp + rename, чтобы обрыв питания не портил файл).
func (s *Store) Save(words []Word) error {
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(StoreDoc{Words: words}, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.docPath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.docPath())
}

// TakesDir возвращает каталог записей слова внутри s.dir.
func (s *Store) TakesDir(word string) string {
	clean := SanitizeWordName(word)
	if clean == "" {
		clean = "_invalid_"
	}
	return filepath.Join(s.dir, "words", clean, "takes")
}

// SafeOpenTake безопасно открывает WAV-файл дубля с использованием os.OpenRoot,
// предотвращая path traversal и выход за пределы разрешённого каталога через symlinks (OQ-A03).
func (s *Store) SafeOpenTake(word, name string) (*os.File, os.FileInfo, error) {
	cleanWord := SanitizeWordName(word)
	if cleanWord == "" {
		return nil, nil, errors.New("invalid word name")
	}
	cleanName := filepath.Base(name)
	if cleanName != name || cleanName == "." || cleanName == ".." || filepath.Ext(cleanName) != ".wav" {
		return nil, nil, errors.New("invalid wav file name")
	}
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return nil, nil, err
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()

	relPath := filepath.Join("words", cleanWord, "takes", cleanName)
	f, err := root.Open(relPath)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		f.Close()
		return nil, nil, errors.New("not a regular file")
	}
	return f, info, nil
}

// SaveTake пишет WAV-запись дубля (n — порядковый номер).
func (s *Store) SaveTake(word string, n int, samples []int16, sampleRate int) (string, error) {
	cleanWord := SanitizeWordName(word)
	if cleanWord == "" {
		return "", errors.New("invalid word name")
	}
	dir := s.TakesDir(cleanWord)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, fmt.Sprintf("take_%02d.wav", n))
	return path, writeWav(path, samples, sampleRate)
}

// ListTakes возвращает пути WAV-дублей слова.
func (s *Store) ListTakes(word string) []string {
	cleanWord := SanitizeWordName(word)
	if cleanWord == "" {
		return nil
	}
	entries, err := os.ReadDir(s.TakesDir(cleanWord))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".wav" {
			out = append(out, filepath.Join(s.TakesDir(cleanWord), e.Name()))
		}
	}
	return out
}

// DeleteTake удаляет дубль по имени файла безопасно внутри root каталога.
func (s *Store) DeleteTake(word, name string) error {
	cleanWord := SanitizeWordName(word)
	if cleanWord == "" {
		return errors.New("invalid word name")
	}
	cleanName := filepath.Base(name)
	if cleanName != name || cleanName == "." || cleanName == ".." || filepath.Ext(cleanName) != ".wav" {
		return errors.New("invalid wav file name")
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return err
	}
	defer root.Close()
	relPath := filepath.Join("words", cleanWord, "takes", cleanName)
	return root.Remove(relPath)
}

func (s *Store) docPath() string {
	return filepath.Join(s.dir, "templates.json")
}
