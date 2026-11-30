package uniproxy

// Диагностические утилиты Ogg (задача 12.3): сборка страниц для тестов
// и разбор пакетов для диагностики. Не часть production-тракта
// (production только читает).

import "encoding/binary"

// MuxOggPage собирает валидную Ogg-страницу с одним пакетом (или частью
// пакета при lacing). Используется тестами и диагностикой.
func MuxOggPage(headerType byte, granule uint64, serial uint32, seq uint32, payload []byte) []byte {
	segTable := packetSegments(len(payload))
	page := make([]byte, 0, 27+len(segTable)+len(payload))
	page = append(page, 'O', 'g', 'g', 'S', 0, headerType)
	var g [8]byte
	binary.LittleEndian.PutUint64(g[:], granule)
	page = append(page, g[:]...)
	var s [4]byte
	binary.LittleEndian.PutUint32(s[:], serial)
	page = append(page, s[:]...)
	var q [4]byte
	binary.LittleEndian.PutUint32(q[:], seq)
	page = append(page, q[:]...)
	page = append(page, 0, 0, 0, 0) // CRC placeholder (22..25)
	page = append(page, byte(len(segTable)))
	page = append(page, segTable...)
	page = append(page, payload...)
	crc := uint32(0)
	for i, b := range page {
		if i >= 22 && i < 26 {
			b = 0
		}
		crc = (crc << 8) ^ oggCRCTable[byte(crc>>24)^b]
	}
	binary.LittleEndian.PutUint32(page[22:26], crc)
	return page
}

// ParseOggPackets разбирает полный Ogg-файл и возвращает все пакеты
// первого логического потока (диагностика/тесты).
func ParseOggPackets(data []byte) ([][]byte, error) {
	var packets [][]byte
	p := newOggPageReader()
	err := p.write(data, func(pg oggPage) error {
		for _, pkt := range pg.Packets {
			packets = append(packets, append([]byte(nil), pkt...))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return packets, nil
}

// packetSegments — lacing-таблица для пакета длиной n (сегменты по 255).
func packetSegments(n int) []byte {
	var seg []byte
	for n >= 255 {
		seg = append(seg, 255)
		n -= 255
	}
	return append(seg, byte(n))
}
