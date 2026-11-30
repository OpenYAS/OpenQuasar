package media

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	maxFavoriteTracks = 200
	maxHistoryEntries = 100
)

type HistoryEntry struct {
	Track    TrackMetadata `json:"track"`
	PlayedAt time.Time     `json:"played_at"`
}

func trackIdentityKey(meta TrackMetadata) string {
	if lp := strings.TrimSpace(meta.LocalPath); lp != "" {
		return localURLScheme + lp
	}
	return strings.TrimSpace(meta.URL)
}

func readFileSmall(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() > 4<<20 {
		return nil, errors.New("state file exceeds 4 MiB safety limit")
	}
	return os.ReadFile(path)
}

func jsonUnmarshalStrict(raw []byte, dst any) error {
	return json.Unmarshal(raw, dst)
}

func writeJSONAtomic(path string, v any) error {
	if path == "" {
		return nil
	}
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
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
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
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

type FavoritesStore struct {
	mu     sync.Mutex
	path   string
	tracks []TrackMetadata
}

func NewFavoritesStore(path string) *FavoritesStore {
	s := &FavoritesStore{path: path}
	if path != "" {
		if raw, err := os.ReadFile(path); err == nil {
			_ = json.Unmarshal(raw, &s.tracks)
		}
	}
	return s
}

func (s *FavoritesStore) List() []TrackMetadata {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]TrackMetadata, len(s.tracks))
	copy(out, s.tracks)
	return out
}

func (s *FavoritesStore) Add(meta TrackMetadata) (bool, error) {
	key := trackIdentityKey(meta)
	if key == "" {
		return false, errors.New("track must have url or local_path")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.tracks {
		if trackIdentityKey(t) == key {
			return false, nil
		}
	}
	if len(s.tracks) >= maxFavoriteTracks {
		s.tracks = s.tracks[1:]
	}
	s.tracks = append(s.tracks, meta)
	return true, writeJSONAtomic(s.path, s.tracks)
}

func (s *FavoritesStore) Remove(key string) (bool, error) {
	q := strings.ToLower(strings.TrimSpace(key))
	if q == "" {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, t := range s.tracks {
		if strings.ToLower(trackIdentityKey(t)) == q || strings.ToLower(t.Title) == q {
			s.tracks = append(s.tracks[:i], s.tracks[i+1:]...)
			return true, writeJSONAtomic(s.path, s.tracks)
		}
	}
	return false, nil
}

type HistoryStore struct {
	mu      sync.Mutex
	path    string
	entries []HistoryEntry
}

func NewHistoryStore(path string) *HistoryStore {
	s := &HistoryStore{path: path}
	if path != "" {
		if raw, err := os.ReadFile(path); err == nil {
			_ = json.Unmarshal(raw, &s.entries)
		}
	}
	return s
}

func (s *HistoryStore) List() []HistoryEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]HistoryEntry, len(s.entries))
	copy(out, s.entries)
	return out
}

func (s *HistoryStore) Record(meta TrackMetadata) error {
	key := trackIdentityKey(meta)
	if key == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.entries) > 0 && trackIdentityKey(s.entries[0].Track) == key {
		s.entries[0].PlayedAt = time.Now()
		s.entries[0].Track = meta
		return writeJSONAtomic(s.path, s.entries)
	}
	entry := HistoryEntry{Track: meta, PlayedAt: time.Now()}
	s.entries = append([]HistoryEntry{entry}, s.entries...)
	if len(s.entries) > maxHistoryEntries {
		s.entries = s.entries[:maxHistoryEntries]
	}
	return writeJSONAtomic(s.path, s.entries)
}

func (s *HistoryStore) Clear() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries = nil
	return writeJSONAtomic(s.path, s.entries)
}
