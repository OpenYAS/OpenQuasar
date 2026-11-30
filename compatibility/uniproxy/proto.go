package uniproxy

import (
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// GeoInfo хранит координаты и таймзону устройства (для корректной работы погоды и локальных сценариев).
type GeoInfo struct {
	Lat      float64
	Lon      float64
	Timezone string
}

var (
	geoCacheMu sync.Mutex
	geoCached  GeoInfo
	geoCacheOk bool
	geoCacheAt time.Time

	expCacheMu sync.Mutex
	expCached  []string
	expCacheAt time.Time
)

// defaultGeo возвращает параметры геопозиции устройства (из /data/quasar/data/geosync.state при наличии или Москва).
func defaultGeo() GeoInfo {
	if geo, ok := readSystemGeo(); ok {
		return geo
	}
	return GeoInfo{
		Lat:      55.7558,
		Lon:      37.6173,
		Timezone: "Europe/Moscow",
	}
}

func readSystemGeo() (GeoInfo, bool) {
	geoCacheMu.Lock()
	if time.Since(geoCacheAt) < time.Minute && geoCacheOk {
		info := geoCached
		geoCacheMu.Unlock()
		return info, true
	}
	geoCacheMu.Unlock()

	paths := []string{
		os.Getenv("GEOSYNC_STATE_PATH"),
		"/data/quasar/data/geosync.state",
		"/bkupgrade/data/quasar/data/geosync.state",
	}
	for _, p := range paths {
		if p == "" {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil || len(b) < 16 {
			continue
		}
		var lat, lon float64
		var tz string
		pos := 0
		for pos < len(b) {
			tag, n := binary.Uvarint(b[pos:])
			if n <= 0 {
				break
			}
			pos += n
			f := tag >> 3
			w := tag & 7
			if w == 2 {
				flen, fn := binary.Uvarint(b[pos:])
				if fn <= 0 || pos+fn+int(flen) > len(b) {
					break
				}
				pos += fn
				fBytes := b[pos : pos+int(flen)]
				pos += int(flen)
				if f == 1 { // Location (fixed64 double lat, fixed64 double lon)
					lpos := 0
					for lpos < len(fBytes) {
						ltag, ln := binary.Uvarint(fBytes[lpos:])
						if ln <= 0 {
							break
						}
						lpos += ln
						lf := ltag >> 3
						lw := ltag & 7
						if lw == 1 && lpos+8 <= len(fBytes) { // fixed64
							val := math.Float64frombits(binary.LittleEndian.Uint64(fBytes[lpos : lpos+8]))
							lpos += 8
							if lf == 1 {
								lat = val
							} else if lf == 2 {
								lon = val
							}
						} else {
							break
						}
					}
				} else if f == 2 { // Timezone
					tpos := 0
					for tpos < len(fBytes) {
						ttag, tn := binary.Uvarint(fBytes[tpos:])
						if tn <= 0 {
							break
						}
						tpos += tn
						tf := ttag >> 3
						tw := ttag & 7
						if tf == 1 && tw == 2 {
							tlen, sn := binary.Uvarint(fBytes[tpos:])
							if sn > 0 && tpos+sn+int(tlen) <= len(fBytes) {
								tpos += sn
								tz = string(fBytes[tpos : tpos+int(tlen)])
								tpos += int(tlen)
							}
						} else {
							break
						}
					}
				}
			} else if w == 0 {
				_, vn := binary.Uvarint(b[pos:])
				if vn > 0 {
					pos += vn
				}
			} else {
				break
			}
		}
		if lat != 0 && lon != 0 {
			if tz == "" {
				tz = "Europe/Moscow"
			}
			res := GeoInfo{Lat: lat, Lon: lon, Timezone: tz}
			geoCacheMu.Lock()
			geoCached = res
			geoCacheOk = true
			geoCacheAt = time.Now()
			geoCacheMu.Unlock()
			return res, true
		}
	}
	return GeoInfo{}, false
}

func readUserExperiments() []string {
	expCacheMu.Lock()
	if time.Since(expCacheAt) < time.Minute && len(expCached) > 0 {
		res := append([]string(nil), expCached...)
		expCacheMu.Unlock()
		return res
	}
	expCacheMu.Unlock()

	paths := []string{
		os.Getenv("USER_CONFIG_PATH"),
		"/data/quasar/data/user_config.dat",
		"/bkupgrade/data/quasar/data/user_config.dat",
	}
	for _, p := range paths {
		if p == "" {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil || len(b) < 16 {
			continue
		}
		s := string(b)
		idx := strings.Index(s, `"experiments"`)
		if idx == -1 {
			continue
		}
		start := strings.Index(s[idx:], "[")
		if start == -1 {
			continue
		}
		start += idx
		end := strings.Index(s[start:], "]")
		if end == -1 {
			continue
		}
		end += start + 1
		var exps []string
		if err := json.Unmarshal([]byte(s[start:end]), &exps); err == nil && len(exps) > 0 {
			expCacheMu.Lock()
			expCached = append([]string(nil), exps...)
			expCacheAt = time.Now()
			expCacheMu.Unlock()
			return exps
		}
	}
	return nil
}

func parseExperimentsMap(exps []string) map[string]interface{} {
	m := make(map[string]interface{})
	for _, e := range exps {
		if k, v, ok := strings.Cut(e, "="); ok {
			m[k] = v
		} else {
			m[e] = "1"
		}
	}
	return m
}

// SanitizeUTF8 проверяет и при необходимости корректно преобразует строку из CP866 или Windows-1251 в валидный UTF-8.
func SanitizeUTF8(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	b := []byte(s)

	cp866Score := 0
	cp1251Score := 0
	for _, c := range b {
		switch {
		case c == 0xA8 || c == 0xB8:
			cp1251Score += 2
		case c == 0xF0 || c == 0xF1:
			cp866Score += 2
		case c >= 0xA0 && c <= 0xAF:
			cp866Score += 3
		case c >= 0x80 && c <= 0x9F:
			cp866Score += 2
		case c >= 0xF2 && c <= 0xFF:
			cp1251Score += 3
		case c >= 0xC0 && c <= 0xDF:
			cp1251Score += 2
		}
	}

	isCP866 := cp866Score > cp1251Score

	var runes []rune
	for _, c := range b {
		if c < 0x80 {
			runes = append(runes, rune(c))
			continue
		}
		if isCP866 {
			switch {
			case c >= 0x80 && c <= 0xAF:
				runes = append(runes, rune(0x0410+int(c-0x80)))
			case c >= 0xE0 && c <= 0xEF:
				runes = append(runes, rune(0x0440+int(c-0xE0)))
			case c == 0xF0:
				runes = append(runes, 'Ё')
			case c == 0xF1:
				runes = append(runes, 'ё')
			default:
				runes = append(runes, rune(c))
			}
		} else {
			// Windows-1251
			switch {
			case c == 0xA8:
				runes = append(runes, 'Ё')
			case c == 0xB8:
				runes = append(runes, 'ё')
			case c >= 0xC0 && c <= 0xFF:
				runes = append(runes, rune(0x0410+int(c-0xC0)))
			default:
				runes = append(runes, rune(c))
			}
		}
	}
	return string(runes)
}

func computeUUID(deviceID string) string {
	if len(deviceID) == 32 && !strings.Contains(deviceID, "-") && !strings.HasPrefix(deviceID, "LG") {
		return deviceID
	}
	h := md5.Sum([]byte(deviceID))
	return hex.EncodeToString(h[:])
}

// ProtoField описывает одно поле Protobuf wire формата.
type ProtoField struct {
	Num    uint32
	Wire   uint32
	Value  []byte
	Varint uint64
}

func appendVarint(buf []byte, fieldNum uint32, val uint64) []byte {
	tag := (uint64(fieldNum) << 3) | 0
	buf = binary.AppendUvarint(buf, tag)
	return binary.AppendUvarint(buf, val)
}

func appendString(buf []byte, fieldNum uint32, val string) []byte {
	return appendBytes(buf, fieldNum, []byte(val))
}

func appendBytes(buf []byte, fieldNum uint32, data []byte) []byte {
	tag := (uint64(fieldNum) << 3) | 2
	buf = binary.AppendUvarint(buf, tag)
	buf = binary.AppendUvarint(buf, uint64(len(data)))
	return append(buf, data...)
}

// BuildSynchronizeStateProto строит TClientMessage для SynchronizeState.
func BuildSynchronizeStateProto(msgID, token, apiKey, deviceID, platform, model string, features []string) []byte {
	if len(features) == 0 {
		features = DefaultSupportedFeatures
	}
	uuid := computeUUID(deviceID)

	// 1. TEventHeader (MessageId = 1)
	var hdrBuf []byte
	hdrBuf = appendString(hdrBuf, 1, msgID)

	// 2. Application (TClientInfoProto)
	var appBuf []byte
	appBuf = appendString(appBuf, 1, "aliced")
	appBuf = appendString(appBuf, 2, "1.0")
	appBuf = appendString(appBuf, 3, "Linux")
	appBuf = appendString(appBuf, 4, platform)
	appBuf = appendString(appBuf, 5, uuid)
	appBuf = appendString(appBuf, 6, deviceID)
	appBuf = appendString(appBuf, 7, "ru-RU")
	appBuf = appendString(appBuf, 11, model)
	appBuf = appendString(appBuf, 12, "Yandex")

	// 3. TSynchronizeStateRequest
	var syncBuf []byte
	if token != "" {
		syncBuf = appendString(syncBuf, 1, token)
	}
	if apiKey != "" {
		syncBuf = appendString(syncBuf, 2, apiKey)
	}
	syncBuf = appendBytes(syncBuf, 3, appBuf)
	for _, f := range features {
		syncBuf = appendString(syncBuf, 4, f)
	}

	// 4. TClientMessage.TEvent
	var eventBuf []byte
	eventBuf = appendBytes(eventBuf, 1, hdrBuf)  // Header = 1
	eventBuf = appendBytes(eventBuf, 5, syncBuf) // SynchronizeStateRequest = 5

	// 5. TClientMessage
	var clientMsg []byte
	clientMsg = appendBytes(clientMsg, 1, eventBuf) // Event = 1
	return clientMsg
}

// DefaultSupportedFeatures определяет список аппаратно-программных возможностей колонки,
// поддерживаемых оригинальным Quasar (воспроизведение музыки, радио, таймеры, будильники и др.).
var DefaultSupportedFeatures = []string{
	"audio_client",
	"audio_player",
	"radio",
	"music",
	"set_timer",
	"set_alarm",
	"change_alarm_sound",
	"change_alarm_sound_level",
	"volume_relative_granularity",
	"multiroom",
	"multiroom_cluster",
	"bluetooth_player",
	"tts_play_placeholder",
	"audio_player_continue_directive",
	"music_player_allow_shots",
}

// BuildTextInputJSON строит стандартный JSON запрос TextInput для UniProxy (совместимый с aliced).
func BuildTextInputJSON(msgID, token, text, deviceID, platform, model string, soundLevel int, isMuted bool, accountUID ...string) []byte {
	text = SanitizeUTF8(text)
	uuid := computeUUID(deviceID)
	geo := defaultGeo()
	uid := ""
	if len(accountUID) > 0 {
		uid = accountUID[0]
	}

	if soundLevel < 0 {
		soundLevel = 0
	} else if soundLevel > 10 {
		soundLevel = 10
	}

	loc, _ := time.LoadLocation(geo.Timezone)
	if loc == nil {
		loc = time.Local
	}
	clientTime := time.Now().In(loc).Format("20060102T150405")
	expMap := parseExperimentsMap(readUserExperiments())

	deviceState := map[string]interface{}{
		"device_id":       deviceID,
		"sound_level":     soundLevel,
		"sound_max_level": 10,
		"is_muted":        isMuted,
		"sound_muted":     isMuted,
		"mics_muted":      false,
		"music": map[string]interface{}{
			"player": map[string]interface{}{
				"pause": true,
			},
		},
		"audio_player": map[string]interface{}{
			"player_state": "Stopped",
		},
		"bluetooth": map[string]interface{}{
			"player": map[string]interface{}{
				"pause": true,
			},
		},
		"alarms_state": "",
		"timers": map[string]interface{}{
			"active_timers": []map[string]interface{}{},
		},
		"device_config": map[string]interface{}{
			"content_settings": "medium",
			"spotter":          "alisa",
		},
	}

	locMap := map[string]interface{}{
		"lat":      geo.Lat,
		"lon":      geo.Lon,
		"accuracy": 15.0,
		"recency":  1000.0,
	}

	appMap := map[string]interface{}{
		"app_id":              "aliced",
		"app_version":         "1.0",
		"os_platform":         "Linux",
		"os_version":          "Linux",
		"platform":            platform,
		"uuid":                uuid,
		"device_id":           deviceID,
		"lang":                "ru-RU",
		"client_time":         clientTime,
		"timezone":            geo.Timezone,
		"timestamp":           fmt.Sprintf("%d", time.Now().Unix()),
		"device_model":        model,
		"device_manufacturer": "Yandex",
		"auth_token":          token,
		"passport_uid":        uid,
		"quasmodrom_group":    "production",
		"client_type":         "IOSDK",
	}

	m := map[string]interface{}{
		"event": map[string]interface{}{
			"header": map[string]interface{}{
				"namespace": "Vins",
				"name":      "TextInput",
				"messageId": msgID,
			},
			"payload": map[string]interface{}{
				"header": map[string]interface{}{
					"request_id":      msgID,
					"sequence_number": 0,
				},
				"location":           locMap,
				"supported_features": DefaultSupportedFeatures,
				"oauth_token":        token,
				"auth_token":         token,
				"passport_uid":       uid,
				"application":        appMap,
				"device_state":       deviceState,
				"request": map[string]interface{}{
					"event": map[string]interface{}{
						"type": "text_input",
						"text": text,
					},
					"voice_session": false,
					"experiments":   expMap,
					"additional_options": map[string]interface{}{
						"oauth_token":  token,
						"passport_uid": uid,
					},
				},
			},
		},
	}

	data, _ := json.Marshal(m)
	return data
}

// BuildVoiceInputProto строит TClientMessage для голосового запроса
// пользователя (VoiceInput) — задача 12.2, номера полей по дескриптору:
//
//	TClientMessage{Event=1{TEvent{Header=1{MessageId=1, StreamId=4},
//	                       VoiceInput=3{ TAliceRequestProto }}}}
//	TAliceRequestProto{Header=1{RequestId=1}, Application=2, Request=3{
//	    Event=1{Type=1 (voice_input)}, AdditionalOptions=5{OAuthToken=1},
//	    VoiceSession=6, ActivationType=14 ("spotter")},
//	  Firmware=13, EnableSpotterValidation=15, SpotterPhrase=16,
//	  Lang=18, Topic=19, Format=22}
//
// Прежний билдер клал VoiceInput в поле 2 (= TextInput!) и использовал
// номера Format=4/SpotterPhrase=5/Topic=8/Lang=9 — все не соответствовали
// дескриптору (22/16/19/18). DeviceStateRaw/EnvironmentStateRaw/
// UniproxyOptions/Location/Experiments сознательно опущены: корректное
// содержимое не подтверждено источником — ограничение зафиксировано в
// docs/audit/UNIPROXY_OUTBOUND_PROTOCOL.md (не выдумываем значения).
func BuildVoiceInputProto(msgID, token, deviceID, platform, model, firmware string, streamID uint32, enableSpotterValidation bool) []byte {
	uuid := computeUUID(deviceID)

	// 1. TAliceRequestProto.THeader{RequestId=1}
	var aliceHdr []byte
	aliceHdr = appendString(aliceHdr, 1, msgID)

	// 2. Application (TClientInfoProto) — поля подтверждены ранее (12.1):
	//    AppId=1, AppVersion=2, OS=3, Platform=4, UUID=5, DeviceId=6,
	//    Lang=7, Model=11, Manufacturer=12.
	var appBuf []byte
	appBuf = appendString(appBuf, 1, "aliced")
	appBuf = appendString(appBuf, 2, "1.0")
	appBuf = appendString(appBuf, 3, "Linux")
	appBuf = appendString(appBuf, 4, platform)
	appBuf = appendString(appBuf, 5, uuid)
	appBuf = appendString(appBuf, 6, deviceID)
	appBuf = appendString(appBuf, 7, "ru-RU")
	appBuf = appendString(appBuf, 11, model)
	appBuf = appendString(appBuf, 12, "Yandex")

	// 3. Request{Event=1{Type=1 voice_input}, AdditionalOptions=5, VoiceSession=6, ActivationType=14}
	var evBuf []byte
	evBuf = appendVarint(evBuf, 1, 1) // NAlice.TEvent.Type: voice_input
	var optBuf []byte
	if token != "" {
		optBuf = appendString(optBuf, 1, token) // TAdditionalOptions.OAuthToken = 1
	}
	var reqBuf []byte
	reqBuf = appendBytes(reqBuf, 1, evBuf)
	if len(optBuf) > 0 {
		reqBuf = appendBytes(reqBuf, reqFieldAdditionalOptions, optBuf)
	}
	reqBuf = appendVarint(reqBuf, reqFieldVoiceSession, 1)
	reqBuf = appendString(reqBuf, reqFieldActivationType, "spotter")

	// 4. TAliceRequestProto
	var aliceReq []byte
	aliceReq = appendBytes(aliceReq, arpFieldHeader, aliceHdr)
	aliceReq = appendBytes(aliceReq, arpFieldApplication, appBuf)
	aliceReq = appendBytes(aliceReq, arpFieldRequest, reqBuf)
	if firmware != "" {
		aliceReq = appendString(aliceReq, arpFieldFirmware, firmware)
	}
	if enableSpotterValidation {
		aliceReq = appendVarint(aliceReq, arpFieldEnableSpotterValidation, 1)
	}
	aliceReq = appendString(aliceReq, arpFieldSpotterPhrase, DefaultSpotterPhrase)
	aliceReq = appendString(aliceReq, arpFieldLang, "ru-RU")
	aliceReq = appendString(aliceReq, arpFieldTopic, "quasar-general")
	aliceReq = appendString(aliceReq, arpFieldFormat, DefaultVoiceFormat)

	// 5. TClientMessage.TEvent{Header=1{MessageId=1, StreamId=4}, VoiceInput=3}
	var hdrBuf []byte
	hdrBuf = appendString(hdrBuf, 1, msgID)
	hdrBuf = appendVarint(hdrBuf, hdrFieldStreamID, uint64(streamID))
	var eventBuf []byte
	eventBuf = appendBytes(eventBuf, 1, hdrBuf)
	eventBuf = appendBytes(eventBuf, ceventVoiceInput, aliceReq)

	var clientMsg []byte
	clientMsg = appendBytes(clientMsg, 1, eventBuf)
	return clientMsg
}

// BuildSpotterEndProto строит TClientMessage с StreamControl{SpotterEnd}:
// сигнал валидации слова активации после pre-roll. SpotterEnd — пустое
// сообщение (oneof Action); MessageId у StreamControl обязателен для Close
// (наблюдение alice-emulator), SpotterEnd сопровождаем идентификатором для
// трассировки.
func BuildSpotterEndProto(streamID uint32, msgID string) []byte {
	var sc []byte
	sc = appendVarint(sc, scFieldStreamID, uint64(streamID))
	sc = appendString(sc, scFieldMessageID, msgID)
	sc = appendBytes(sc, scFieldSpotterEnd, []byte{}) // TActionSpotterEnd{} — пустое
	var msg []byte
	msg = appendBytes(msg, tsmFieldStreamControl, sc)
	return msg
}

// BuildStreamControlCloseProto строит TClientMessage с
// StreamControl{Close{Reason}} — завершение голосового потока клиентом.
// MessageId ОБЯЗАТЕЛЕН (наблюдение alice-emulator: без него сервер бросает
// EventException "StreamControl without 'messageId'").
// Подтверждённое наблюдаемое значение Reason при завершении собственной
// речи станции — CANCEL (4) (fixtures voice-clock id-047, screen-divui id-007).
func BuildStreamControlCloseProto(streamID uint32, reason int32, msgID string) []byte {
	var closeMsg []byte
	closeMsg = appendVarint(closeMsg, 1, uint64(reason)) // TActionClose.Reason
	var sc []byte
	sc = appendVarint(sc, scFieldStreamID, uint64(streamID))
	sc = appendString(sc, scFieldMessageID, msgID)
	sc = appendBytes(sc, scFieldClose, closeMsg)
	var msg []byte
	msg = appendBytes(msg, tsmFieldStreamControl, sc)
	return msg
}

// BuildTtsGenerateProto строит TClientMessage для запроса синтеза речи (TTS).
func BuildTtsGenerateProto(msgID, text, voice string) []byte {
	text = SanitizeUTF8(text)
	// 1. TEventHeader (MessageId = 1)
	var hdrBuf []byte
	hdrBuf = appendString(hdrBuf, 1, msgID)

	// 2. TTtsGenerate
	var ttsBuf []byte
	ttsBuf = appendString(ttsBuf, 1, "ru-RU")      // Lang = 1
	ttsBuf = appendString(ttsBuf, 3, "audio/opus") // Format = 3
	ttsBuf = appendString(ttsBuf, 7, text)         // Text = 7
	if voice == "" {
		voice = "shitova"
	}
	ttsBuf = appendString(ttsBuf, 8, voice) // Voice = 8

	// 3. TClientMessage.TEvent (Header = 1, TtsGenerate = 13)
	var eventBuf []byte
	eventBuf = appendBytes(eventBuf, 1, hdrBuf)  // Header = 1
	eventBuf = appendBytes(eventBuf, 13, ttsBuf) // TtsGenerate = 13

	// 4. TClientMessage
	var clientMsg []byte
	clientMsg = appendBytes(clientMsg, 1, eventBuf) // Event = 1
	return clientMsg
}

// ParseProtoFields парсит поток байт Protobuf на отдельные поля.
func ParseProtoFields(data []byte) ([]ProtoField, error) {
	var fields []ProtoField
	idx := 0
	for idx < len(data) {
		tag, n := binary.Uvarint(data[idx:])
		if n <= 0 {
			return fields, errors.New("invalid tag")
		}
		idx += n
		fieldNum := uint32(tag >> 3)
		wireType := uint32(tag & 0x7)
		switch wireType {
		case 0: // Varint
			val, n := binary.Uvarint(data[idx:])
			if n <= 0 {
				return fields, errors.New("invalid varint")
			}
			idx += n
			fields = append(fields, ProtoField{Num: fieldNum, Wire: wireType, Varint: val})
		case 2: // Length-delimited
			length, n := binary.Uvarint(data[idx:])
			// length >= 2^63: int(length) отрицателен → проверки проходят,
			// слайс паникует. Проверяем в uint64.
			if n <= 0 || length > uint64(len(data)-idx-n) {
				return fields, errors.New("invalid length")
			}
			idx += n
			val := data[idx : idx+int(length)]
			idx += int(length)
			fields = append(fields, ProtoField{Num: fieldNum, Wire: wireType, Value: val})
		case 5: // 32-bit fixed
			if idx+4 > len(data) {
				return fields, errors.New("truncated fixed32")
			}
			val := data[idx : idx+4]
			idx += 4
			fields = append(fields, ProtoField{Num: fieldNum, Wire: wireType, Value: val})
		case 1: // 64-bit fixed
			if idx+8 > len(data) {
				return fields, errors.New("truncated fixed64")
			}
			val := data[idx : idx+8]
			idx += 8
			fields = append(fields, ProtoField{Num: fieldNum, Wire: wireType, Value: val})
		default:
			return fields, fmt.Errorf("unsupported wire type %d for field %d", wireType, fieldNum)
		}
	}
	return fields, nil
}

// ─────────────────────────────────────────────────────────────────────────────
// Разбор входящих TServerMessage (AAPI protobuf) — задача 12.1.
//
// Источник номеров полей: восстановленный дескриптор NAlice.NAliceApi
// (protobufjs-дескриптор в v3rt3p/quasar-server src/protos/protos.js),
// согласуется с docs/contracts/aapi.md и docs/contracts/uniproxy.md
// проекта angellfear/alice-emulator. Номера из OpenQuasar ранее
// (InputStartAck=10, AliceResponse=2, TtsSpeak=14, InvalidAuth=17,
// SynchronizeStateResponse=24) подтверждены тем же дескриптором.
//
// Ключевой факт, изменивший маршрутизацию: StreamControl — НЕ событие внутри
// TEvent, а соседнее поле TServerMessage (Event=1, StreamControl=2).
// ─────────────────────────────────────────────────────────────────────────────

// Номера полей TServerMessage (поле = (num<<3)|wire в теге).
const (
	tsmFieldEvent         = 1 // TServerMessage.Event (TEvent)
	tsmFieldStreamControl = 2 // TServerMessage.StreamControl (TStreamControl)
)

// Номера полей oneof TServerMessage.TEvent (25 событий по дескриптору;
// перечислены только используемые нами, остальные — через unknownField).
const (
	teventHeader                   = 1  // TEventHeader
	teventAliceResponse            = 2  // TAliceResponseProto
	teventDeferredAliceResponse    = 3  // TDeferedAliceResponseProto
	teventGoAway                   = 4  // TGoAway
	teventPush                     = 5  // TPush
	teventSyncPush                 = 8  // TSyncPush
	teventEventException           = 9  // TEventException
	teventInputStartAck            = 10 // TInputStartAck
	teventLogAck                   = 11 // TLogAck
	teventPing                     = 12 // TPing
	teventAsrResult                = 13 // TAsrResult
	teventTtsSpeak                 = 14 // TTtsSpeak
	teventServerRequestReady       = 15 // TServerRequestReady
	teventSpotterValidation        = 16 // TSpotterValidation
	teventInvalidAuth              = 17 // TInvalidAuth
	teventTtsTimings               = 18 // TTtsTimings
	teventAsrMusicResult           = 19 // TAsrMusicResult
	teventDataProxyRequest         = 22 // TDataProxyRequest
	teventFileUploadResponse       = 23 // TFileUploadResponse
	teventSynchronizeStateResponse = 24 // TSynchronizeStateResponse
	teventSpeechControl            = 25 // TSpeechControl
	teventServerSubscriptionState  = 32 // TServerSubscriptionState
	teventRequestStatAck           = 36 // TRequestStatAck
	teventAudioTranscriptionResp   = 38 // TAudioTranscriptionInputResponse
	teventChunkAck                 = 39 // TChunkAck
)

// Номера полей TEventHeader.
const (
	hdrFieldMessageID    = 1 // string MessageId
	hdrFieldRefMessageID = 2 // string RefMessageId — correlation с запросом
	hdrFieldStreamID     = 4 // int64 StreamId (канал аудио)
	hdrFieldAck          = 5 // int64 Ack (мс)
)

// Номера полей TStreamControl.
const (
	scFieldStreamID   = 1 // int64 StreamId
	scFieldMessageID  = 2 // string MessageId (обязателен для Close)
	scFieldClose      = 3 // TActionClose (oneof Action)
	scFieldSpotterEnd = 4 // TActionSpotterEnd (oneof Action)
	scFieldLazyTTS    = 5 // TActionLazyTTS (oneof Action)
)

// CloseReason — enum TStreamControl.TActionClose.EReason (значения из
// дескриптора; не выдуманы). Используется при Close сервером.
const (
	CloseReasonOK              = 0 // нормальное завершение канала
	CloseReasonInternalError   = 1 // сбой распознавания/лимитов
	CloseReasonStopRecording   = 2 // сервер остановил запись микрофона
	CloseReasonAudioSourceStop = 3
	CloseReasonCancel          = 4 // запрос вытеснен/отменён
	CloseReasonNoSpeech        = 5 // речь не обнаружена
)

// Номера полей TAsrResult.
const (
	asrFieldResponseCode          = 1  // int32/enum
	asrFieldMessagesCount         = 2  // uint32
	asrFieldEndOfUtt              = 3  // bool: true — финальный результат
	asrFieldRecognition           = 4  // repeated TAsrRecognition
	asrFieldAggregatedRecognition = 15 // TAggregatedRecognition
)

// Номера полей TAsrRecognition / TAggregatedRecognition.
const (
	asrRecFieldConfidence   = 1 // float
	asrRecFieldWords        = 2 // repeated
	asrRecFieldNormalized   = 3 // string
	aggrFieldRecognizedText = 2 // string
	aggrFieldIsFinal        = 3 // bool
)

// Номера полей TAliceResponseProto / TVoiceResponse / TResponse / TCard.
const (
	aliceRespFieldHeader        = 1 // TEventHeader (RequestId)
	aliceRespFieldVoiceResponse = 2 // TVoiceResponse
	aliceRespFieldResponse      = 3 // TResponse (Cards/Directives)
	voiceRespFieldOutputSpeech  = 1 // TOutputSpeech
	voiceRespFieldShouldListen  = 2 // bool
	outputSpeechFieldText       = 2 // string Text
	responseFieldCards          = 1 // repeated TCard
	cardFieldCardID             = 1 // string
	cardFieldTextCard           = 2 // TTextCard (oneof)
	textCardFieldText           = 1 // string Text
)

// Номера полей TDeferedAliceResponseProto.
const (
	deferredFieldBaseResponse     = 1 // TBaseResponse
	deferredFieldCancelResponse   = 2 // TCancelResponse
	deferredFieldResponsePartialN = 3 // uint32
	deferredFieldIsLast           = 4 // bool
	deferredFieldRequestID        = 6 // string
	baseRespFieldText             = 1 // string Text
	baseRespFieldCards            = 3 // repeated TCard
	baseRespFieldShouldListen     = 5 // bool
	baseRespFieldDirectives       = 8 // repeated TDirective (не декодируем в 12.1)
)

// Номера полей TTtsSpeak. ВНИМАНИЕ: поля StreamID у TTtsSpeak НЕТ —
// канал TTS-аudio передаётся через Header.StreamId того же события.
const (
	ttsSpeakFieldFormat           = 1 // string ("audio/opus", ...)
	ttsSpeakFieldLazyTtsStreaming = 2 // bool (ранее ошибочно читалось как streamID)
	ttsSpeakFieldSoundChunkType   = 6 // int32
	ttsSpeakFieldSubStreamID      = 7 // uint32
)

// TInputStartAck содержит только RequestStartTime (поле 1, uint64).
// Сопоставление с запросом — через Header.RefMessageId.
const inputStartAckFieldRequestStartTime = 1

// ── Исходящие поля клиента (TClientMessage.TEvent oneof, задача 12.2) ───────
const (
	ceventTextInput   = 2  // NAlice.TAliceRequestProto (текстовый запрос)
	ceventVoiceInput  = 3  // NAlice.TAliceRequestProto (голосовой запрос) — НЕ 2!
	ceventRequestStat = 28 // статистика — OpenQuasar НЕ отправляет (преждевременный RequestStat отменяет DeferredAliceResponse)
)

// TAliceRequestProto (VoiceInput/TextInput): Header=1, Application=2,
// Request=3 — подтверждено дескриптором; остальные поля ниже.
const (
	arpFieldHeader                  = 1  // TAliceRequestHeader{RequestId=1, PrevReqId=2, SequenceNumber=3}
	arpFieldApplication             = 2  // TClientInfoProto
	arpFieldRequest                 = 3  // TRequest
	arpFieldFirmware                = 13 // string
	arpFieldVoiceInputMessageId     = 14 // string (семантика не подтверждена — не заполняется)
	arpFieldEnableSpotterValidation = 15 // bool
	arpFieldSpotterPhrase           = 16 // string
	arpFieldLang                    = 18 // string
	arpFieldTopic                   = 19 // string
	arpFieldFormat                  = 22 // string

	// TRequest (поле 3 TAliceRequestProto):
	reqFieldEvent               = 1  // NAlice.TEvent{Type=1, Text=5}
	reqFieldAdditionalOptions   = 5  // TAdditionalOptions{OAuthToken=1}
	reqFieldVoiceSession        = 6  // bool
	reqFieldResetSession        = 7  // bool
	reqFieldActivationType      = 14 // string ("spotter" — наблюдение alice-emulator)
	reqFieldUniproxyOptions     = 17 // TUniproxyOptions — опущено (содержимое не подтверждено)
	reqFieldDeviceStateRaw      = 18 // bytes — опущено (схема состояния не подтверждена)
	reqFieldEnvironmentStateRaw = 19 // bytes — опущено (схема состояния не подтверждена)
)

// Параметры голосового аплинка OpenQuasar.
const (
	// DefaultVoiceFormat — ФАКТИЧЕСКИ отправляемый формат: сырой PCM
	// S16LE 16 кГц моно (выход CaptureTransform YASS). Штатная станция
	// отправляет Ogg/Opus — перевод аплинка на Opus отдельный
	// согласованный этап; НЕ объявляем Opus, пока шлём PCM.
	DefaultVoiceFormat   = "audio/x-pcm;bit=16;rate=16000"
	DefaultSpotterPhrase = "alisa"

	// DefaultEnableSpotterValidation — споттер OpenQuasar обнаруживает
	// слово активации локально; pre-roll 500 мс НЕ гарантирует полного
	// слова в аудио, поэтому требовать от облака акустической валидации
	// нельзя (иначе ASR может не завершиться). Отключено до живой
	// проверки на реальном облаке.
	DefaultEnableSpotterValidation = false
)

// ServerEventKind — тип декодированного события TServerMessage.
type ServerEventKind string

const (
	KindInputStartAck            ServerEventKind = "InputStartAck"
	KindAsrResult                ServerEventKind = "AsrResult"
	KindAliceResponse            ServerEventKind = "AliceResponse"
	KindDeferredAliceResponse    ServerEventKind = "DeferredAliceResponse"
	KindTtsSpeak                 ServerEventKind = "TtsSpeak"
	KindInvalidAuth              ServerEventKind = "InvalidAuth"
	KindSynchronizeStateResponse ServerEventKind = "SynchronizeStateResponse"
	KindGoAway                   ServerEventKind = "GoAway"
	KindPush                     ServerEventKind = "Push"
	KindStreamControl            ServerEventKind = "StreamControl"
	KindUnknown                  ServerEventKind = "Unknown"
)

// AsrResultPayload — результат распознавания (TAsrResult).
type AsrResultPayload struct {
	Text          string // финальный/агрегированный текст (пустой финал — валиден: endpoint)
	EndOfUtt      bool   // true — финальный результат
	ResponseCode  int32
	MessagesCount uint32
}

// DeferredInfo — часть отложенного ответа (TDeferedAliceResponseProto).
type DeferredInfo struct {
	Text       string // BaseResponse.Text этой части
	PartialNum uint32
	IsLast     bool
	RequestID  string
}

// ServerEvent — декодированное входящее сообщение TServerMessage.
type ServerEvent struct {
	Kind         ServerEventKind
	MessageID    string // Header.MessageId
	RefMessageID string // Header.RefMessageId (корреляция с запросом)
	StreamID     uint32 // Header.StreamId (канал)

	Text      string // текст ответа (AliceResponse/Deferred)
	TTSFormat string // формат TTS-канала из TTtsSpeak (например "audio/opus")
	ASR       *AsrResultPayload
	Deferred  *DeferredInfo

	// StreamControl — соседнее поле TServerMessage (не внутри Event).
	StreamControl *StreamControlPayload

	// UnknownField — номер неопознанного события в oneof (для диагностики
	// без логирования секретов; 0 если событие опознано).
	UnknownField uint32
}

// ParseServerMessage декодирует protobuf TServerMessage из AAPI-фрейма.
// Повреждённый protobuf — ошибка (без паник); неизвестные номера событий
// не прерывают разбор и помечаются в UnknownField.
func ParseServerMessage(payload []byte) (*ServerEvent, error) {
	if len(payload) == 0 {
		return nil, errors.New("uniproxy: empty TServerMessage payload")
	}
	root, err := ParseProtoFields(payload)
	if err != nil {
		return nil, fmt.Errorf("uniproxy: TServerMessage: %w", err)
	}

	ev := &ServerEvent{}
	for _, f := range root {
		switch {
		case f.Num == tsmFieldEvent && f.Wire == 2:
			if err := parseServerEvent(ev, f.Value); err != nil {
				return nil, err
			}
		case f.Num == tsmFieldStreamControl && f.Wire == 2:
			ev.StreamControl = parseStreamControl(f.Value)
		default:
			// Иные поля верхнего уровня (Timings=3, Streaming=4,
			// MessageGroup=5) в 12.1 не используются — не падаем.
		}
	}
	if ev.Kind == "" && ev.UnknownField == 0 && ev.StreamControl == nil {
		return nil, errors.New("uniproxy: TServerMessage without Event/StreamControl")
	}
	return ev, nil
}

// parseServerEvent разбирает TEvent: Header + одно из 25 событий oneof.
func parseServerEvent(ev *ServerEvent, data []byte) error {
	fields, err := ParseProtoFields(data)
	if err != nil {
		return fmt.Errorf("uniproxy: TEvent: %w", err)
	}
	for _, f := range fields {
		if f.Num == teventHeader && f.Wire == 2 {
			hdr, err := ParseProtoFields(f.Value)
			if err == nil {
				for _, h := range hdr {
					switch {
					case h.Num == hdrFieldMessageID && h.Wire == 2:
						ev.MessageID = string(h.Value)
					case h.Num == hdrFieldRefMessageID && h.Wire == 2:
						ev.RefMessageID = string(h.Value)
					case h.Num == hdrFieldStreamID && h.Wire == 0:
						ev.StreamID = uint32(h.Varint) // int64 → low 32 бит канала
					}
				}
				continue
			}
		}
		switch f.Num {
		case teventInputStartAck:
			ev.Kind = KindInputStartAck
		case teventInvalidAuth:
			ev.Kind = KindInvalidAuth
		case teventAsrResult:
			ev.Kind = KindAsrResult
			ev.ASR = parseAsrResult(f.Value)
		case teventAliceResponse:
			ev.Kind = KindAliceResponse
			ev.Text = parseAliceResponseText(f.Value)
		case teventDeferredAliceResponse:
			ev.Kind = KindDeferredAliceResponse
			ev.Deferred = parseDeferredResponse(f.Value)
			ev.Text = ev.Deferred.Text
		case teventTtsSpeak:
			ev.Kind = KindTtsSpeak
			// Канал аудио — Header.StreamId; Format — поле 1 (НЕ текст:
			// ранее поле 1 ошибочно подставлялось как текст ответа).
			if tts, err := ParseProtoFields(f.Value); err == nil {
				for _, tf := range tts {
					if tf.Num == ttsSpeakFieldFormat && tf.Wire == 2 {
						ev.TTSFormat = string(tf.Value)
					}
				}
			}
		case teventGoAway:
			ev.Kind = KindGoAway
		case teventPush:
			ev.Kind = KindPush
		case teventSynchronizeStateResponse:
			ev.Kind = KindSynchronizeStateResponse
		default:
			// Событие, не требующее действия (Ping, LogAck, SyncPush,
			// TtsTimings, ...) или неизвестное вовсе — молча не теряем:
			// Kind=Unknown + номер поля для диагностики.
			if ev.Kind == "" {
				ev.Kind = KindUnknown
				ev.UnknownField = f.Num
			}
		}
	}
	return nil
}

// knownEventNames — события дескриптора, для которых у нас нет обработчика
// (используются только в диагностике; номера подтверждены дескриптором).
var knownEventNames = map[uint32]string{
	teventSyncPush:                "SyncPush",
	teventEventException:          "EventException",
	teventLogAck:                  "LogAck",
	teventPing:                    "Ping",
	teventServerRequestReady:      "ServerRequestReady",
	teventSpotterValidation:       "SpotterValidation",
	teventTtsTimings:              "TtsTimings",
	teventAsrMusicResult:          "AsrMusicResult",
	teventDataProxyRequest:        "DataProxyRequest",
	teventFileUploadResponse:      "FileUploadResponse",
	teventSpeechControl:           "SpeechControl",
	teventServerSubscriptionState: "ServerSubscriptionState",
	teventRequestStatAck:          "RequestStatAck",
	teventAudioTranscriptionResp:  "AudioTranscriptionInputResponse",
	teventChunkAck:                "ChunkAck",
}

// eventNameFor возвращает имя события по номеру поля (для диагностики).
func eventNameFor(fieldNum uint32) string {
	if name, ok := knownEventNames[fieldNum]; ok {
		return name
	}
	return ""
}

// parseAsrResult разбирает TAsrResult: финальный текст из
// AggregatedRecognition.RecognizedText, при пустом — последний непустой
// Recognition[].Normalized (наблюдение alice-emulator: пустой финал
// означает endpoint, а не распознавание).
func parseAsrResult(data []byte) *AsrResultPayload {
	res := &AsrResultPayload{}
	fields, err := ParseProtoFields(data)
	if err != nil {
		return res // повреждённое вложение: пустой результат без паники
	}
	var lastNormalized string
	for _, f := range fields {
		switch {
		case f.Num == asrFieldResponseCode && f.Wire == 0:
			res.ResponseCode = int32(f.Varint)
		case f.Num == asrFieldMessagesCount && f.Wire == 0:
			res.MessagesCount = uint32(f.Varint)
		case f.Num == asrFieldEndOfUtt && f.Wire == 0:
			res.EndOfUtt = f.Varint != 0
		case f.Num == asrFieldRecognition && f.Wire == 2:
			rec, err := ParseProtoFields(f.Value)
			if err == nil {
				for _, rf := range rec {
					if rf.Num == asrRecFieldNormalized && rf.Wire == 2 && len(rf.Value) > 0 {
						lastNormalized = string(rf.Value)
					}
				}
			}
		case f.Num == asrFieldAggregatedRecognition && f.Wire == 2:
			aggr, err := ParseProtoFields(f.Value)
			if err == nil {
				for _, af := range aggr {
					if af.Num == aggrFieldRecognizedText && af.Wire == 2 {
						res.Text = string(af.Value)
					}
				}
			}
		}
	}
	if res.Text == "" {
		res.Text = lastNormalized
	}
	return res
}

// parseAliceResponseText разбирает TAliceResponseProto: текст из
// VoiceResponse.OutputSpeech.Text; при пустом — из первой текстовой
// карточки Response.Cards[].TextCard.Text. Сериализованная TCard НЕ
// подставляется как текст (ранее давало бинарный мусор).
func parseAliceResponseText(data []byte) string {
	fields, err := ParseProtoFields(data)
	if err != nil {
		return ""
	}
	text := ""
	for _, f := range fields {
		switch {
		case f.Num == aliceRespFieldVoiceResponse && f.Wire == 2:
			vr, err := ParseProtoFields(f.Value)
			if err == nil {
				for _, vf := range vr {
					if vf.Num == voiceRespFieldOutputSpeech && vf.Wire == 2 && text == "" {
						os, err := ParseProtoFields(vf.Value)
						if err == nil {
							for _, of := range os {
								if of.Num == outputSpeechFieldText && of.Wire == 2 {
									text = string(of.Value)
								}
							}
						}
					}
				}
			}
		case f.Num == aliceRespFieldResponse && f.Wire == 2 && text == "":
			resp, err := ParseProtoFields(f.Value)
			if err == nil {
				for _, rf := range resp {
					if rf.Num == responseFieldCards && rf.Wire == 2 && text == "" {
						text = parseCardText(rf.Value)
					}
				}
			}
		}
	}
	return text
}

// parseCardText извлекает TCard.TextCard.Text (вложенность Card → TextCard → Text).
func parseCardText(card []byte) string {
	fields, err := ParseProtoFields(card)
	if err != nil {
		return ""
	}
	for _, f := range fields {
		if f.Num == cardFieldTextCard && f.Wire == 2 {
			tc, err := ParseProtoFields(f.Value)
			if err == nil {
				for _, tf := range tc {
					if tf.Num == textCardFieldText && tf.Wire == 2 {
						return string(tf.Value)
					}
				}
			}
		}
	}
	return ""
}

// parseDeferredResponse разбирает TDeferedAliceResponseProto:
// BaseResponse{Text, ShouldListen}, ResponsePartialNum, IsLast, RequestId.
func parseDeferredResponse(data []byte) *DeferredInfo {
	info := &DeferredInfo{}
	fields, err := ParseProtoFields(data)
	if err != nil {
		return info
	}
	for _, f := range fields {
		switch {
		case f.Num == deferredFieldBaseResponse && f.Wire == 2:
			br, err := ParseProtoFields(f.Value)
			if err == nil {
				for _, bf := range br {
					if bf.Num == baseRespFieldText && bf.Wire == 2 {
						info.Text = string(bf.Value)
					}
				}
			}
		case f.Num == deferredFieldResponsePartialN && f.Wire == 0:
			info.PartialNum = uint32(f.Varint)
		case f.Num == deferredFieldIsLast && f.Wire == 0:
			info.IsLast = f.Varint != 0
		case f.Num == deferredFieldRequestID && f.Wire == 2:
			info.RequestID = string(f.Value)
		}
	}
	return info
}

// parseStreamControl разбирает TStreamControl (соседнее поле TServerMessage).
// Поддерживаемые действия — только подтверждённые дескриптором:
// Close (Reason из enum EReason) и SpotterEnd. LazyTTS фиксируется как
// нераспознанный код действия без выдумывания семантики.
func parseStreamControl(data []byte) *StreamControlPayload {
	sc := &StreamControlPayload{Kind: StreamControlKindUnknown}
	fields, err := ParseProtoFields(data)
	if err != nil {
		return sc
	}
	for _, f := range fields {
		switch {
		case f.Num == scFieldStreamID && f.Wire == 0:
			sc.StreamID = uint32(f.Varint)
		case f.Num == scFieldMessageID && f.Wire == 2:
			sc.MessageID = string(f.Value)
		case f.Num == scFieldClose && f.Wire == 2:
			sc.Kind = StreamControlKindClose
			if closeFields, err := ParseProtoFields(f.Value); err == nil {
				for _, cf := range closeFields {
					if cf.Num == 1 && cf.Wire == 0 { // TActionClose.Reason
						sc.Reason = int32(cf.Varint)
					}
				}
			}
		case f.Num == scFieldSpotterEnd && f.Wire == 2:
			sc.Kind = StreamControlKindSpotterEnd
		case f.Num == scFieldLazyTTS && f.Wire == 2:
			sc.Kind = StreamControlKindLazyTTS
		}
	}
	return sc
}
