// Package asr — ASR Provider для локального голосового пайплайна OpenQuasar.
//
// ServerProvider — транспортный адаптер к ASR-эндпоинту OpenQuasar Server
// (POST /api/v1/asr/recognize): авторизация устройства, сырой PCM
// (НЕ WAV-контейнер), жёсткие лимиты запроса и ответа, ровно один HTTP-запрос
// без повторов, полная поддержка context.Context.
//
// Server may return 501 ASR_BACKEND_NOT_CONFIGURED when recognition is disabled.
package asr

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// FormatPCM16kMono — формат аудио локального Voice Pipeline: mono, 16 кГц,
// S16_LE, сырой PCM без контейнера. Значение передаётся заголовком
// X-ASR-Format и проверяется сервером.
const FormatPCM16kMono = "pcm;s16le;rate=16000;channels=1"

// DefaultTimeout — бюджет одного запроса распознавания.
const DefaultTimeout = 10 * time.Second

// DefaultStreamTimeout — бюджет одной потоковой сессии распознавания.
const DefaultStreamTimeout = 20 * time.Second

// DefaultMaxRequestBytes — лимит исходного аудио: 7-секундная фраза
// 16 кГц моно S16 (~224 КБ) плюс запас.
const DefaultMaxRequestBytes = 320 * 1024

// DefaultMaxResponseBytes — лимит ответа сервера (защита от OOM).
const DefaultMaxResponseBytes = 64 * 1024

// Config — параметры провайдера.
type Config struct {
	// URL — полный адрес эндпоинта, например
	// https://server.example/api/v1/asr/recognize. Обязателен.
	URL string
	// StreamURL — опциональный адрес streaming-эндпоинта. Если пуст,
	// выводится из URL (/api/v1/asr/recognize -> /api/v1/asr/recognize/stream).
	StreamURL string
	// DeviceID и Token — существующая регистрация устройства на сервере
	// (те же полномочия, что и для Wire v1 сессии). Обязательны.
	DeviceID string
	Token    string
	Profile  string
	// Timeout — бюджет одного запроса (по умолчанию DefaultTimeout).
	Timeout time.Duration
	// StreamTimeout — бюджет потокового распознавания (по умолчанию DefaultStreamTimeout).
	StreamTimeout time.Duration
	// MaxRequestBytes — лимит размера исходного PCM.
	MaxRequestBytes int
	// MaxResponseBytes — лимит размера ответа сервера.
	MaxResponseBytes int
	// Client — переопределяемый HTTP-клиент (для тестов).
	Client *http.Client
}

// Provider реализует alice.ASRProvider поверх HTTP-транспорта OpenQuasar Server.
type Provider struct {
	cfg        Config
	http       *http.Client
	streamHTTP *http.Client
}

// NewServerProvider создаёт провайдер с нормализованными дефолтами.
func NewServerProvider(cfg Config) *Provider {
	if cfg.StreamTimeout <= 0 {
		if cfg.Timeout > 0 {
			cfg.StreamTimeout = cfg.Timeout
		} else {
			cfg.StreamTimeout = DefaultStreamTimeout
		}
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultTimeout
	}
	if cfg.MaxRequestBytes <= 0 {
		cfg.MaxRequestBytes = DefaultMaxRequestBytes
	}
	if cfg.MaxResponseBytes <= 0 {
		cfg.MaxResponseBytes = DefaultMaxResponseBytes
	}
	httpClient := http.Client{}
	if cfg.Client != nil {
		httpClient = *cfg.Client
	}
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	streamClient := httpClient
	// Streaming lifetime is controlled by reqCtx (StreamTimeout), not Client.Timeout.
	streamClient.Timeout = 0
	return &Provider{cfg: cfg, http: &httpClient, streamHTTP: &streamClient}
}

// Name возвращает идентификатор провайдера (совпадает со значением
// voice.asr_provider в конфигурации).
func (p *Provider) Name() string { return "openquasar-server" }

func (p *Provider) validateRequestConfig(rawURL string) error {
	if rawURL == "" {
		return errors.New("asr: server URL is not configured")
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "https" && !(u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback())) {
		return errors.New("asr: HTTPS or a loopback IP is required")
	}
	if p.cfg.DeviceID == "" || p.cfg.Token == "" {
		return errors.New("asr: device credentials are not configured")
	}
	return nil
}

func (p *Provider) applyASRHeaders(req *http.Request) {
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-ASR-Format", FormatPCM16kMono)
	if p.cfg.Profile != "" {
		req.Header.Set("X-ASR-Profile", p.cfg.Profile)
	}
	req.Header.Set("X-Device-ID", p.cfg.DeviceID)
	req.Header.Set("Authorization", "Bearer "+p.cfg.Token)
}

func (p *Provider) streamEndpointURL() (string, error) {
	if p.cfg.StreamURL != "" {
		return p.cfg.StreamURL, nil
	}
	if p.cfg.URL == "" {
		return "", errors.New("asr: server URL is not configured")
	}
	u, err := url.Parse(p.cfg.URL)
	if err != nil {
		return "", errors.New("asr: HTTPS or a loopback IP is required")
	}
	clean := strings.TrimRight(u.Path, "/")
	if strings.HasSuffix(clean, "/stream") {
		return p.cfg.URL, nil
	}
	u.Path = clean + "/stream"
	return u.String(), nil
}

// Recognize отправляет PCM на сервер и возвращает распознанный текст.
// Ровно один HTTP-запрос, никаких повторов; ошибки диагностируемы; токены и
// аудио в сообщения ошибок и логи не попадают.
func (p *Provider) Recognize(ctx context.Context, pcmData []byte) (string, error) {
	if len(pcmData) == 0 {
		return "", errors.New("asr: no audio captured")
	}
	if len(pcmData) > p.cfg.MaxRequestBytes {
		return "", fmt.Errorf("asr: audio (%d bytes) exceeds the %d byte limit",
			len(pcmData), p.cfg.MaxRequestBytes)
	}
	if err := p.validateRequestConfig(p.cfg.URL); err != nil {
		return "", err
	}

	reqCtx, cancel := context.WithTimeout(ctx, p.cfg.Timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, p.cfg.URL, bytes.NewReader(pcmData))
	if err != nil {
		return "", fmt.Errorf("asr: build request: %w", err)
	}
	p.applyASRHeaders(req)

	resp, err := p.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			// Пользовательская отмена (сессия/приложение) главнее бюджета.
			return "", ctx.Err()
		}
		if reqCtx.Err() != nil {
			return "", fmt.Errorf("asr: request timed out after %v", p.cfg.Timeout)
		}
		return "", fmt.Errorf("asr: server unreachable: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", p.statusError(resp)
	}

	// Ответ ограничен лимитом; превышение — ошибка, а не тихая обрезка.
	limited := io.LimitReader(resp.Body, int64(p.cfg.MaxResponseBytes)+1)
	payload, err := io.ReadAll(limited)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("asr: read response: %w", err)
	}
	if len(payload) > p.cfg.MaxResponseBytes {
		return "", fmt.Errorf("asr: response exceeds the %d byte limit", p.cfg.MaxResponseBytes)
	}

	var out struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(payload, &out); err != nil {
		return "", fmt.Errorf("asr: malformed response: %w", err)
	}
	return strings.TrimSpace(out.Text), nil
}

type limitedPCMStreamReader struct {
	r        io.Reader
	maxBytes int
	mu       sync.Mutex
	total    int
	err      error
}

func (l *limitedPCMStreamReader) Read(p []byte) (int, error) {
	n, err := l.r.Read(p)
	if n > 0 {
		l.mu.Lock()
		l.total += n
		if l.total > l.maxBytes && l.err == nil {
			l.err = fmt.Errorf("asr: audio (%d bytes) exceeds the %d byte limit", l.total, l.maxBytes)
		}
		over := l.err != nil
		l.mu.Unlock()
		if over {
			return 0, l.streamErr()
		}
	}
	if errors.Is(err, io.EOF) {
		l.mu.Lock()
		if l.total == 0 && l.err == nil {
			l.err = errors.New("asr: no audio captured")
		} else if l.total%2 != 0 && l.err == nil {
			l.err = errors.New("asr: audio stream has odd byte length")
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

func (l *limitedPCMStreamReader) streamErr() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.err
}

// RecognizeStream отправляет поток сырого PCM16LE на серверный /recognize/stream,
// транслируя промежуточные гипотезы (если сервер их отдаёт) и возвращая итог.
// Ровно один HTTP-запрос, никаких повторов; при отмене контекста немедленно прерывается.
func (p *Provider) RecognizeStream(ctx context.Context, pcm io.Reader, onPartial func(string)) (string, error) {
	if pcm == nil {
		return "", errors.New("asr: no audio captured")
	}
	targetURL, err := p.streamEndpointURL()
	if err != nil {
		return "", err
	}
	if err := p.validateRequestConfig(targetURL); err != nil {
		return "", err
	}

	reqCtx, cancel := context.WithTimeout(ctx, p.cfg.StreamTimeout)
	defer cancel()

	body := &limitedPCMStreamReader{r: pcm, maxBytes: p.cfg.MaxRequestBytes}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, targetURL, body)
	if err != nil {
		return "", fmt.Errorf("asr: build request: %w", err)
	}
	p.applyASRHeaders(req)
	req.Header.Set("Accept", "application/x-ndjson")
	req.ContentLength = -1

	resp, err := p.streamHTTP.Do(req)
	if bErr := body.streamErr(); bErr != nil && !errors.Is(bErr, io.EOF) {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", bErr
	}
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if reqCtx.Err() != nil {
			return "", fmt.Errorf("asr: request timed out after %v", p.cfg.StreamTimeout)
		}
		return "", fmt.Errorf("asr: server unreachable: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", p.statusError(resp)
	}

	scanner := bufio.NewScanner(io.LimitReader(resp.Body, int64(p.cfg.MaxResponseBytes)+1))
	bufCap := min(p.cfg.MaxResponseBytes, 64*1024)
	if bufCap < 4096 {
		bufCap = 4096
	}
	scanner.Buffer(make([]byte, min(4096, bufCap)), bufCap+1)

	var totalRead int
	var lastPartial, finalText string
	var gotFinal bool
	for scanner.Scan() {
		lineBytes := scanner.Bytes()
		totalRead += len(lineBytes) + 1
		if totalRead > p.cfg.MaxResponseBytes {
			return "", fmt.Errorf("asr: response exceeds the %d byte limit", p.cfg.MaxResponseBytes)
		}
		line := strings.TrimSpace(string(lineBytes))
		if line == "" {
			continue
		}
		var ev struct {
			Type  string `json:"type"`
			Text  string `json:"text"`
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			return "", fmt.Errorf("asr: malformed response: %w", err)
		}
		switch ev.Type {
		case "partial":
			txt := strings.TrimSpace(ev.Text)
			if txt != "" && txt != lastPartial && ctx.Err() == nil {
				lastPartial = txt
				if onPartial != nil {
					onPartial(txt)
				}
			}
		case "final":
			finalText = strings.TrimSpace(ev.Text)
			gotFinal = true
		case "error":
			if ev.Code != "" {
				return "", fmt.Errorf("asr: server stream failed (%s)", ev.Code)
			}
			return "", errors.New("asr: server stream failed")
		default:
			return "", errors.New("asr: malformed stream event")
		}
	}
	if bErr := body.streamErr(); bErr != nil && !errors.Is(bErr, io.EOF) {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", bErr
	}
	if err := scanner.Err(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if reqCtx.Err() != nil {
			return "", fmt.Errorf("asr: request timed out after %v", p.cfg.StreamTimeout)
		}
		return "", fmt.Errorf("asr: read response: %w", err)
	}
	if totalRead > p.cfg.MaxResponseBytes {
		return "", fmt.Errorf("asr: response exceeds the %d byte limit", p.cfg.MaxResponseBytes)
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if !gotFinal {
		return "", errors.New("asr: incomplete recognition stream")
	}
	return finalText, nil
}

// statusError превращает не-200 ответы в диагностируемые ошибки. Тело
// читается ограниченно и никогда не содержит секретов (сервер возвращает
// только коды и сообщения без токенов и аудио).
func (p *Provider) statusError(resp *http.Response) error {
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("asr: server rejected device credentials (status %d)", resp.StatusCode)
	case http.StatusRequestEntityTooLarge:
		return fmt.Errorf("asr: audio exceeds the server-side size limit (status %d)", resp.StatusCode)
	case http.StatusUnsupportedMediaType:
		return fmt.Errorf("asr: server rejected the audio format (status %d)", resp.StatusCode)
	case http.StatusNotImplemented:
		return fmt.Errorf("asr: server has no speech recognition backend configured (status %d)", resp.StatusCode)
	case http.StatusTooManyRequests:
		return fmt.Errorf("asr: server rate limited the request (status %d)", resp.StatusCode)
	}
	return fmt.Errorf("asr: server error (status %d)", resp.StatusCode)
}
