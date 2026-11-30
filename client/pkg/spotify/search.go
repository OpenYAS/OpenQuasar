package spotify

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// SearchResolver выполняет поиск треков, альбомов и исполнителей через официальный Spotify Web API.
type SearchResolver struct {
	clientID        string
	clientSecret    string
	proxyHost       string // необязательный SNI-прокси для гео-блокировок (TCP-маршрутизация, TLS завершается на Spotify)
	userRefreshTok  string // refresh-токен пользователя (личная медиатека: любимые треки)
	httpClient      *http.Client
	tlsClients      map[string]*http.Client // SNI-клиенты по Spotify-хосту (создаются лениво)
	mu              sync.Mutex
	accessToken     string
	tokenExpiry     time.Time
	userAccessToken string
	userTokenExpiry time.Time
}

// Известные эндпоинты Spotify Web API (SNI для TLS через прокси).
const (
	spotifyAccountsHost = "accounts.spotify.com"
	spotifyAPIHost      = "api.spotify.com"
)

// NewSearchResolver создает экземпляр поискового резолвера Spotify.
// proxyHost — необязательный адрес SNI-прокси (напр. "5.175.161.40") для
// регионов, где api.spotify.com возвращает 403 «unavailable in this country».
// Прокси перенаправляет TCP по SNI: TLS-сессия устанавливается напрямую со
// Spotify, секреты через прокси не проходят в открытом виде.
func NewSearchResolver(clientID, clientSecret, proxyHost string) *SearchResolver {
	base := &http.Client{
		Timeout: 8 * time.Second,
	}
	r := &SearchResolver{
		clientID:     clientID,
		clientSecret: clientSecret,
		proxyHost:    proxyHost,
		httpClient:   base,
	}
	return r
}

// SetUserRefreshToken задает refresh-токен пользователя (однократный OAuth-логин
// через `openquasar-client spotify-login`). Нужен только для личной медиатеки.
func (r *SearchResolver) SetUserRefreshToken(tok string) {
	r.mu.Lock()
	r.userRefreshTok = strings.TrimSpace(tok)
	r.mu.Unlock()
}

// HasUserToken возвращает true, если задан refresh-токен пользователя.
func (r *SearchResolver) HasUserToken() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.userRefreshTok != ""
}

// getUserAccessToken обновляет пользовательский access-токен по refresh-токену.
func (r *SearchResolver) getUserAccessToken(ctx context.Context) (string, error) {
	r.mu.Lock()
	if r.userAccessToken != "" && time.Now().Before(r.userTokenExpiry) {
		tok := r.userAccessToken
		r.mu.Unlock()
		return tok, nil
	}
	refresh := r.userRefreshTok
	r.mu.Unlock()

	if refresh == "" {
		return "", errors.New("spotify: user refresh token is not configured (run `openquasar-client spotify-login` on a PC)")
	}

	data := url.Values{}
	data.Set("grant_type", "refresh_token")
	data.Set("refresh_token", refresh)

	tokenURL := r.proxyURL("https://"+spotifyAccountsHost+"/api/token", spotifyAccountsHost)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(data.Encode()))
	if err != nil {
		return "", err
	}
	req.Host = spotifyAccountsHost
	auth := base64.StdEncoding.EncodeToString([]byte(r.clientID + ":" + r.clientSecret))
	req.Header.Set("Authorization", "Basic "+auth)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := r.clientForHost(spotifyAccountsHost).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("spotify user token status %d", resp.StatusCode)
	}

	var tokResp struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tokResp); err != nil {
		return "", err
	}

	r.mu.Lock()
	r.userAccessToken = tokResp.AccessToken
	r.userTokenExpiry = time.Now().Add(time.Duration(tokResp.ExpiresIn-60) * time.Second)
	r.mu.Unlock()
	return tokResp.AccessToken, nil
}

// LikedTrackURIs возвращает URI треков из «Любимых треков» пользователя
// (медиатека аккаунта; требует пользовательский refresh-токен).
func (r *SearchResolver) LikedTrackURIs(ctx context.Context, limit int) ([]string, error) {
	if !r.HasUserToken() {
		return nil, errors.New("spotify: user refresh token is not configured (run `openquasar-client spotify-login` on a PC)")
	}
	if limit <= 0 || limit > 50 {
		limit = 50
	}

	token, err := r.getUserAccessToken(ctx)
	if err != nil {
		return nil, err
	}

	apiURL := r.proxyURL(fmt.Sprintf("https://%s/v1/me/tracks?limit=%d", spotifyAPIHost, limit), spotifyAPIHost)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return nil, err
	}
	req.Host = spotifyAPIHost
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := r.clientForHost(spotifyAPIHost).Do(req)
	if err != nil {
		return nil, fmt.Errorf("spotify me/tracks request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("spotify me/tracks status %d", resp.StatusCode)
	}

	var likedResp struct {
		Items []struct {
			Track struct {
				URI      string `json:"uri"`
				Name     string `json:"name"`
				Explicit bool   `json:"explicit"`
			} `json:"track"`
		} `json:"items"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&likedResp); err != nil {
		return nil, fmt.Errorf("spotify me/tracks decode: %w", err)
	}

	var uris []string
	for _, it := range likedResp.Items {
		if it.Track.URI != "" {
			uris = append(uris, it.Track.URI)
		}
	}
	if len(uris) == 0 {
		return nil, errors.New("spotify: no liked tracks in your library")
	}
	return uris, nil
}

// clientForHost возвращает HTTP-клиент для запроса к данному Spotify-хосту.
// Без прокси — обычный клиент; с прокси — TLS к proxyHost с SNI реального
// хоста (клиенты кэшируются по хосту: TLS-сессии переиспользуются http.Client).
func (r *SearchResolver) clientForHost(host string) *http.Client {
	if r.proxyHost == "" {
		return r.httpClient
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.tlsClients[host]; ok {
		return c
	}

	client := &http.Client{
		Timeout: 8 * time.Second,
		Transport: &http.Transport{
			DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				// addr — SNI-прокси, SNI в ClientHello — реальный хост Spotify.
				// TLS завершается на Spotify: прокси видит только шифрованный поток.
				d := &net.Dialer{Timeout: 8 * time.Second}
				raw, err := d.DialContext(ctx, network, addr)
				if err != nil {
					return nil, err
				}
				conn := tls.Client(raw, &tls.Config{ServerName: host})
				if err := conn.HandshakeContext(ctx); err != nil {
					_ = raw.Close()
					return nil, err
				}
				return conn, nil
			},
		},
	}
	if r.tlsClients == nil {
		r.tlsClients = make(map[string]*http.Client)
	}
	r.tlsClients[host] = client
	return client
}

// proxyURL подменяет хост в URL на SNI-прокси, сохраняя реальный Host.
func (r *SearchResolver) proxyURL(rawURL, host string) string {
	if r.proxyHost == "" {
		return rawURL
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	u.Host = r.proxyHost
	return u.String()
}

// HasCredentials возвращает true, если заданы client_id и client_secret для поиска.
func (r *SearchResolver) HasCredentials() bool {
	return r.clientID != "" && r.clientSecret != ""
}

// ResolveURI преобразует текстовый запрос (напр. "Queen Bohemian Rhapsody") или ссылку в Spotify URI.
func (r *SearchResolver) ResolveURI(ctx context.Context, query string) (string, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return "", errors.New("spotify search: empty query")
	}

	// 1. Если запрос уже является Spotify URI (напр. spotify:track:...)
	if strings.HasPrefix(q, "spotify:") {
		return q, nil
	}

	// 2. Если запрос является URL вида https://open.spotify.com/track/XYZ...
	if strings.Contains(q, "open.spotify.com/") {
		uri, err := parseSpotifyURL(q)
		if err == nil {
			return uri, nil
		}
	}

	// 3. Выполняем поиск через Spotify Web API
	if !r.HasCredentials() {
		return "", errors.New("spotify search requires client_id and client_secret in config or env")
	}

	token, err := r.getAccessToken(ctx)
	if err != nil {
		return "", fmt.Errorf("spotify auth: %w", err)
	}

	// Жанровые/настроенческие запросы («рок», «музыка 80-х») ищем в плейлистах:
	// трековый поиск по таким словам дает случайные треки с тем же названием.
	searchType := "track,artist,album,playlist"
	if isGenreQuery(q) {
		searchType = "playlist"
	}

	searchURL := r.proxyURL(fmt.Sprintf(
		"https://%s/v1/search?q=%s&type=%s&limit=1", spotifyAPIHost,
		url.QueryEscape(q), searchType), spotifyAPIHost)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, searchURL, nil)
	if err != nil {
		return "", err
	}
	req.Host = spotifyAPIHost
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := r.clientForHost(spotifyAPIHost).Do(req)
	if err != nil {
		return "", fmt.Errorf("spotify search request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("spotify search status %d", resp.StatusCode)
	}

	var searchResp struct {
		Tracks struct {
			Items []struct {
				URI  string `json:"uri"`
				Name string `json:"name"`
			} `json:"items"`
		} `json:"tracks"`
		Artists struct {
			Items []struct {
				URI  string `json:"uri"`
				Name string `json:"name"`
			} `json:"items"`
		} `json:"artists"`
		Playlists struct {
			Items []struct {
				URI  string `json:"uri"`
				Name string `json:"name"`
			} `json:"items"`
		} `json:"playlists"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&searchResp); err != nil {
		return "", fmt.Errorf("spotify search decode: %w", err)
	}

	// Отдаем совпадение: для жанровых запросов — плейлисты, иначе треки → артисты → плейлисты
	if isGenreQuery(q) {
		if len(searchResp.Playlists.Items) > 0 && searchResp.Playlists.Items[0].URI != "" {
			return searchResp.Playlists.Items[0].URI, nil
		}
	}
	if len(searchResp.Tracks.Items) > 0 && searchResp.Tracks.Items[0].URI != "" {
		return searchResp.Tracks.Items[0].URI, nil
	}
	if len(searchResp.Artists.Items) > 0 && searchResp.Artists.Items[0].URI != "" {
		return searchResp.Artists.Items[0].URI, nil
	}
	if len(searchResp.Playlists.Items) > 0 && searchResp.Playlists.Items[0].URI != "" {
		return searchResp.Playlists.Items[0].URI, nil
	}

	return "", fmt.Errorf("no spotify match found for query %q", q)
}

// genreWords — жанры, настроения и эпохи на русском: такие запросы надо
// исполнять плейлистом, а не искать трек с тем же названием.
var genreWords = []string{
	"рок", "рэп", "реп", "хип-хоп", "хипхоп", "джаз", "блюз", "кантри",
	"классика", "классическую", "классической", "поп", "метал", "металл",
	"металлу", "панку", "панк", "инди", "электронную", "электроника",
	"техно", "хаус", "транс", "дабстеп", "драм-н-бейс", "драмнбейс",
	"фанк", "соул", "регги", "шансон", "эстраду", "народную", "фолк",
	"музыку", "музыка", "что-нибудь", "чтонибудь", "радио",
	"70-х", "80-х", "90-х", "2000-х", "2010-х", "00-х", "90ые", "80ые",
}

// isGenreQuery определяет, что запрос — жанр/настроение/эпоху, а не конкретный трек.
func isGenreQuery(q string) bool {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return false
	}
	for _, w := range genreWords {
		if q == w || strings.HasPrefix(q, w+" ") || strings.HasSuffix(q, " "+w) || strings.Contains(q, " "+w+" ") {
			return true
		}
	}
	// Десятилетия вида "80-х", "музыка 2000-х" и т.п.
	if strings.Contains(q, "0-х") || strings.Contains(q, "0ых") {
		return true
	}
	return false
}

// getAccessToken получает или обновляет OAuth токен через Client Credentials Flow.
func (r *SearchResolver) getAccessToken(ctx context.Context) (string, error) {
	r.mu.Lock()
	if r.accessToken != "" && time.Now().Before(r.tokenExpiry) {
		tok := r.accessToken
		r.mu.Unlock()
		return tok, nil
	}
	r.mu.Unlock()

	data := url.Values{}
	data.Set("grant_type", "client_credentials")

	tokenURL := r.proxyURL("https://"+spotifyAccountsHost+"/api/token", spotifyAccountsHost)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL,
		strings.NewReader(data.Encode()))
	if err != nil {
		return "", err
	}
	req.Host = spotifyAccountsHost

	auth := base64.StdEncoding.EncodeToString([]byte(r.clientID + ":" + r.clientSecret))
	req.Header.Set("Authorization", "Basic "+auth)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := r.clientForHost(spotifyAccountsHost).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("spotify token error: status %d", resp.StatusCode)
	}

	var tokResp struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tokResp); err != nil {
		return "", err
	}

	r.mu.Lock()
	r.accessToken = tokResp.AccessToken
	// Резервируем запас в 60 секунд до истечения токена
	r.tokenExpiry = time.Now().Add(time.Duration(tokResp.ExpiresIn-60) * time.Second)
	r.mu.Unlock()

	return tokResp.AccessToken, nil
}

// parseSpotifyURL извлекает URI из веб-ссылки open.spotify.com/track/XYZ...
func parseSpotifyURL(rawURL string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", err
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) >= 2 {
		entityType := parts[0] // track, album, artist, playlist
		id := parts[1]
		return fmt.Sprintf("spotify:%s:%s", entityType, id), nil
	}
	return "", errors.New("invalid spotify url format")
}
