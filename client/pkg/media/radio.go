package media

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"openquasar/pkg/netguard"
)

const (
	maxPlaylistBytes = 64 << 10
	maxRadioStations = 64
	maxRedirectHops  = 3
)

// URLPolicy constrains outbound HTTP(S) destinations for user-supplied URLs and playlists.
type URLPolicy struct {
	AllowPrivateIPs bool
	AllowLoopback   bool
	AllowedHosts    []string
	Resolver        netguard.Resolver `json:"-"`
}

func (p URLPolicy) netguardOptions() netguard.URLOptions {
	return netguard.URLOptions{
		IP: netguard.IPOptions{
			AllowPrivateIPs: p.AllowPrivateIPs,
			AllowLoopback:   p.AllowLoopback,
		},
		AllowedHosts: p.AllowedHosts,
		MaxRedirects: maxRedirectHops,
		Resolver:     p.Resolver,
	}
}

// ValidateMediaURL checks scheme, userinfo, and SSRF IP restrictions for media URLs.
func ValidateMediaURL(ctx context.Context, rawURL string, policy URLPolicy) (*url.URL, error) {
	u, _, err := netguard.ValidateURL(ctx, rawURL, policy.netguardOptions())
	return u, err
}

// NewSafeHTTPClient builds a bounded HTTP client with IP-pinned DNS resolution
// that re-validates every dial and redirect under URLPolicy.
func NewSafeHTTPClient(policy URLPolicy, timeout time.Duration) *http.Client {
	return netguard.NewSafeHTTPClient(policy.netguardOptions(), timeout)
}

func isPlaylistResponse(rawURL, contentType string) (isM3U, isPLS bool) {
	ct := strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
	path := strings.ToLower(rawURL)
	if q := strings.IndexByte(path, '?'); q >= 0 {
		path = path[:q]
	}
	switch {
	case ct == "audio/x-scpls" || ct == "application/pls+xml" || strings.HasSuffix(path, ".pls"):
		return false, true
	case ct == "audio/x-mpegurl" || ct == "audio/mpegurl" || ct == "application/vnd.apple.mpegurl" ||
		ct == "application/x-mpegurl" || strings.HasSuffix(path, ".m3u") || strings.HasSuffix(path, ".m3u8"):
		return true, false
	default:
		return false, false
	}
}

// ParsePlaylist extracts HTTP(S) tracks from bounded .m3u/.m3u8 or .pls internet radio playlists.
func ParsePlaylist(baseURL, contentType string, body []byte) ([]TrackMetadata, bool) {
	isM3U, isPLS := isPlaylistResponse(baseURL, contentType)
	if !isM3U && !isPLS {
		return nil, false
	}
	if len(body) > maxPlaylistBytes {
		body = body[:maxPlaylistBytes]
	}
	base, _ := url.Parse(baseURL)
	resolveHTTP := func(raw string) (string, bool) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return "", false
		}
		u, err := url.Parse(raw)
		if err != nil {
			return "", false
		}
		if !u.IsAbs() && base != nil {
			u = base.ResolveReference(u)
		}
		if u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" {
			return "", false
		}
		return u.String(), true
	}

	scanner := bufio.NewScanner(bytes.NewReader(body))
	var tracks []TrackMetadata
	if isPLS {
		files := map[string]string{}
		titles := map[string]string{}
		var order []string
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if eq := strings.IndexByte(line, '='); eq > 0 {
				k := strings.TrimSpace(line[:eq])
				v := strings.TrimSpace(line[eq+1:])
				low := strings.ToLower(k)
				if strings.HasPrefix(low, "file") {
					idx := low[4:]
					if _, seen := files[idx]; !seen {
						order = append(order, idx)
					}
					files[idx] = v
				} else if strings.HasPrefix(low, "title") {
					titles[low[5:]] = v
				}
			}
		}
		for _, idx := range order {
			if u, ok := resolveHTTP(files[idx]); ok {
				tracks = append(tracks, TrackMetadata{URL: u, Title: titles[idx], Type: "radio"})
			}
		}
		return tracks, true
	}

	pendingTitle := ""
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#EXTINF:") {
			if comma := strings.IndexByte(line, ','); comma >= 0 {
				pendingTitle = strings.TrimSpace(line[comma+1:])
			}
			continue
		}
		if strings.HasPrefix(line, "#") {
			continue
		}
		if u, ok := resolveHTTP(line); ok {
			tracks = append(tracks, TrackMetadata{URL: u, Title: pendingTitle, Type: "radio"})
			pendingTitle = ""
		}
	}
	return tracks, true
}

// RadioStation represents a user-saved favorite HTTP(S) radio stream or playlist.
type RadioStation struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	URL  string `json:"url"`
}

// StationStore persists user favorite radio stations in a JSON file.
type StationStore struct {
	mu       sync.Mutex
	path     string
	stations []RadioStation
}

func NewStationStore(path string) *StationStore {
	s := &StationStore{path: path}
	if path != "" {
		s.load()
	}
	return s
}

func (s *StationStore) load() {
	raw, err := readFileSmall(s.path)
	if err != nil {
		return
	}
	var list []RadioStation
	if json.Unmarshal(raw, &list) == nil {
		if len(list) > maxRadioStations {
			list = list[:maxRadioStations]
		}
		s.stations = list
	}
}

func (s *StationStore) saveLocked() error {
	return writeJSONAtomic(s.path, s.stations)
}

func (s *StationStore) List() []RadioStation {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.stations)
}

func (s *StationStore) Get(id string) (RadioStation, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, st := range s.stations {
		if st.ID == id {
			return st, true
		}
	}
	return RadioStation{}, false
}

func (s *StationStore) FindByName(query string) (RadioStation, bool) {
	q := strings.ToLower(strings.TrimSpace(query))
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.stations) == 0 {
		return RadioStation{}, false
	}
	if q == "" {
		return s.stations[0], true
	}
	for _, st := range s.stations {
		if strings.Contains(strings.ToLower(st.Name), q) {
			return st, true
		}
	}
	return RadioStation{}, false
}

func (s *StationStore) Add(id, name, rawURL string, policy URLPolicy) (RadioStation, error) {
	name = strings.TrimSpace(name)
	rawURL = strings.TrimSpace(rawURL)
	if name == "" || len(name) > 80 {
		return RadioStation{}, errors.New("station name must be 1..80 characters")
	}
	if _, err := ValidateMediaURL(context.Background(), rawURL, policy); err != nil {
		return RadioStation{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == "" {
		var b [4]byte
		_, _ = rand.Read(b[:])
		id = "radio_" + hex.EncodeToString(b[:])
	}
	entry := RadioStation{ID: id, Name: name, URL: rawURL}
	for i := range s.stations {
		if s.stations[i].ID == id {
			s.stations[i] = entry
			return entry, s.saveLocked()
		}
	}
	if len(s.stations) >= maxRadioStations {
		return RadioStation{}, fmt.Errorf("maximum number of saved stations (%d) reached", maxRadioStations)
	}
	s.stations = append(s.stations, entry)
	return entry, s.saveLocked()
}

func (s *StationStore) Remove(id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, st := range s.stations {
		if st.ID == id {
			s.stations = append(s.stations[:i], s.stations[i+1:]...)
			return true, s.saveLocked()
		}
	}
	return false, nil
}
