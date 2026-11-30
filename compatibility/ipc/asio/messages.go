package asio

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// Константы типов сообщений QuasarMessage.Type (enum в теге 253, схема quasar_proto.proto).
const (
	TypeUnspecified       uint32 = 0
	TypeAliceState        uint32 = 3
	TypeWifiConnect       uint32 = 6
	TypeMetricaMessage    uint32 = 24
	TypeRemoteAudioSource uint32 = 257
)

// QuasarMessage — подтверждённый конверт сообщений оригинального Quasar (EV-0006, EV-0027).
// Все неизвестные поля сохраняются в UnknownFields без потерь (clean-room).
type QuasarMessage struct {
	RequestID           string            `json:"request_id,omitempty"`           // Поле 1 (string / len-delim)
	MessageType         uint32            `json:"message_type,omitempty"`         // Поле 1 (legacy varint)
	GlagolClusterSign   []byte            `json:"glagol_cluster_sign,omitempty"`  // Поле 182 (len-delim)
	ConfigEvents        []byte            `json:"config_events,omitempty"`        // Поле 236 (len-delim)
	ConfigSubscriptions []byte            `json:"config_subscriptions,omitempty"` // Поле 237 (len-delim)
	Payload             []byte            `json:"payload,omitempty"`              // Поле 252 (сырой Protobuf payload)
	IPAddress           string            `json:"ip_address,omitempty"`           // Поле 252 (распарсенный IP, observed EV-0017)
	Type                uint32            `json:"type,omitempty"`                 // Поле 253 (enum QuasarMessage.Type)
	StateCode           uint64            `json:"state_code,omitempty"`           // Поле 253 (alias для совместимости)
	UnknownFields       map[uint32][]byte `json:"unknown_fields,omitempty"`
}

// NewQuasarMessage создаёт сообщение с инициализированной картой неизвестных полей.
func NewQuasarMessage() *QuasarMessage {
	return &QuasarMessage{
		UnknownFields: make(map[uint32][]byte),
	}
}

// Marshal сериализует QuasarMessage в стандартный формат Protobuf wire.
func (m *QuasarMessage) Marshal() ([]byte, error) {
	var buf []byte

	// Поле 1: RequestID (string / len-delim) или MessageType (varint)
	if m.RequestID != "" {
		buf = appendBytesField(buf, 1, []byte(m.RequestID))
	} else if m.MessageType != 0 {
		buf = appendVarintField(buf, 1, uint64(m.MessageType))
	}

	// Поле 182: GlagolClusterSign (bytes)
	if len(m.GlagolClusterSign) > 0 {
		buf = appendBytesField(buf, 182, m.GlagolClusterSign)
	}

	// Поле 236: ConfigEvents (bytes)
	if len(m.ConfigEvents) > 0 {
		buf = appendBytesField(buf, 236, m.ConfigEvents)
	}

	// Поле 237: ConfigSubscriptions (bytes)
	if len(m.ConfigSubscriptions) > 0 {
		buf = appendBytesField(buf, 237, m.ConfigSubscriptions)
	}

	// Поле 252: Payload (bytes) или IPAddress (вложенное сообщение с полем 8, observed EV-0017)
	if len(m.Payload) > 0 {
		buf = appendBytesField(buf, 252, m.Payload)
	} else if m.IPAddress != "" {
		inner := appendBytesField(nil, 8, []byte(m.IPAddress))
		buf = appendBytesField(buf, 252, inner)
	}

	// Поле 253: Type / StateCode (varint)
	if m.Type != 0 {
		buf = appendVarintField(buf, 253, uint64(m.Type))
	} else if m.StateCode != 0 {
		buf = appendVarintField(buf, 253, m.StateCode)
	}

	// Неизвестные поля (UnknownFields preservation)
	for tag, val := range m.UnknownFields {
		buf = append(buf, val...)
		_ = tag
	}

	return buf, nil
}

// Unmarshal разбирает байты Protobuf в структуру QuasarMessage.
func Unmarshal(data []byte) (*QuasarMessage, error) {
	m := NewQuasarMessage()
	idx := 0

	for idx < len(data) {
		startIdx := idx
		tag, n := binary.Uvarint(data[idx:])
		if n <= 0 {
			return nil, errors.New("asio: invalid varint tag")
		}
		idx += n

		fieldNum := uint32(tag >> 3)
		wireType := tag & 0x7

		switch wireType {
		case 0: // Varint
			val, n := binary.Uvarint(data[idx:])
			if n <= 0 {
				return nil, errors.New("asio: truncated varint")
			}
			idx += n
			switch fieldNum {
			case 1:
				m.MessageType = uint32(val)
			case 253:
				m.StateCode = val
				m.Type = uint32(val)
			default:
				m.UnknownFields[fieldNum] = append(m.UnknownFields[fieldNum], data[startIdx:idx]...)
			}

		case 1: // Fixed64
			if idx+8 > len(data) {
				return nil, errors.New("asio: truncated fixed64")
			}
			idx += 8
			m.UnknownFields[fieldNum] = append(m.UnknownFields[fieldNum], data[startIdx:idx]...)

		case 2: // Length-delimited
			l, n := binary.Uvarint(data[idx:])
			if n <= 0 {
				return nil, errors.New("asio: invalid length")
			}
			idx += n
			if l > uint64(len(data)-idx) {
				return nil, errors.New("asio: truncated length-delimited payload")
			}
			contentLen := int(l)
			content := data[idx : idx+contentLen]
			idx += contentLen

			switch fieldNum {
			case 1:
				m.RequestID = string(content)
			case 182:
				m.GlagolClusterSign = append([]byte{}, content...)
			case 236:
				m.ConfigEvents = append([]byte{}, content...)
			case 237:
				m.ConfigSubscriptions = append([]byte{}, content...)
			case 252:
				m.Payload = append([]byte{}, content...)
				// Поле 252 также может содержать IP-адрес (вложенное поле 8 = 0x42, observed EV-0017)
				if len(content) >= 2 && content[0] == 0x42 {
					subLen := int(content[1])
					if subLen >= 0 && len(content) >= 2+subLen {
						m.IPAddress = string(content[2 : 2+subLen])
					} else {
						m.IPAddress = string(content)
					}
				} else {
					m.IPAddress = string(content)
				}
			default:
				m.UnknownFields[fieldNum] = append(m.UnknownFields[fieldNum], data[startIdx:idx]...)
			}

		case 5: // Fixed32
			if idx+4 > len(data) {
				return nil, errors.New("asio: truncated fixed32")
			}
			idx += 4
			m.UnknownFields[fieldNum] = append(m.UnknownFields[fieldNum], data[startIdx:idx]...)

		default:
			return nil, fmt.Errorf("asio: unsupported wire type %d for field %d", wireType, fieldNum)
		}
	}

	return m, nil
}

func appendVarintField(buf []byte, fieldNum uint32, val uint64) []byte {
	tag := (uint64(fieldNum) << 3) | 0
	buf = binary.AppendUvarint(buf, tag)
	return binary.AppendUvarint(buf, val)
}

func appendBytesField(buf []byte, fieldNum uint32, data []byte) []byte {
	tag := (uint64(fieldNum) << 3) | 2
	buf = binary.AppendUvarint(buf, tag)
	buf = binary.AppendUvarint(buf, uint64(len(data)))
	return append(buf, data...)
}
