// Package quasarcfg реализует парсинг и проверку оригинальной конфигурации
// Yandex Quasar (quasar.cfg), включая UniProxy, backendUrl, arpc, authd и glagold.
package quasarcfg

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"openquasar/pkg/rootca"
)

// FallbackFirmwareVersion — версия прошивки, используемая как запасная
// идентификация устройства, когда версия из quasar.cfg/identity недоступна.
// Единая точка правды: glagol (server/mDNS), cloud, cloudsync, identity, CLI.
const FallbackFirmwareVersion = "0.369.1.24.4711827654.20260928.297"

// QuasarConfig — структура оригинального файла /system/vendor/quasar/quasar.cfg.
type QuasarConfig struct {
	Aliced     AlicedConfig     `json:"aliced"`
	Authd      AuthdConfig      `json:"authd"`
	Common     CommonConfig     `json:"common"`
	ArpcClient ArpcClientConfig `json:"arpc_client"`
	Glagold    GlagoldConfig    `json:"glagold"`
}

type AlicedConfig struct {
	UniProxyUrl     string   `json:"uniProxyUrl"`
	UniProxyQuicUrl string   `json:"uniProxyQuicUrl"`
	ApiKey          string   `json:"apiKey"`
	Port            int      `json:"port"`
	Experiments     []string `json:"experiments"`
}

type AuthdConfig struct {
	AccountStorageFile    string `json:"accountStorageFile"`
	AuthTokenClientId     string `json:"authTokenClientId"`
	AuthTokenClientSecret string `json:"authTokenClientSecret"`
	CodeUrl               string `json:"codeUrl"`
	DeviceName            string `json:"deviceName"`
	LoginUrl              string `json:"loginUrl"`
	PassportUrl           string `json:"passportUrl"`
	Port                  int    `json:"port"`
	XTokenClientId        string `json:"xTokenClientId"`
	XTokenClientSecret    string `json:"xTokenClientSecret"`
}

type CommonConfig struct {
	BackendUrl          string    `json:"backendUrl"`
	AccessPointName     string    `json:"accessPointName"`
	BluetoothNamePrefix string    `json:"bluetoothNamePrefix"`
	CaCertsFile         string    `json:"caCertsFile"`
	SoftwareVersion     string    `json:"softwareVersion"`
	RobotBackendHost    string    `json:"robotBackendHost"`
	Os                  string    `json:"os"`
	OsVersion           string    `json:"os_version"`
	Ipc                 IpcConfig `json:"ipc"`
}

type IpcConfig struct {
	NetImpl string   `json:"netImpl"`
	Net     []string `json:"net"`
}

type ArpcClientConfig struct {
	ServerUrl string `json:"server_url"`
}

type GlagoldConfig struct {
	ExternalPort    int    `json:"externalPort"`
	Port            int    `json:"port"`
	HostnamePrefix  string `json:"hostnamePrefix"`
	ServicePrefix   string `json:"servicePrefix"`
	ServiceType     string `json:"serviceType"`
	TokensStorage   string `json:"tokensStorage"`
	DeviceCacheFile string `json:"deviceCacheFile"`
}

// Load загружает и парсит оригинальный JSON-файл quasar.cfg.
func Load(path string) (*QuasarConfig, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("quasarcfg: read %s: %w", path, err)
	}

	var cfg QuasarConfig
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, fmt.Errorf("quasarcfg: parse %s: %w", path, err)
	}

	return &cfg, nil
}

// DefaultRootCAs returns a defensive clone of the cached system + Quasar vendor root CA pool.
// Changing CA_CERTIFICATES or editing/deleting watched certificate files invalidates the cache.
func DefaultRootCAs() *x509.CertPool {
	return rootca.DefaultCache.Pool()
}

// AccountInfo — извлечённые учётные данные из account_storage.dat.
type AccountInfo struct {
	Token      string `json:"token,omitempty"`
	MusicToken string `json:"music_token,omitempty"`
	XToken     string `json:"x_token,omitempty"`
	UID        string `json:"uid,omitempty"`
	Present    bool   `json:"present"`
}

// CleanOAuthToken возвращает чистый OAuth-токен без префиксов-разделителей
// ('>' или '='). Единая точка нормализации токена для всех слоёв
// (uniproxy, cloud, glagol, identity).
func CleanOAuthToken(tok string) string {
	tok = strings.TrimSpace(tok)
	tok = strings.TrimPrefix(tok, ">")
	tok = strings.TrimPrefix(tok, "=")
	return strings.TrimSpace(tok)
}

// CleanToken возвращает чистый OAuth-токен без префиксов-разделителей ('>' или '=').
func (a *AccountInfo) CleanToken() string {
	return CleanOAuthToken(a.Token)
}

// protoSafeSkip безопасно продвигает позицию на длину length-delimited поля.
// Возвращает false, если length вылазит за границы буфера (uint64→int при
// значении ≥ 2^63 дает отрицательный int и панику на слайсе).
func protoSafeSkip(b []byte, pos int, slen uint64) (int, bool) {
	if slen > uint64(len(b)-pos) {
		return pos, false
	}
	return pos + int(slen), true
}

// MaskIdentifier маскирует чувствительные идентификаторы (device_id, токены, серийные номера)
// перед сохранением или выводом.
func MaskIdentifier(s string) string {
	s = strings.TrimSpace(s)
	if len(s) == 0 {
		return ""
	}
	if len(s) <= 4 {
		return "****"
	}
	if len(s) <= 8 {
		return s[:2] + "****" + s[len(s)-2:]
	}
	return s[:4] + "****" + s[len(s)-4:]
}

// MaskedToken возвращает замаскированный OAuth-токен.
func (a *AccountInfo) MaskedToken() string {
	return MaskIdentifier(a.CleanToken())
}

// ParseAccountStorage читает оригинальный файл account_storage.dat
// (поддерживает как текстовый, так и бинарный Protobuf-формат).
func ParseAccountStorage(path string) (*AccountInfo, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return &AccountInfo{Present: false}, err
	}

	// 1. Точный парсинг бинарной структуры quasar.proto.AccountStorage
	if protoInfo, ok := parseAccountStorageProto(b); ok {
		return protoInfo, nil
	}

	// 2. Fallback на эвристический парсинг для старых версий или текстовых форматов
	info := &AccountInfo{Present: len(b) > 0}

	// Поиск OAuth-токенов (префикс y0__)
	var tokens []string
	searchStart := 0
	for searchStart < len(b) {
		idx := bytes.Index(b[searchStart:], []byte("y0__"))
		if idx == -1 {
			break
		}
		actualIdx := searchStart + idx
		start := actualIdx
		if actualIdx > 0 && (b[actualIdx-1] == '>' || b[actualIdx-1] == '=') {
			start = actualIdx - 1
		}

		end := actualIdx
		// Если токен находится в Protobuf length-delimited поле (wire type 2), учитываем длину поля
		if actualIdx >= 2 && (b[actualIdx-2]&0x07 == 2) {
			protoLen := int(b[actualIdx-1])
			if protoLen > 0 && actualIdx+protoLen <= len(b) {
				candidate := b[actualIdx : actualIdx+protoLen]
				valid := true
				for _, ch := range candidate {
					if !isOAuthChar(ch) {
						valid = false
						break
					}
				}
				if valid {
					end = actualIdx + protoLen
				}
			}
		}

		if end == actualIdx {
			// Текстовый или JSON формат: считываем строго до первого разделителя
			for end < len(b) && isOAuthChar(b[end]) {
				end++
			}
		}

		tok := strings.TrimSpace(string(b[start:end]))
		if len(tok) > 10 {
			tokens = append(tokens, tok)
		}
		if end > searchStart {
			searchStart = end
		} else {
			searchStart = actualIdx + 4
		}
	}

	if len(tokens) >= 2 {
		info.Token = tokens[0]
		info.MusicToken = tokens[1]
	} else if len(tokens) == 1 {
		info.Token = tokens[0]
	}

	// 2. Поиск X-Token (префикс 2:AAA: или $2:AAA:)
	if idx := bytes.Index(b, []byte("2:AAA:")); idx >= 0 {
		start := idx
		if idx > 0 && b[idx-1] == '$' {
			start = idx - 1
		}
		end := idx
		for end < len(b) && isXTokenChar(b[end]) {
			end++
		}
		info.XToken = string(b[start:end])
	}

	// 3. Поиск Passport UID пользователя (varint после тегов 0x10 или 0x18 в конце файла)
	for i := len(b) - 1; i >= 0; i-- {
		if b[i] == 0x10 || b[i] == 0x18 {
			vIdx := i + 1
			var val uint64
			var shift uint
			for vIdx < len(b) {
				vb := b[vIdx]
				vIdx++
				val |= uint64(vb&0x7f) << shift
				shift += 7
				if (vb & 0x80) == 0 {
					break
				}
			}
			if val > 1000000 {
				info.UID = fmt.Sprintf("%d", val)
				break
			}
		}
	}

	return info, nil
}

// parseAccountStorageProto декодирует каноническую Protobuf-структуру quasar.proto.AccountStorage.
func parseAccountStorageProto(b []byte) (*AccountInfo, bool) {
	if len(b) == 0 || b[0] != 0x0a { // Field 1 (len-delimited) = AccountInfo
		return nil, false
	}
	info := &AccountInfo{Present: true}
	var (
		token      string
		musicToken string
		xToken     string
		uid        uint64
	)

	pos := 0
	for pos < len(b) {
		tag, n := binary.Uvarint(b[pos:])
		if n <= 0 {
			break
		}
		pos += n
		field := tag >> 3
		wire := tag & 0x7
		switch {
		case field == 1 && wire == 2: // AccountInfo
			vlen, n := binary.Uvarint(b[pos:])
			if n <= 0 || pos+n+int(vlen) > len(b) {
				break
			}
			pos += n
			accBytes := b[pos : pos+int(vlen)]
			pos += int(vlen)

			apos := 0
			for apos < len(accBytes) {
				atag, an := binary.Uvarint(accBytes[apos:])
				if an <= 0 {
					break
				}
				apos += an
				afield := atag >> 3
				awire := atag & 0x7
				switch {
				case afield == 1 && awire == 0: // uid
					v, vn := binary.Uvarint(accBytes[apos:])
					if vn > 0 {
						uid = v
						apos += vn
					}
				case afield == 2 && awire == 2: // direct oauth_token
					slen, sn := binary.Uvarint(accBytes[apos:])
					if sn > 0 && apos+sn+int(slen) <= len(accBytes) {
						apos += sn
						sval := string(accBytes[apos : apos+int(slen)])
						apos += int(slen)
						if strings.HasPrefix(sval, "y0__") {
							token = sval
						}
					}
				case afield == 3 && awire == 2: // direct music_token
					slen, sn := binary.Uvarint(accBytes[apos:])
					if sn > 0 && apos+sn+int(slen) <= len(accBytes) {
						apos += sn
						sval := string(accBytes[apos : apos+int(slen)])
						apos += int(slen)
						if strings.HasPrefix(sval, "y0__") {
							musicToken = sval
						}
					}
				case afield == 4 && awire == 2: // direct x_token
					slen, sn := binary.Uvarint(accBytes[apos:])
					if sn > 0 && apos+sn+int(slen) <= len(accBytes) {
						apos += sn
						sval := string(accBytes[apos : apos+int(slen)])
						apos += int(slen)
						if strings.HasPrefix(sval, "2:AAA:") {
							xToken = sval
						}
					}
				case afield == 7 && awire == 2: // OAuthInfo (oauth_token, x_token)
					olen, on := binary.Uvarint(accBytes[apos:])
					if on <= 0 || apos+on+int(olen) > len(accBytes) {
						break
					}
					apos += on
					oauthBytes := accBytes[apos : apos+int(olen)]
					apos += int(olen)

					opos := 0
					for opos < len(oauthBytes) {
						otag, otn := binary.Uvarint(oauthBytes[opos:])
						if otn <= 0 {
							break
						}
						opos += otn
						ofield := otag >> 3
						owire := otag & 0x7
						if owire == 2 {
							slen, sn := binary.Uvarint(oauthBytes[opos:])
							if sn <= 0 || opos+sn+int(slen) > len(oauthBytes) {
								break
							}
							opos += sn
							sval := string(oauthBytes[opos : opos+int(slen)])
							opos += int(slen)
							if ofield == 1 && strings.HasPrefix(sval, "y0__") {
								token = sval
							} else if ofield == 2 && strings.HasPrefix(sval, "2:AAA:") {
								xToken = sval
							}
						} else if owire == 0 {
							_, vn := binary.Uvarint(oauthBytes[opos:])
							if vn > 0 {
								opos += vn
							}
						} else {
							break
						}
					}
				case afield == 8 && awire == 2: // MusicOAuthInfo (music_token)
					mlen, mn := binary.Uvarint(accBytes[apos:])
					if mn <= 0 || apos+mn+int(mlen) > len(accBytes) {
						break
					}
					apos += mn
					musicBytes := accBytes[apos : apos+int(mlen)]
					apos += int(mlen)

					mpos := 0
					for mpos < len(musicBytes) {
						mtag, mtn := binary.Uvarint(musicBytes[mpos:])
						if mtn <= 0 {
							break
						}
						mpos += mtn
						mfield := mtag >> 3
						mwire := mtag & 0x7
						if mwire == 2 {
							slen, sn := binary.Uvarint(musicBytes[mpos:])
							if sn <= 0 || mpos+sn+int(slen) > len(musicBytes) {
								break
							}
							mpos += sn
							sval := string(musicBytes[mpos : mpos+int(slen)])
							mpos += int(slen)
							if mfield == 1 && strings.HasPrefix(sval, "y0__") {
								musicToken = sval
							}
						} else if mwire == 0 {
							_, vn := binary.Uvarint(musicBytes[mpos:])
							if vn > 0 {
								mpos += vn
							}
						} else {
							break
						}
					}
				case awire == 0:
					_, vn := binary.Uvarint(accBytes[apos:])
					if vn > 0 {
						apos += vn
					}
				case awire == 2:
					slen, sn := binary.Uvarint(accBytes[apos:])
					if sn > 0 {
						var ok bool
						if apos, ok = protoSafeSkip(accBytes, apos+sn, slen); !ok {
							apos = len(accBytes)
						}
					}
				default:
					apos = len(accBytes)
				}
			}
		case (field == 2 || field == 3) && wire == 0: // owner_uid / active_uid
			v, vn := binary.Uvarint(b[pos:])
			if vn > 0 {
				if uid == 0 {
					uid = v
				}
				pos += vn
			}
		default:
			if wire == 0 {
				_, vn := binary.Uvarint(b[pos:])
				if vn > 0 {
					pos += vn
				}
			} else if wire == 2 {
				slen, sn := binary.Uvarint(b[pos:])
				if sn > 0 {
					var ok bool
					if pos, ok = protoSafeSkip(b, pos+sn, slen); !ok {
						pos = len(b)
					}
				}
			} else {
				pos = len(b)
			}
		}
	}

	if token != "" || musicToken != "" || xToken != "" {
		info.Token = token
		info.MusicToken = musicToken
		info.XToken = xToken
		if uid > 0 {
			info.UID = strconv.FormatUint(uid, 10)
		}
		return info, true
	}
	return nil, false
}

func isOAuthChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '.'
}

func isXTokenChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == ':' || c == '+' || c == '/' || c == '=' || c == '$'
}

// EndpointStatus — результат проверки связи с эндпоинтом.
type EndpointStatus struct {
	URL       string `json:"url"`
	Reachable bool   `json:"reachable"`
	Status    string `json:"status"`
	LatencyMs int64  `json:"latency_ms,omitempty"`
}

// ProbeEndpoints проверяет доступность внешних эндпоинтов Яндекса из quasar.cfg.
func ProbeEndpoints(ctx context.Context, cfg *QuasarConfig) map[string]EndpointStatus {
	results := map[string]EndpointStatus{}

	// 1. backendUrl (https://quasar.yandex.net)
	if cfg.Common.BackendUrl != "" {
		results["backendUrl"] = probeHTTP(ctx, cfg.Common.BackendUrl)
	}

	// 2. arpc_client.server_url (https://rpc.alice.yandex.net)
	if cfg.ArpcClient.ServerUrl != "" {
		results["arpc_client"] = probeHTTP(ctx, cfg.ArpcClient.ServerUrl)
	}

	// 3. passportUrl (https://oauth.yandex.ru)
	if cfg.Authd.PassportUrl != "" {
		results["passportUrl"] = probeHTTP(ctx, cfg.Authd.PassportUrl)
	}

	// 4. uniProxyUrl (wss://uniproxy.alice.yandex.net/uni.ws)
	if cfg.Aliced.UniProxyUrl != "" {
		results["uniProxyUrl"] = probeTLS(ctx, cfg.Aliced.UniProxyUrl, "443")
	}

	return results
}

func probeHTTP(ctx context.Context, targetURL string) EndpointStatus {
	start := time.Now()
	reqCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, "GET", targetURL, nil)
	if err != nil {
		return EndpointStatus{URL: targetURL, Reachable: false, Status: err.Error()}
	}

	client := &http.Client{
		Timeout: 3 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
	}
	resp, err := client.Do(req)
	latency := time.Since(start).Milliseconds()

	if err != nil {
		return EndpointStatus{URL: targetURL, Reachable: false, Status: err.Error(), LatencyMs: latency}
	}
	defer resp.Body.Close()

	return EndpointStatus{
		URL:       targetURL,
		Reachable: true,
		Status:    fmt.Sprintf("HTTP %d (%s)", resp.StatusCode, resp.Status),
		LatencyMs: latency,
	}
}

func probeTLS(ctx context.Context, rawURL, defaultPort string) EndpointStatus {
	clean := strings.TrimPrefix(rawURL, "wss://")
	clean = strings.TrimPrefix(clean, "ws://")
	clean = strings.TrimPrefix(clean, "https://")
	clean = strings.TrimPrefix(clean, "http://")
	host := clean
	if idx := strings.IndexByte(host, '/'); idx >= 0 {
		host = host[:idx]
	}
	if !strings.Contains(host, ":") {
		host = net.JoinHostPort(host, defaultPort)
	}

	start := time.Now()
	dialer := net.Dialer{Timeout: 3 * time.Second}
	conn, err := tls.DialWithDialer(&dialer, "tcp", host, &tls.Config{InsecureSkipVerify: true})
	latency := time.Since(start).Milliseconds()

	if err != nil {
		return EndpointStatus{URL: rawURL, Reachable: false, Status: err.Error(), LatencyMs: latency}
	}
	defer conn.Close()

	return EndpointStatus{
		URL:       rawURL,
		Reachable: true,
		Status:    "TLS Handshake SUCCESS",
		LatencyMs: latency,
	}
}
