package uniproxy

// Инкрементальный парсер Ogg-страниц для потокового TTS (задача 12.3).
//
// Один WebSocket-кадр НЕ обязан содержать целую Ogg-страницу: страницы
// приходят произвольными кусками, страницы могут содержать несколько
// логических пакетов, а пакет может пересекать границу страниц
// (lacing-сегменты 255 = продолжение пакета). Парсер собирает страницы
// из произвольных кусков, ограничивает размер страницы/пакета, проверяет
// CRC и пересинхронизируется по магии "OggS" после повреждений.

import (
	"encoding/binary"
	"errors"
)

const (
	oggMagic         = "OggS"
	oggHeaderSize    = 27
	oggMaxPageSize   = oggHeaderSize + 255 + 255*255
	oggMaxPacketSize = 80 * 1024 // защита от неограниченных пакетов
)

var (
	errOggBadCRC   = errors.New("ogg: page CRC mismatch")
	errOggTooLarge = errors.New("ogg: page/packet exceeds size limit")
	errOggVersion  = errors.New("ogg: unsupported stream structure version")
)

// OggPageFlags — биты headerType (RFC 3533).
const (
	oggFlagContinued = 0x01 // страница продолжает пакет с прошлой страницы
	oggFlagBOS       = 0x02 // первая страница логического потока
	oggFlagEOS       = 0x04 // последняя страница
)

// oggPage — разобранная страница (payload в виде полных пакетов).
type oggPage struct {
	HeaderType byte
	Granule    uint64
	Serial     uint32
	Sequence   uint32
	Packets    [][]byte // пакет может состоять из нескольких lacing-сегментов
	Continued  bool     // первый пакет продолжает пакет прошлой страницы
}

// oggPageReader — конечный автомат разбора байтового потока в страницы.
// Привязывается к serial первой BOS-страницы; страницы другого serial
// игнорируются (мультиплексированные потоки не наблюдаются в UniProxy,
// но защищаемся). После повреждений пересинхронизируется по "OggS".
type oggPageReader struct {
	pending    []byte // незавершённые байты между страницами (bounded)
	serial     uint32
	gotBOS     bool
	nextSeq    uint32
	eos        bool
	contPacket []byte // незавершённый пакет с предыдущей страницы
	pagesOK    int
	resyncs    int
	crcErrors  int
	seqJumps   int
}

func newOggPageReader() *oggPageReader {
	return &oggPageReader{}
}

// write buffers at most one maximum-sized page, regardless of transport batching.
func (p *oggPageReader) write(chunk []byte, emit func(oggPage) error) error {
	for len(chunk) > 0 && !p.eos {
		if p.pending == nil {
			p.pending = make([]byte, 0, oggMaxPageSize)
		}
		n := min(len(chunk), oggMaxPageSize-len(p.pending))
		p.pending = append(p.pending, chunk[:n]...)
		chunk = chunk[n:]
		buffer := p.pending[:0]
		err := p.parseAvailable(emit)
		// Preserve a partial page without retaining earlier pages or growing
		// the backing store on subsequent writes.
		p.pending = buffer[:copy(buffer[:cap(buffer)], p.pending)]
		if err != nil {
			return err
		}
	}
	return nil
}

func (p *oggPageReader) parseAvailable(emit func(oggPage) error) error {
	for {
		// Пересинхронизация: пропускаем байты до "OggS".
		for len(p.pending) >= 4 && string(p.pending[:4]) != oggMagic {
			p.pending = p.pending[1:]
			p.resyncs++
		}
		if len(p.pending) < oggHeaderSize {
			return nil // ждём заголовок
		}
		if string(p.pending[:4]) != oggMagic {
			return nil
		}
		segCount := int(p.pending[26])
		// Ждём полный заголовок + lacing-таблицу до подсчёта payload.
		if len(p.pending) < oggHeaderSize+segCount {
			return nil
		}
		payloadLen := 0
		for i := 0; i < segCount; i++ {
			payloadLen += int(p.pending[oggHeaderSize+i])
		}
		total := oggHeaderSize + segCount + payloadLen
		if len(p.pending) < total {
			return nil // ждём остаток страницы (фрагментация между WS-кадрами)
		}

		pageBytes := p.pending[:total]
		if err := verifyOggCRC(pageBytes); err != nil {
			p.crcErrors++
			// Порченая страница: пропускаем ТЕЛЕГИРОВАННЫЙ заголовок и
			// пересинхронизируемся; незавершённый пакет сбрасываем.
			p.contPacket = nil
			p.pending = p.pending[4:] // с "OggS" на 4 байта — дальше resync
			continue
		}
		page, err := p.takePage(pageBytes)
		if err != nil {
			return err
		}
		p.pending = p.pending[total:]
		if page != nil {
			p.pagesOK++
			if err := emit(*page); err != nil {
				return err
			}
			if page.HeaderType&oggFlagEOS != 0 {
				p.eos = true
				p.pending = p.pending[:0]
				return nil
			}
		}
	}
}

// takePage разбирает (уже CRC-проверенные) байты страницы в oggPage,
// восстанавливая пакеты через lacing и продолжения.
func (p *oggPageReader) takePage(pageBytes []byte) (*oggPage, error) {
	ver := pageBytes[4]
	if ver != 0 {
		return nil, errOggVersion
	}
	headerType := pageBytes[5]
	granule := binary.LittleEndian.Uint64(pageBytes[6:14])
	serial := binary.LittleEndian.Uint32(pageBytes[14:18])
	seq := binary.LittleEndian.Uint32(pageBytes[18:22])
	segCount := int(pageBytes[26])
	segTable := pageBytes[oggHeaderSize : oggHeaderSize+segCount]
	payload := pageBytes[oggHeaderSize+segCount:]

	// Привязка к потоку: первый BOS определяет serial.
	if !p.gotBOS {
		if headerType&oggFlagBOS == 0 {
			// Страница до BOS — не наш поток (или начало посреди потока):
			// игнорируем, ждём BOS.
			return nil, nil
		}
		p.gotBOS = true
		p.serial = serial
		p.nextSeq = seq
	}
	if serial != p.serial {
		return nil, nil
	}
	continued := headerType&oggFlagContinued != 0
	if seq != p.nextSeq || continued != (len(p.contPacket) != 0) {
		p.seqJumps++
		p.contPacket = nil
	}
	p.nextSeq = seq + 1
	cur := p.contPacket
	p.contPacket = nil
	skip := continued && len(cur) == 0
	var packets [][]byte
	for _, segment := range segTable {
		n := int(segment)
		data := payload[:n]
		payload = payload[n:]
		if skip {
			skip = n == 255
			continue
		}
		if len(cur)+n > oggMaxPacketSize {
			return nil, errOggTooLarge
		}
		cur = append(cur, data...)
		if n < 255 {
			packets = append(packets, cur)
			cur = nil
		}
	}
	p.contPacket = cur

	return &oggPage{
		HeaderType: headerType,
		Granule:    granule,
		Serial:     serial,
		Sequence:   seq,
		Packets:    packets,
		Continued:  headerType&oggFlagContinued != 0,
	}, nil
}

// oggCRCTable — таблица CRC-32 Ogg (полином 0x04c11db7, без отражения,
// init 0, без финального XOR — RFC 3533 §6).
var oggCRCTable [256]uint32

func init() {
	for i := 0; i < 256; i++ {
		r := uint32(i) << 24
		for j := 0; j < 8; j++ {
			if r&0x80000000 != 0 {
				r = (r << 1) ^ 0x04c11db7
			} else {
				r <<= 1
			}
		}
		oggCRCTable[i] = r
	}
}

// verifyOggCRC проверяет CRC страницы (поля CRC в байтах 22..25).
func verifyOggCRC(page []byte) error {
	stored := binary.LittleEndian.Uint32(page[22:26])
	crc := uint32(0)
	for i, b := range page {
		if i >= 22 && i < 26 {
			b = 0 // поле CRC при расчёте считается нулевым
		}
		crc = (crc << 8) ^ oggCRCTable[byte(crc>>24)^b]
	}
	if crc != stored {
		return errOggBadCRC
	}
	return nil
}
