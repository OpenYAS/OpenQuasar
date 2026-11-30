// Package speechkit implements the official Yandex Cloud SpeechKit HTTP REST API
// for text-to-speech (TTS) synthesis.
// Documentation: https://cloud.yandex.ru/docs/speechkit/tts/request
package speechkit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultEndpoint is the official public Yandex Cloud SpeechKit v1 TTS endpoint.
	DefaultEndpoint = "https://tts.api.cloud.yandex.net/speech/v1/tts:synthesize"

	// DefaultVoice is the primary Yandex assistant voice (Shitova / Alice).
	DefaultVoice = "shitova"

	// DefaultLang is Russian.
	DefaultLang = "ru-RU"

	// DefaultSampleRate is 48000 Hz S16_LE PCM, matching the hardware amplifier standard.
	DefaultSampleRate = 48000

	// MaxResponseBytes bounds the maximum accepted audio response to 10 MB to prevent OOM.
	// A 1-minute phrase at 48kHz S16_LE mono is ~5.76 MB.
	MaxResponseBytes = 10 * 1024 * 1024
)

// Config carries credentials and synthesis parameters for Yandex Cloud SpeechKit.
type Config struct {
	APIKey   string
	IAMToken string
	FolderID string
	Voice    string
	Speed    float64
	Endpoint string
	Client   *http.Client
}

// Client is a clean-room HTTP client for official Yandex Cloud SpeechKit TTS.
type Client struct {
	cfg  Config
	http *http.Client
}

// NewClient creates a new SpeechKit TTS client.
func NewClient(cfg Config) *Client {
	if cfg.Endpoint == "" {
		cfg.Endpoint = DefaultEndpoint
	}
	if cfg.Voice == "" {
		cfg.Voice = DefaultVoice
	}
	if cfg.Speed <= 0 {
		cfg.Speed = 1.0
	}
	httpClient := cfg.Client
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	return &Client{
		cfg:  cfg,
		http: httpClient,
	}
}

// SynthesizeRequest carries synthesis parameters for a single phrase.
type SynthesizeRequest struct {
	Text            string
	Voice           string
	Speed           float64
	SampleRateHertz int
	Emotion         string
}

// Synthesize sends an official Yandex Cloud SpeechKit HTTP POST request
// and returns raw linear S16_LE PCM audio (default: 48kHz mono).
// Synthesize — буферизованный вариант: возвращает весь ответ ([]byte).
// Ответ больше MaxResponseBytes → ошибка превышения. Для потокового
// воспроизведения без буферизации используйте SynthesizeReader.
func (c *Client) Synthesize(ctx context.Context, req SynthesizeRequest) ([]byte, error) {
	if strings.TrimSpace(req.Text) == "" {
		return nil, fmt.Errorf("speechkit: text is empty")
	}

	form := c.synthesizeForm(req)

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.Endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("speechkit request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	c.setAuth(httpReq)

	resp, err := c.http.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("speechkit call: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("speechkit error (status %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	limitedReader := io.LimitReader(resp.Body, int64(MaxResponseBytes)+1)
	pcm, err := io.ReadAll(limitedReader)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("speechkit read body: %w", err)
	}
	if len(pcm) > MaxResponseBytes {
		return nil, fmt.Errorf("speechkit: response body exceeded maximum limit of %d bytes", MaxResponseBytes)
	}
	return pcm, nil
}

// SynthesizeReader — потоковый вариант синтеза: возвращает непрерывный
// LPCM-поток без буферизации всего ответа в памяти (лимит MaxResponseBytes —
// тихая остановка потока на EOF). Читающий обязан закрыть ReadCloser.
func (c *Client) SynthesizeReader(ctx context.Context, req SynthesizeRequest) (io.ReadCloser, error) {
	if strings.TrimSpace(req.Text) == "" {
		return nil, fmt.Errorf("speechkit: text is empty")
	}

	form := c.synthesizeForm(req)

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.Endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("speechkit request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	c.setAuth(httpReq)

	resp, err := c.http.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("speechkit call: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		resp.Body.Close()
		return nil, fmt.Errorf("speechkit error (status %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	// Стриминговый лимит: ограниченный reader с ЯВНОЙ диагностикой
	// превышения (не тихая обрезка — обрезанный LPCM является повреждённым).
	// MaxResponseBytes чётный, граница выровнена по 16-битным сэмплам.
	return newLimitedReadCloser(resp.Body, MaxResponseBytes), nil
}

// limitedReadCloser — ограниченный поток с явной диагностикой превышения:
//   - пока remaining > 0, Read отдаёт данные из источника (не более remaining);
//   - когда лимит исчерпан, следующий Read «заглядывает» на один байт:
//     EOF → ответ ровно лимита (легитимен, io.EOF);
//     данные → ошибка превышения, источник закрывается
//     (повреждённый обрезанный LPCM не отдаётся читателю).
//   - сетевые ошибки чтения пробрасываются как есть (не превращаются в EOF).
type limitedReadCloser struct {
	rc        io.ReadCloser
	remaining int64
	limit     int64
	closed    bool
}

func newLimitedReadCloser(rc io.ReadCloser, limit int64) *limitedReadCloser {
	return &limitedReadCloser{rc: rc, remaining: limit, limit: limit}
}

func (l *limitedReadCloser) Read(p []byte) (int, error) {
	if l.closed {
		return 0, errors.New("speechkit: reader is closed")
	}
	if l.remaining <= 0 {
		// Лимит исчерпан: отличаем «ответ ровно лимита» (EOF) от превышения.
		probe := make([]byte, 1)
		n, err := l.rc.Read(probe)
		if n > 0 {
			_ = l.rc.Close()
			return 0, fmt.Errorf("speechkit: response exceeded MaxResponseBytes (%d)", l.limit)
		}
		if errors.Is(err, io.EOF) {
			_ = l.rc.Close()
			return 0, io.EOF
		}
		if err != nil {
			l.rc.Close()
			return 0, err // сетевая ошибка пробрасывается, не маскируется
		}
		return 0, io.ErrNoProgress
	}
	// Не отдаём больше, чем осталось, — превышение не уходит читателю.
	if int64(len(p)) > l.remaining {
		p = p[:l.remaining]
	}
	n, err := l.rc.Read(p)
	l.remaining -= int64(n)
	if err != nil && !errors.Is(err, io.EOF) {
		l.rc.Close()
		return n, err
	}
	if errors.Is(err, io.EOF) {
		l.rc.Close()
	}
	return n, err
}

func (l *limitedReadCloser) Close() error {
	l.closed = true
	return l.rc.Close()
}

var _ io.ReadCloser = (*limitedReadCloser)(nil)

// synthesizeForm собирает тело POST-запроса SpeechKit (общее для обоих
// вариантов синтеза).
func (c *Client) synthesizeForm(req SynthesizeRequest) url.Values {
	voice := req.Voice
	if voice == "" {
		voice = c.cfg.Voice
	}
	speed := req.Speed
	if speed <= 0 {
		speed = c.cfg.Speed
	}
	sampleRate := req.SampleRateHertz
	if sampleRate <= 0 {
		sampleRate = DefaultSampleRate
	}

	form := url.Values{}
	form.Set("text", req.Text)
	form.Set("lang", DefaultLang)
	form.Set("voice", voice)
	form.Set("speed", strconv.FormatFloat(speed, 'f', 2, 64))
	form.Set("format", "lpcm")
	form.Set("sampleRateHertz", strconv.Itoa(sampleRate))
	if req.Emotion != "" {
		form.Set("emotion", req.Emotion)
	}
	if c.cfg.FolderID != "" {
		form.Set("folderId", c.cfg.FolderID)
	}
	return form
}

// setAuth проставляет официальный заголовок авторизации Yandex Cloud.
func (c *Client) setAuth(r *http.Request) {
	if c.cfg.APIKey != "" {
		r.Header.Set("Authorization", "Api-Key "+c.cfg.APIKey)
	} else if c.cfg.IAMToken != "" {
		r.Header.Set("Authorization", "Bearer "+c.cfg.IAMToken)
	}
}
