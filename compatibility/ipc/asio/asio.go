// Package asio — кодек транспортного фрейминга ASIO IPC оригинального
// Yandex Quasar.
//
// Статус: CONFIRMED (фрейминг) по машинному коду токенизатора 0xa99dee
// (ELF SHA-256 b920dc8e…): заголовок — uint32 little-endian длина payload,
// лимит 0x00a00000 (10 МиБ), неполный кадр ожидает догрузки, callback получает
// (payload, length), следующий кадр начинается через length+4. Доказательства:
// docs/EVIDENCE_INDEX.md EV-0005, ANALYSIS/capstone_00a99dee.txt.
//
// ВНИМАНИЕ: внутренняя структура payload НЕ восстановлена (OQ-001). Этот
// пакет только режет/собирает кадры; он НЕ понимает прикладные сообщения
// Quasar и НЕ обеспечивает совместимость со штатным maind.
package asio

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// MaxPayload — лимит длины payload в токенизаторе оригинала (0x00a00000).
const MaxPayload = 0x00A00000

const headerSize = 4

var (
	ErrTooLarge   = fmt.Errorf("asio: payload exceeds %d bytes", MaxPayload)
	ErrNeedMore   = errors.New("asio: incomplete frame")
	ErrZeroLength = errors.New("asio: zero-length frame not confirmed as valid application message")
)

// Frame — один распознанный кадр (payload без заголовка).
type Frame struct {
	Payload []byte
	// Consumed — сколько байт входного буфера занимает кадр (4+len).
	Consumed int
}

// EncodeFrame строит кадр из payload: 4 байта LE длины + payload.
func EncodeFrame(payload []byte) ([]byte, error) {
	if len(payload) > MaxPayload {
		return nil, ErrTooLarge
	}
	out := make([]byte, headerSize+len(payload))
	binary.LittleEndian.PutUint32(out[:headerSize], uint32(len(payload)))
	copy(out[headerSize:], payload)
	return out, nil
}

// DecodeFrame разбирает первый кадр из buf. Если данных меньше полного кадра —
// ErrNeedMore (вызовите снова после догрузки). Поведение повторяет токенизатор
// 0xa99dee: header-LE-длина, лимит MaxPayload, отказ на превышении.
func DecodeFrame(buf []byte) (Frame, error) {
	if len(buf) < headerSize {
		return Frame{}, ErrNeedMore
	}
	length := binary.LittleEndian.Uint32(buf[:headerSize])
	if length > MaxPayload {
		return Frame{}, ErrTooLarge
	}
	total := headerSize + int(length)
	if len(buf) < total {
		return Frame{}, ErrNeedMore
	}
	return Frame{Payload: buf[headerSize:total], Consumed: total}, nil
}

// Tokenizer — потоковый разрезатель кадров для чтения из сокета чанками.
// Буферизирует хвост до полного кадра. Порядок применения соответствует
// циклу токенизатора: следующий кадр ищется со смещения consumed.
type Tokenizer struct {
	buf []byte
}

// Feed добавляет данные и возвращает все полные кадры по порядку.
func (t *Tokenizer) Feed(data []byte) ([]Frame, error) {
	t.buf = append(t.buf, data...)
	var out []Frame
	for {
		f, err := DecodeFrame(t.buf)
		if err != nil {
			if errors.Is(err, ErrNeedMore) {
				return out, nil
			}
			// Непоправимая ошибка (превышение лимита): сбрасываем буфер,
			// вызывающий решает — закрывать ли соединение.
			t.buf = t.buf[:0]
			return out, err
		}
		out = append(out, Frame{Payload: append([]byte{}, f.Payload...), Consumed: f.Consumed})
		if f.Consumed == len(t.buf) {
			t.buf = t.buf[:0]
		} else {
			t.buf = t.buf[f.Consumed:]
		}
	}
}

// Pending — байты, ожидающие полного кадра (диагностика/тесты).
func (t *Tokenizer) Pending() int { return len(t.buf) }
