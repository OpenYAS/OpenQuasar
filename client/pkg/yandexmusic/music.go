// Package yandexmusic реализует чистовой клиент Яндекс Музыки:
// получение метаданных, сессий («Моя волна», персональное радио),
// разрешение прямых MP3-потоков через MDS Storage и потоковое воспроизведение.
package yandexmusic

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hajimehoshi/go-mp3"

	"openquasar/pkg/audiowav"
	"openquasar/pkg/rootca"
)

var (
	transportMu  sync.Mutex
	transportGen uint64
	sharedTr     *http.Transport
)

func sharedTransport() *http.Transport {
	transportMu.Lock()
	pool, gen := rootca.DefaultCache.PoolIfChanged(transportGen)
	if sharedTr != nil && gen == transportGen && pool == nil {
		tr := sharedTr
		transportMu.Unlock()
		return tr
	}
	if pool == nil {
		pool = rootca.DefaultCache.Pool()
	}
	tr := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
		TLSClientConfig: &tls.Config{
			RootCAs:    pool,
			MinVersion: tls.VersionTLS12,
		},
	}
	oldTr := sharedTr
	sharedTr = tr
	transportGen = gen
	transportMu.Unlock()
	if oldTr != nil {
		oldTr.CloseIdleConnections()
	}
	return tr
}

// NewHTTPClient создает http.Client с общим пулом keep-alive соединений и
// доверенными корневыми сертификатами Яндекса (автоматически пересоздается при смене RootCA).
func NewHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: sharedTransport(),
	}
}

const (
	APIBaseURL = "https://api.music.yandex.net"
	MdsSecret  = "XGRprocessbm" // Публично известный ключ подписи Yandex MDS Storage
)

type DownloadInfoResp struct {
	Result []struct {
		Codec           string `json:"codec"`
		DownloadInfoUrl string `json:"downloadInfoUrl"`
		BitrateInKbps   int    `json:"bitrateInKbps"`
	} `json:"result"`
}

type XMLDownloadInfo struct {
	XMLName xml.Name `xml:"download-info"`
	Host    string   `xml:"host"`
	Path    string   `xml:"path"`
	Ts      string   `xml:"ts"`
	S       string   `xml:"s"`
}

type RotorSessionResp struct {
	Result struct {
		Sequence []struct {
			Track struct {
				ID      any    `json:"id"`
				Title   string `json:"title"`
				Artists []struct {
					Name string `json:"name"`
				} `json:"artists"`
				Albums []struct {
					Title string `json:"title"`
				} `json:"albums"`
			} `json:"track"`
		} `json:"sequence"`
	} `json:"result"`
}

// SessionTrackInfo описывает трек из ротор-сессии («Моя волна», радио, плейлист).
type SessionTrackInfo struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Artist string `json:"artist,omitempty"`
	Album  string `json:"album,omitempty"`
}

// Client выполняет запросы к Yandex Music API с OAuth токеном пользователя.
type Client struct {
	token      string
	httpClient *http.Client
}

func NewClient(token string) *Client {
	tok := strings.TrimSpace(token)
	tok = strings.TrimPrefix(tok, ">")
	tok = strings.TrimPrefix(tok, "=")
	return &Client{
		token:      tok,
		httpClient: NewHTTPClient(10 * time.Second),
	}
}

// ResolveTrackURL получает прямую ссылку на MP3 поток для трека trackID.
func (c *Client) ResolveTrackURL(ctx context.Context, trackID string) (string, error) {
	if trackID == "" {
		return "", errors.New("empty track id")
	}

	// 1. Получаем downloadInfoUrl
	u := fmt.Sprintf("%s/tracks/%s/download-info", APIBaseURL, trackID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "OAuth "+c.token)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("download-info: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download-info status %d", resp.StatusCode)
	}

	var dResp DownloadInfoResp
	if err := json.NewDecoder(resp.Body).Decode(&dResp); err != nil {
		return "", fmt.Errorf("decode download-info: %w", err)
	}
	if len(dResp.Result) == 0 || dResp.Result[0].DownloadInfoUrl == "" {
		return "", errors.New("no download info url in response")
	}

	downloadInfoURL := dResp.Result[0].DownloadInfoUrl

	// 2. Запрашиваем XML метаданные хранилища
	reqXML, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadInfoURL, nil)
	if err != nil {
		return "", err
	}
	respXML, err := c.httpClient.Do(reqXML)
	if err != nil {
		return "", fmt.Errorf("fetch storage xml: %w", err)
	}
	defer respXML.Body.Close()

	if respXML.StatusCode != http.StatusOK {
		return "", fmt.Errorf("storage xml HTTP status %d", respXML.StatusCode)
	}

	var xmlData XMLDownloadInfo
	if err := xml.NewDecoder(respXML.Body).Decode(&xmlData); err != nil {
		return "", fmt.Errorf("decode storage xml: %w", err)
	}
	if xmlData.Host == "" || xmlData.Path == "" || xmlData.Ts == "" || xmlData.S == "" {
		return "", errors.New("incomplete storage xml: missing required fields")
	}

	// 3. Вычисляем подпись MD5(MdsSecret + path.substr(1) + s)
	cleanPath := strings.TrimPrefix(xmlData.Path, "/")
	signRaw := MdsSecret + cleanPath + xmlData.S
	h := md5.Sum([]byte(signRaw))
	sign := hex.EncodeToString(h[:])

	// 4. Формируем прямой URL
	directURL := fmt.Sprintf("https://%s/get-mp3/%s/%s/%s", strings.TrimRight(xmlData.Host, "/"), sign, xmlData.Ts, cleanPath)
	if _, err := url.Parse(directURL); err != nil {
		return "", fmt.Errorf("invalid track URL: %w", err)
	}
	return directURL, nil
}

func (c *Client) postRotorSession(ctx context.Context, sessionID string, body []byte) (*RotorSessionResp, error) {
	if sessionID == "" {
		return nil, errors.New("empty session id")
	}
	u := fmt.Sprintf("%s/rotor/session/%s/tracks", APIBaseURL, sessionID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "OAuth "+c.token)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("rotor session tracks: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("rotor session status %d", resp.StatusCode)
	}
	var rResp RotorSessionResp
	if err := json.NewDecoder(resp.Body).Decode(&rResp); err != nil {
		return nil, fmt.Errorf("decode rotor session: %w", err)
	}
	return &rResp, nil
}

func parseTrackID(raw any) string {
	if raw == nil {
		return ""
	}
	switch v := raw.(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatInt(int64(v), 10)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	default:
		s := strings.TrimSpace(fmt.Sprintf("%v", v))
		if s == "<nil>" {
			return ""
		}
		return s
	}
}

func collectRotorTracks(rResp *RotorSessionResp, skip map[string]bool) []SessionTrackInfo {
	list := make([]SessionTrackInfo, 0, len(rResp.Result.Sequence))
	for _, item := range rResp.Result.Sequence {
		track := item.Track
		trackID := parseTrackID(track.ID)
		if trackID == "" || skip[trackID] {
			continue
		}
		artist := ""
		if len(track.Artists) > 0 {
			artist = track.Artists[0].Name
		}
		album := ""
		if len(track.Albums) > 0 {
			album = track.Albums[0].Title
		}
		list = append(list, SessionTrackInfo{
			ID:     trackID,
			Title:  track.Title,
			Artist: artist,
			Album:  album,
		})
	}
	return list
}

// ResolveSessionTrackList получает весь список треков радио-сессии (session_id).
func (c *Client) ResolveSessionTrackList(ctx context.Context, sessionID string) ([]SessionTrackInfo, error) {
	rResp, err := c.postRotorSession(ctx, sessionID, []byte("{}"))
	if err != nil {
		return nil, err
	}
	if len(rResp.Result.Sequence) == 0 {
		return nil, errors.New("empty sequence in rotor session")
	}
	return collectRotorTracks(rResp, nil), nil
}

// FetchNextRotorBatch запрашивает следующую пачку треков ротор-сессии с учетом истории и дедупликации (OQ-A35).
func (c *Client) FetchNextRotorBatch(ctx context.Context, sessionID string, playedTrackIDs []string) ([]SessionTrackInfo, error) {
	payload := map[string]any{}
	if len(playedTrackIDs) > 0 {
		payload["history"] = playedTrackIDs
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		bodyBytes = []byte("{}")
	}
	rResp, err := c.postRotorSession(ctx, sessionID, bodyBytes)
	if err != nil {
		return nil, err
	}
	playedMap := make(map[string]bool, len(playedTrackIDs))
	for _, id := range playedTrackIDs {
		playedMap[id] = true
	}
	return collectRotorTracks(rResp, playedMap), nil
}

// GetTrackInfo запрашивает метаданные одиночного трека (название, артист, альбом) по trackID.
func (c *Client) GetTrackInfo(ctx context.Context, trackID string) (*SessionTrackInfo, error) {
	if trackID == "" {
		return nil, errors.New("empty track id")
	}

	u := fmt.Sprintf("%s/tracks/%s", APIBaseURL, trackID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "OAuth "+c.token)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("track info: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("track info status %d", resp.StatusCode)
	}

	var trackResp struct {
		Result []struct {
			ID      any    `json:"id"`
			Title   string `json:"title"`
			Artists []struct {
				Name string `json:"name"`
			} `json:"artists"`
			Albums []struct {
				Title string `json:"title"`
			} `json:"albums"`
		} `json:"result"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&trackResp); err != nil {
		return nil, fmt.Errorf("decode track info: %w", err)
	}

	if len(trackResp.Result) == 0 {
		return nil, errors.New("empty track info result")
	}

	t := trackResp.Result[0]
	artist := ""
	if len(t.Artists) > 0 {
		artist = t.Artists[0].Name
	}
	album := ""
	if len(t.Albums) > 0 {
		album = t.Albums[0].Title
	}

	return &SessionTrackInfo{
		ID:     trackID,
		Title:  t.Title,
		Artist: artist,
		Album:  album,
	}, nil
}

// StreamPlayer воспроизводит декодированный поток PCM с заданной частотой дискретизации.
type StreamPlayer func(ctx context.Context, r io.Reader, rate int) error

// PlayMP3StreamWithPlayer скачивает MP3 по directURL, декодирует чистым Go-декодером в 16-бит стерео PCM
// и передает в player. Если player равен nil, используется fallback через aplay.
// OQ-A14: управляемый контекст, таймауты и отмена HTTP-запроса при остановке
func PlayMP3StreamWithPlayer(ctx context.Context, directURL string, player StreamPlayer) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, directURL, nil)
	if err != nil {
		return err
	}

	client := NewHTTPClient(15 * time.Second)
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("http get mp3: %w", err)
	}
	defer resp.Body.Close()

	// Асинхронное закрытие тела при отмене контекста для немедленного выхода из блокирующего чтения mp3-декодера
	closeDone := make(chan struct{})
	defer close(closeDone)
	go func() {
		select {
		case <-ctx.Done():
			_ = resp.Body.Close()
		case <-closeDone:
		}
	}()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("http mp3 status %d", resp.StatusCode)
	}

	// Декодер go-mp3 преобразует сжатый поток в S16_LE стерео PCM
	dec, err := mp3.NewDecoder(resp.Body)
	if err != nil {
		return fmt.Errorf("mp3.NewDecoder: %w", err)
	}

	sampleRate := dec.SampleRate()
	var pcmReader io.Reader = dec

	// Аппаратный усилитель NTP8910A на Amlogic AXG строго требует 48000 Гц!
	if sampleRate == 44100 {
		pcmReader = audiowav.NewResampler(dec, 44100, 48000)
		sampleRate = 48000
	}
	if sampleRate <= 0 {
		sampleRate = 48000
	}

	if player != nil {
		return player(ctx, pcmReader, sampleRate)
	}

	// Запасной запуск aplay для CLI-диагностики без внешнего аудиоконтроллера
	cmd := exec.CommandContext(ctx, "aplay",
		"-D", "default",
		"-t", "raw",
		"-f", "S16_LE",
		"-r", fmt.Sprintf("%d", sampleRate),
		"-c", "2",
		"-q",
	)
	cmd.Stdin = pcmReader
	return cmd.Run()
}

// PlayMP3Stream скачивает MP3 по directURL и воспроизводит его.
func PlayMP3Stream(ctx context.Context, directURL string) error {
	return PlayMP3StreamWithPlayer(ctx, directURL, nil)
}
