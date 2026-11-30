package uniproxy

import (
	"encoding/binary"
	"errors"
)

var (
	// AapiMagic — префикс 4 байт (ASCII 'AAPI') для управляющих сообщений UniProxy.
	AapiMagic = [4]byte{'A', 'A', 'P', 'I'}

	ErrFrameTooShort = errors.New("uniproxy: binary frame too short (less than 4 bytes)")
)

// Frame представляет разобранный бинарный фрейм WebSocket.
type Frame struct {
	IsControl bool   // true — управляющее сообщение AAPI; false — бинарный аудио-чанк
	StreamID  uint32 // ID аудиопотока (только если IsControl == false)
	Payload   []byte // Полезная нагрузка (JSON/Protobuf для Control, сжатый/сырой звук для Audio)
}

// DecodeFrame разбирает сырые байты бинарного сообщения WebSocket.
func DecodeFrame(data []byte) (*Frame, error) {
	if len(data) < 4 {
		return nil, ErrFrameTooShort
	}

	if data[0] == AapiMagic[0] && data[1] == AapiMagic[1] && data[2] == AapiMagic[2] && data[3] == AapiMagic[3] {
		return &Frame{
			IsControl: true,
			Payload:   data[4:],
		}, nil
	}

	streamID := binary.BigEndian.Uint32(data[:4])
	return &Frame{
		IsControl: false,
		StreamID:  streamID,
		Payload:   data[4:],
	}, nil
}

// EncodeControlFrame оборачивает полезную нагрузку в AAPI-фрейм.
func EncodeControlFrame(payload []byte) []byte {
	out := make([]byte, 4+len(payload))
	copy(out[:4], AapiMagic[:])
	copy(out[4:], payload)
	return out
}

// EncodeAudioFrame упаковывает аудио-чанк с 4-байтным big-endian stream_id.
func EncodeAudioFrame(streamID uint32, audioChunk []byte) []byte {
	out := make([]byte, 4+len(audioChunk))
	binary.BigEndian.PutUint32(out[:4], streamID)
	copy(out[4:], audioChunk)
	return out
}
