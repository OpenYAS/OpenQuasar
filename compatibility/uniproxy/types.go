// Package uniproxy реализует сетевой и протокольный стек облака голосового
// ассистента Алиса (UniProxy WebSocket API: wss://uniproxy.alice.yandex.net/uni.ws).
package uniproxy

import (
	"context"
	"encoding/json"
)

// Default URLs and constants for UniProxy
const (
	DefaultUniProxyURL     = "wss://uniproxy.alice.yandex.net/uni.ws"
	DefaultUniProxyQuicURL = "uniproxy-quic.alice.yandex.net:8443/uni.ws"
	DefaultAPIKey          = "51ae06cc-5c8f-48dc-93ae-7214517679e6"
	DefaultSpeechkitVer    = "4.99.3"
)

// Header содержит метаданные маршрутизации события или директивы UniProxy.
type Header struct {
	Namespace    string `json:"namespace"`
	Name         string `json:"name"`
	MessageID    string `json:"messageId"`
	StreamID     uint32 `json:"streamId,omitempty"`
	RefMessageID string `json:"refMessageId,omitempty"`
}

// Event описывает исходящее событие клиента к UniProxy.
type Event struct {
	Header  Header `json:"header"`
	Payload any    `json:"payload"`
}

// EventEnvelope — JSON-конверт события в формате Alice API.
type EventEnvelope struct {
	Event Event `json:"event"`
}

// Directive описывает входящую инструкцию или ответ от бэкенда Алисы.
type Directive struct {
	Header  Header          `json:"header"`
	Payload json.RawMessage `json:"payload"`
	Type    string          `json:"type,omitempty"`
	Name    string          `json:"name,omitempty"`
}

// Kind StreamControlPayload — источник и тип управляющего сообщения.
// Значения соответствуют подтверждённым типам TStreamControl (дескриптор);
// "json" — legacy JSON-путь, "close"/"spotter_end"/"lazy_tts" — protobuf.
const (
	StreamControlKindJSON       = "json"
	StreamControlKindClose      = "close"
	StreamControlKindSpotterEnd = "spotter_end"
	StreamControlKindLazyTTS    = "lazy_tts"
	StreamControlKindUnknown    = "unknown"
)

// StreamControlPayload описывает директиву завершения или управления аудиопотоком от UniProxy.
// Для protobuf-путя (Kind != "json") Action не заполняется: семантика выражается
// Kind и Reason (enum TActionClose.EReason). Для legacy JSON Action сохраняет
// прежние значения (0 = EOS/закрытие потока, 2 = spotter end).
type StreamControlPayload struct {
	MessageID string `json:"messageId"`
	Action    int    `json:"action"`
	Reason    int32  `json:"reason"`
	StreamID  uint32 `json:"streamId"`
	Kind      string `json:"kind"`
}

// ServerMessageEnvelope — корневой JSON-ответ от UniProxy.
type ServerMessageEnvelope struct {
	Directive     *Directive            `json:"directive,omitempty"`
	Directives    []Directive           `json:"directives,omitempty"`
	StreamControl *StreamControlPayload `json:"streamcontrol,omitempty"`
}

// SpeakPayload описывает параметры воспроизведения ответа Алисы (TTS).
type SpeakPayload struct {
	Text     string `json:"text,omitempty"`
	StreamID uint32 `json:"streamId,omitempty"`
	Format   string `json:"format,omitempty"` // "audio/opus", "audio/x-pcm"
}

// SoundSetLevelPayload описывает директиву изменения громкости от Алисы.
type SoundSetLevelPayload struct {
	NewLevel        *int     `json:"new_level,omitempty"`
	NewPercentLevel *float64 `json:"new_percent_level,omitempty"`
}

// AliceResponse агрегирует результат текстового или голосового взаимодействия.
type AliceResponse struct {
	RefMessageID string
	connection   context.Context
	Text         string      `json:"text"`
	UserQuery    string      `json:"user_query,omitempty"`
	Directives   []Directive `json:"directives"`
	StreamID     uint32      `json:"stream_id,omitempty"`
	HasAudio     bool        `json:"has_audio"`
	// Deferred=true — ответ собран из DeferredAliceResponse (IsLast);
	// текст мог накапливаться из нескольких прогрессивных частей.
	Deferred bool `json:"deferred,omitempty"`
}

// ConnectionContext identifies the connection that delivered the response.
func (r AliceResponse) ConnectionContext() context.Context { return r.connection }
