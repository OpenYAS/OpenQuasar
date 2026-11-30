package speech

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const ASRBytesPerSecond = 16000 * 2

var languageCode = regexp.MustCompile(`^[a-z]{2}$`)

type ASRConfig struct {
	Enabled         bool     `yaml:"enabled"`
	Backend         string   `yaml:"backend"` // "openai" (default) | "whisper_cpp" | "vosk_local"
	BaseURL         string   `yaml:"base_url"`
	APIKeyEnv       string   `yaml:"api_key_env"`
	Model           string   `yaml:"model"`
	Language        string   `yaml:"language"`
	AllowLoopback   bool     `yaml:"allow_loopback"`
	AllowPrivateIPs bool     `yaml:"allow_private_ips"`
	AllowedHosts    []string `yaml:"allowed_hosts"`
	AllowedProfiles []string `yaml:"allowed_profiles"`
	AllowedDevices  []string `yaml:"allowed_devices"`
	DefaultProfile  string   `yaml:"default_profile"`
	TimeoutSec      int      `yaml:"timeout_sec"`
	MaxDurationSec  int      `yaml:"max_duration_sec"`
	MaxConcurrent   int      `yaml:"max_concurrent"`
}

type ASRProvider interface {
	Recognize(context.Context, []byte) (string, error)
}

// StreamingASRProvider streams PCM16LE audio incrementally and reports optional
// partial hypotheses via onPartial before returning the final transcription.
type StreamingASRProvider interface {
	RecognizeStream(context.Context, io.Reader, func(string)) (string, error)
}

// WarmupProvider prepares an upstream runtime before the first live utterance.
type WarmupProvider interface {
	Warmup(context.Context) error
}

type ASRService struct {
	provider ASRProvider
	config   ASRConfig
	inFlight chan struct{}
	tracker  callTracker
}

func NewASR(cfg ASRConfig) (*ASRService, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	backend := strings.ToLower(strings.TrimSpace(cfg.Backend))
	if backend == "" {
		backend = "openai"
	}
	switch backend {
	case "openai", "whisper_cpp", "vosk_local":
	default:
		return nil, errors.New("unsupported ASR backend")
	}
	if backend == "whisper_cpp" && strings.TrimSpace(cfg.Model) == "" {
		cfg.Model = "whisper-cpp"
	}
	if backend == "vosk_local" && (cfg.Language != "ru" || cfg.Model != "vosk-model-small-ru-0.22" || cfg.APIKeyEnv != "") {
		return nil, errors.New("vosk_local requires language ru and the local Russian small model")
	}
	cfg.Backend = backend
	if strings.TrimSpace(cfg.Model) == "" || len(cfg.AllowedProfiles) == 0 || len(cfg.AllowedDevices) == 0 ||
		(cfg.Language != "" && !languageCode.MatchString(cfg.Language)) ||
		(cfg.DefaultProfile != "" && !slices.Contains(cfg.AllowedProfiles, cfg.DefaultProfile)) {
		return nil, errors.New("invalid ASR provider configuration")
	}
	if cfg.MaxDurationSec == 0 {
		cfg.MaxDurationSec = 10
	}
	if cfg.TimeoutSec == 0 {
		cfg.TimeoutSec = 10
	}
	if cfg.MaxConcurrent == 0 {
		cfg.MaxConcurrent = 2
	}
	if cfg.MaxDurationSec < 1 || cfg.MaxDurationSec > 16 || cfg.TimeoutSec < 1 || cfg.TimeoutSec > 120 ||
		cfg.MaxConcurrent < 1 || cfg.MaxConcurrent > 8 {
		return nil, errors.New("invalid ASR resource limits")
	}
	endpoint, key, h, err := newUpstreamClient(
		cfg.BaseURL, cfg.APIKeyEnv, cfg.AllowLoopback, cfg.AllowPrivateIPs, cfg.AllowedHosts, cfg.TimeoutSec, "ASR",
	)
	if err != nil {
		return nil, err
	}
	cfg.AllowedDevices = slices.Clone(cfg.AllowedDevices)
	cfg.AllowedProfiles = slices.Clone(cfg.AllowedProfiles)
	streamHTTP := &http.Client{
		Transport:     h.Transport,
		CheckRedirect: h.CheckRedirect,
	}
	var provider ASRProvider
	switch backend {
	case "vosk_local":
		if endpoint.Hostname() != "127.0.0.1" || endpoint.Scheme != "http" {
			return nil, errors.New("vosk_local requires an HTTP IPv4 loopback endpoint")
		}
		base := strings.TrimRight(endpoint.Path, "/")
		recURL := *endpoint
		recURL.Path = base + "/recognize"
		streamURL := *endpoint
		streamURL.Path = base + "/recognize/stream"
		healthURL := *endpoint
		healthURL.Path = base + "/health"
		provider = &voskRecognition{
			endpoint:       recURL.String(),
			streamEndpoint: streamURL.String(),
			healthEndpoint: healthURL.String(),
			http:           h,
			streamHTTP:     streamHTTP,
			maxBytes:       cfg.MaxDurationSec * ASRBytesPerSecond,
		}
	case "whisper_cpp":
		base := strings.TrimRight(endpoint.Path, "/")
		healthURL := *endpoint
		healthURL.Path = strings.TrimSuffix(base, "/v1") + "/health"
		endpoint.Path = base + "/inference"
		provider = &whisperCppRecognition{endpoint: endpoint.String(), healthEndpoint: healthURL.String(), language: cfg.Language, key: key, http: h}
	default:
		base := strings.TrimRight(endpoint.Path, "/")
		modelsURL := *endpoint
		modelsURL.Path = base + "/models"
		endpoint.Path = base + "/audio/transcriptions"
		provider = &openAIRecognition{endpoint: endpoint.String(), healthEndpoint: modelsURL.String(), model: cfg.Model, language: cfg.Language, key: key, http: h}
	}
	return &ASRService{provider: provider, config: cfg, inFlight: make(chan struct{}, cfg.MaxConcurrent)}, nil
}

func (s *ASRService) Backend() string        { return s.config.Backend }
func (s *ASRService) DefaultProfile() string { return s.config.DefaultProfile }
func (s *ASRService) MaxPCMBytes() int       { return s.config.MaxDurationSec * ASRBytesPerSecond }
func (s *ASRService) Model() string          { return s.config.Model }
func (s *ASRService) Language() string       { return s.config.Language }

// SupportsStreaming reports whether the service accepts chunked streaming uploads.
func (s *ASRService) SupportsStreaming() bool { return s != nil }

// SupportsStreamingPartials reports whether the upstream decoder emits live partial hypotheses.
func (s *ASRService) SupportsStreamingPartials() bool {
	if s == nil {
		return false
	}
	_, ok := s.provider.(StreamingASRProvider)
	return ok
}

func (s *ASRService) AllowsDevice(id string) bool {
	return id != "" && slices.Contains(s.config.AllowedDevices, id)
}

func (s *ASRService) AllowsProfile(id string) bool {
	if id == "" {
		id = s.config.DefaultProfile
	}
	return id != "" && slices.Contains(s.config.AllowedProfiles, id)
}

var ErrInvalidAudio = errors.New("invalid ASR audio")

func (s *ASRService) Recognize(ctx context.Context, pcm []byte) (string, error) {
	if len(pcm) == 0 || len(pcm)%2 != 0 || len(pcm) > s.MaxPCMBytes() {
		return "", ErrInvalidAudio
	}
	select {
	case s.inFlight <- struct{}{}:
		defer func() { <-s.inFlight }()
	default:
		return "", ErrBusy
	}
	started := time.Now()
	text, err := s.provider.Recognize(ctx, pcm)
	s.tracker.recordCall(time.Since(started), err, "batch", nil)
	return text, err
}

// RecognizeStream decodes live PCM16LE audio read from pcm, emitting optional
// partial hypotheses and returning the final trimmed transcription.
func (s *ASRService) RecognizeStream(ctx context.Context, pcm io.Reader, onPartial func(string)) (string, error) {
	if pcm == nil {
		return "", ErrInvalidAudio
	}
	select {
	case s.inFlight <- struct{}{}:
		defer func() { <-s.inFlight }()
	default:
		return "", ErrBusy
	}
	streamTimeout := time.Duration(s.config.MaxDurationSec+s.config.TimeoutSec) * time.Second
	streamCtx, cancel := context.WithTimeout(ctx, streamTimeout)
	defer cancel()

	started := time.Now()
	if sp, ok := s.provider.(StreamingASRProvider); ok {
		var partials uint64
		wrappedPartial := func(p string) {
			partials++
			if onPartial != nil {
				onPartial(p)
			}
		}
		text, err := sp.RecognizeStream(streamCtx, pcm, wrappedPartial)
		s.tracker.recordCall(time.Since(started), err, "stream", &partials)
		return text, err
	}
	// Batch upstreams (whisper_cpp, openai) still benefit from overlapping
	// network upload during live capture before running final decode.
	buf, err := readValidatedPCM(pcm, s.MaxPCMBytes())
	if err != nil {
		s.tracker.recordCall(time.Since(started), err, "stream_buffered", nil)
		return "", err
	}
	text, err := s.provider.Recognize(streamCtx, buf)
	s.tracker.recordCall(time.Since(started), err, "stream_buffered", nil)
	return text, err
}

// Warmup primes the configured ASR runtime when supported by the backend.
func (s *ASRService) Warmup(ctx context.Context) error {
	if s == nil {
		return nil
	}
	if wp, ok := s.provider.(WarmupProvider); ok {
		started := time.Now()
		err := wp.Warmup(ctx)
		s.tracker.recordWarmup(time.Since(started), err)
		return err
	}
	return nil
}

// Telemetry returns observed runtime latency and execution counters.
func (s *ASRService) Telemetry() (RuntimeTelemetry, bool) {
	if s == nil {
		return RuntimeTelemetry{}, false
	}
	return s.tracker.snapshot()
}

// CheckHealth probes configured upstream ASR availability.
func (s *ASRService) CheckHealth(ctx context.Context) HealthStatus {
	if s == nil {
		return HealthStatus{Configured: false, Status: "not_configured"}
	}
	return checkProviderHealth(ctx, s.provider, HealthStatus{
		Backend:           s.config.Backend,
		Model:             s.config.Model,
		Language:          s.config.Language,
		Streaming:         s.SupportsStreaming(),
		StreamingPartials: s.SupportsStreamingPartials(),
	})
}

func readValidatedPCM(r io.Reader, maxBytes int) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r, int64(maxBytes)+1))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.As(err, &mbe) {
			return nil, err
		}
		return nil, ErrInvalidAudio
	}
	if len(raw) == 0 || len(raw)%2 != 0 || len(raw) > maxBytes {
		return nil, ErrInvalidAudio
	}
	return raw, nil
}

type openAIRecognition struct {
	endpoint, healthEndpoint, model, language, key string
	http                                           *http.Client
}

func (p *openAIRecognition) checkHealth(ctx context.Context) error {
	return probeHealthPaths(ctx, p.http, p.key, p.healthEndpoint)
}

type voskRecognition struct {
	endpoint       string
	streamEndpoint string
	healthEndpoint string
	http           *http.Client
	streamHTTP     *http.Client
	maxBytes       int
}

func (p *voskRecognition) Recognize(ctx context.Context, pcm []byte) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(pcm))
	if err != nil {
		return "", ErrUpstream
	}
	req.Header.Set("Content-Type", "application/octet-stream") // 16 kHz mono PCM16LE
	return requestASR(p.http, req, "")
}

type limitedPCMStream struct {
	r        io.Reader
	maxBytes int
	mu       sync.Mutex
	total    int
	err      error
}

func (l *limitedPCMStream) Read(p []byte) (int, error) {
	n, err := l.r.Read(p)
	if n > 0 {
		l.mu.Lock()
		l.total += n
		if l.total > l.maxBytes && l.err == nil {
			l.err = ErrInvalidAudio
		}
		over := l.err != nil
		l.mu.Unlock()
		if over {
			return 0, ErrInvalidAudio
		}
	}
	if errors.Is(err, io.EOF) {
		l.mu.Lock()
		if (l.total == 0 || l.total%2 != 0 || l.total > l.maxBytes) && l.err == nil {
			l.err = ErrInvalidAudio
		}
		l.mu.Unlock()
	} else if err != nil {
		l.mu.Lock()
		if l.err == nil {
			l.err = err
		}
		l.mu.Unlock()
	}
	return n, err
}

func (l *limitedPCMStream) readErr() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.err
}

func (p *voskRecognition) RecognizeStream(ctx context.Context, pcm io.Reader, onPartial func(string)) (string, error) {
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	body := &limitedPCMStream{r: pcm, maxBytes: p.maxBytes}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, p.streamEndpoint, body)
	if err != nil {
		return "", ErrUpstream
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Accept", "application/x-ndjson")
	req.ContentLength = -1

	resp, err := p.streamHTTP.Do(req)
	if rErr := body.readErr(); rErr != nil {
		var mbe *http.MaxBytesError
		if errors.Is(rErr, ErrInvalidAudio) || errors.As(rErr, &mbe) {
			return "", rErr
		}
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return "", err
	}
	if err != nil {
		return "", ErrUpstream
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", ErrUpstream
	}

	const maxLine = 16 << 10
	scanner := bufio.NewScanner(io.LimitReader(resp.Body, 512<<10))
	scanner.Buffer(make([]byte, 4096), maxLine)

	var lastPartial, finalText string
	var gotFinal bool
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var ev struct {
			Type  string `json:"type"`
			Text  string `json:"text"`
			Error string `json:"error"`
		}
		if json.Unmarshal([]byte(line), &ev) != nil || len(ev.Text) > 8192 {
			return "", ErrUpstream
		}
		switch ev.Type {
		case "partial":
			txt := strings.TrimSpace(ev.Text)
			if txt != "" && txt != lastPartial {
				lastPartial = txt
				if onPartial != nil {
					onPartial(txt)
				}
			}
		case "final":
			finalText = strings.TrimSpace(ev.Text)
			gotFinal = true
		case "error":
			if rErr := body.readErr(); rErr != nil {
				var mbe *http.MaxBytesError
				if errors.Is(rErr, ErrInvalidAudio) || errors.As(rErr, &mbe) {
					return "", rErr
				}
			}
			return "", ErrUpstream
		default:
			return "", ErrUpstream
		}
	}
	if rErr := body.readErr(); rErr != nil {
		var mbe *http.MaxBytesError
		if errors.Is(rErr, ErrInvalidAudio) || errors.As(rErr, &mbe) {
			return "", rErr
		}
	}
	if scanErr := scanner.Err(); scanErr != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(ctx.Err(), context.Canceled) {
			return "", ctx.Err()
		}
		return "", ErrUpstream
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !gotFinal {
		return "", ErrUpstream
	}
	return finalText, nil
}

func (p *voskRecognition) checkHealth(ctx context.Context) error {
	return probeHealthPaths(ctx, p.http, "", p.healthEndpoint)
}

func (p *voskRecognition) Warmup(ctx context.Context) error {
	return p.checkHealth(ctx)
}

func (p *openAIRecognition) Recognize(ctx context.Context, pcm []byte) (string, error) {
	fields := map[string]string{
		"model":           p.model,
		"response_format": "json",
	}
	if p.language != "" {
		fields["language"] = p.language
	}
	return postWAVMultipart(ctx, p.http, p.endpoint, p.key, fields, pcm)
}

// whisperCppRecognition calls a standalone whisper.cpp `--server` /inference endpoint.
type whisperCppRecognition struct {
	endpoint, healthEndpoint, language, key string
	http                                    *http.Client
}

func (p *whisperCppRecognition) checkHealth(ctx context.Context) error {
	return probeHealthPaths(ctx, p.http, p.key, p.healthEndpoint)
}

func (p *whisperCppRecognition) Recognize(ctx context.Context, pcm []byte) (string, error) {
	fields := map[string]string{
		"response_format": "json",
		"temperature":     "0.0",
	}
	if p.language != "" {
		fields["language"] = p.language
	}
	return postWAVMultipart(ctx, p.http, p.endpoint, p.key, fields, pcm)
}

func (p *whisperCppRecognition) Warmup(ctx context.Context) error {
	// 500 ms silent PCM16LE wakes CPU/CUDA kernel caches without sending external traffic.
	silence := make([]byte, ASRBytesPerSecond/2)
	_, err := p.Recognize(ctx, silence)
	return err
}

func postWAVMultipart(ctx context.Context, client *http.Client, endpoint, bearerKey string, fields map[string]string, pcm []byte) (string, error) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for k, v := range fields {
		if err := writer.WriteField(k, v); err != nil {
			return "", ErrUpstream
		}
	}
	file, err := writer.CreateFormFile("file", "utterance.wav")
	if err != nil {
		return "", ErrUpstream
	}
	if err := writeASRWAV(file, pcm); err != nil {
		return "", ErrUpstream
	}
	if err := writer.Close(); err != nil {
		return "", ErrUpstream
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &body)
	if err != nil {
		return "", ErrUpstream
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	return requestASR(client, req, bearerKey)
}

func requestASR(client *http.Client, req *http.Request, bearerKey string) (string, error) {
	req.Header.Set("Accept", "application/json")
	if bearerKey != "" {
		req.Header.Set("Authorization", "Bearer "+bearerKey)
	}
	resp, err := client.Do(req)
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return "", err
	}
	if err != nil {
		return "", ErrUpstream
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", ErrUpstream
	}
	const max = 64 << 10
	raw, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return "", err
	}
	var result struct {
		Text *string `json:"text"`
	}
	if err != nil || len(raw) > max || json.Unmarshal(raw, &result) != nil || result.Text == nil || len(*result.Text) > 8192 {
		return "", ErrUpstream
	}
	return strings.TrimSpace(*result.Text), nil
}

func writeASRWAV(w io.Writer, pcm []byte) error {
	var h [44]byte
	copy(h[:], "RIFF")
	copy(h[8:], "WAVEfmt ")
	copy(h[36:], "data")
	binary.LittleEndian.PutUint32(h[4:], uint32(len(pcm)+36))
	binary.LittleEndian.PutUint32(h[16:], 16)
	binary.LittleEndian.PutUint16(h[20:], 1)
	binary.LittleEndian.PutUint16(h[22:], 1)
	binary.LittleEndian.PutUint32(h[24:], 16000)
	binary.LittleEndian.PutUint32(h[28:], ASRBytesPerSecond)
	binary.LittleEndian.PutUint16(h[32:], 2)
	binary.LittleEndian.PutUint16(h[34:], 16)
	binary.LittleEndian.PutUint32(h[40:], uint32(len(pcm)))
	if _, err := w.Write(h[:]); err != nil {
		return err
	}
	_, err := w.Write(pcm)
	return err
}
