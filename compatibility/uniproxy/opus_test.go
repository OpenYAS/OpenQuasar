package uniproxy

// Тесты Ogg/Opus-тракта TTS (задача 12.3). Фикстура testdata/tiny.ogg —
// MIT-лицензия сообщества Pion (testdata/tiny.ogg.license): валидный
// Ogg/Opus 48 кГц mono. Муксер в тестах строит страницы с управляемой
// фрагментацией/CRC/sequence — для проверки парсера и повреждений.

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"testing"
)

// ── Тестовый Ogg-муксер ─────────────────────────────────────────────────────

// muxPage строит одну Ogg-страницу с заданными параметрами.
func muxPage(headerType byte, granule uint64, serial uint32, seq uint16, segTable []byte, payload []byte, crcOverride *uint32) []byte {
	page := make([]byte, 0, 27+len(segTable)+len(payload))
	page = append(page, 'O', 'g', 'g', 'S')
	page = append(page, 0)          // version
	page = append(page, headerType) // header type
	var g [8]byte
	binary.LittleEndian.PutUint64(g[:], granule)
	page = append(page, g[:]...)
	var s [4]byte
	binary.LittleEndian.PutUint32(s[:], serial)
	page = append(page, s[:]...)
	var q [4]byte
	binary.LittleEndian.PutUint32(q[:], uint32(seq))
	page = append(page, q[:]...)
	page = append(page, 0, 0, 0, 0) // CRC placeholder (байты 22..25)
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
	if crcOverride != nil {
		binary.LittleEndian.PutUint32(page[22:26], *crcOverride)
	}
	return page
}

// opusHeadPkt строит OpusHead (RFC 7845 §4.2).
func opusHeadPkt(channels int, preSkip int, inputRate int) []byte {
	h := make([]byte, 19)
	copy(h, "OpusHead")
	h[8] = 1 // version
	h[9] = byte(channels)
	binary.LittleEndian.PutUint16(h[10:12], uint16(preSkip))
	binary.LittleEndian.PutUint32(h[12:16], uint32(inputRate))
	binary.LittleEndian.PutUint16(h[16:18], 0) // output gain
	h[18] = 0                                  // mapping family
	return h
}

// tinyOggPackets разбирает фикстуру и возвращает (head, tags, audioPackets).
func tinyOggPackets(t *testing.T) (head []byte, tags []byte, audio [][]byte) {
	t.Helper()
	data, err := os.ReadFile("testdata/tiny.ogg")
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}
	p := newOggPageReader()
	var packets [][]byte
	err = p.write(data, func(pg oggPage) error {
		for _, pkt := range pg.Packets {
			packets = append(packets, append([]byte(nil), pkt...))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	if len(packets) < 3 {
		t.Fatalf("fixture has too few packets: %d", len(packets))
	}
	return packets[0], packets[1], packets[2:]
}

// ── Парсер Ogg ──────────────────────────────────────────────────────────────

// T1: корректный Ogg-файл (OpusHead + OpusTags + аудио) разбирается.
func TestOggParser_ValidFixture(t *testing.T) {
	head, tags, audio := tinyOggPackets(t)
	if string(head[:8]) != "OpusHead" {
		t.Fatalf("first packet not OpusHead: % x", head[:8])
	}
	if string(tags[:8]) != "OpusTags" {
		t.Fatalf("second packet not OpusTags: % x", tags[:8])
	}
	if len(audio) == 0 {
		t.Fatal("no audio packets in fixture")
	}
}

// T6: страница, разбитая между WS-кадрами произвольными кусками,
// собирается корректно.
func TestOggParser_FragmentedPage(t *testing.T) {
	head, _, audio := tinyOggPackets(t)
	page := muxPage(oggFlagBOS, 0, 1, 0, packetSegments(len(head)), head, nil)
	page2 := muxPage(0, 320, 1, 1, packetSegments(len(audio[0])), audio[0], nil)

	var pages []oggPage
	p := newOggPageReader()
	// Куски по 7 байт — страница гарантированно разрезана.
	all := append(append([]byte{}, page...), page2...)
	for len(all) > 0 {
		n := 7
		if n > len(all) {
			n = len(all)
		}
		if err := p.write(all[:n], func(pg oggPage) error {
			pgCopy := pg
			pgCopy.Packets = nil
			for _, pkt := range pg.Packets {
				pgCopy.Packets = append(pgCopy.Packets, append([]byte(nil), pkt...))
			}
			pages = append(pages, pgCopy)
			return nil
		}); err != nil {
			t.Fatalf("write: %v", err)
		}
		all = all[n:]
	}
	if len(pages) != 2 {
		t.Fatalf("expected 2 pages from fragmented input, got %d", len(pages))
	}
	if string(pages[0].Packets[0][:8]) != "OpusHead" {
		t.Fatalf("reassembled packet wrong: % x", pages[0].Packets[0][:8])
	}
}

// T7: несколько страниц в одном WS-кадре.
func TestOggParser_MultiplePagesInOneFrame(t *testing.T) {
	head, _, audio := tinyOggPackets(t)
	page1 := muxPage(oggFlagBOS, 0, 7, 0, packetSegments(len(head)), head, nil)
	page2 := muxPage(0, 320, 7, 1, packetSegments(len(audio[0])), audio[0], nil)
	page3 := muxPage(0, 640, 7, 2, packetSegments(len(audio[0])), audio[0], nil)
	combined := append(append(append([]byte{}, page1...), page2...), page3...)

	var count int
	p := newOggPageReader()
	if err := p.write(combined, func(oggPage) error { count++; return nil }); err != nil {
		t.Fatal(err)
	}
	if count != 3 {
		t.Fatalf("expected 3 pages from one frame, got %d", count)
	}
}

// T8: Opus-пакет, пересекающий границу страниц (lacing 255 + continuation).
func TestOggParser_PacketAcrossPages(t *testing.T) {
	// Пакет размером 300 байт: сегменты 255 + 45 — не помещается в одну
	// страницу целиком по тесту: первая страница несёт 255-сегмент
	// (пакет не завершён), вторая — 45 (завершение).
	bigPkt := make([]byte, 300)
	copy(bigPkt, "OpusTags")
	for i := 8; i < len(bigPkt); i++ {
		bigPkt[i] = byte(i)
	}
	// Страница 1: заголовочная страница с OpusHead + НАЧАЛО bigPkt (255).
	head := opusHeadPkt(1, 312, 48000)
	p1Payload := head
	p1Payload = append(p1Payload, bigPkt[:255]...)
	p1 := muxPage(oggFlagBOS, 0, 9, 0,
		append(packetSegments(len(head)), 255), p1Payload, nil)
	// Страница 2: продолжение bigPkt (45 байт, завершение пакета).
	p2 := muxPage(oggFlagContinued, 0, 9, 1, packetSegments(45), bigPkt[255:], nil)

	var packets [][]byte
	p := newOggPageReader()
	emit := func(pg oggPage) error {
		for _, pkt := range pg.Packets {
			packets = append(packets, pkt)
		}
		return nil
	}
	if err := p.write(p1, emit); err != nil {
		t.Fatal(err)
	}
	if err := p.write(p2, emit); err != nil {
		t.Fatal(err)
	}
	// Ожидаем OpusHead и большой пакет, собранный из двух страниц.
	if len(packets) != 2 {
		t.Fatalf("expected 2 packets (head + cross-page), got %d", len(packets))
	}
	if !bytes.Equal(packets[1], bigPkt) {
		t.Fatalf("cross-page packet mismatch: %d bytes", len(packets[1]))
	}
}

// T9/T10: повреждённый поток и неверный CRC — парсер пересинхронизируется.
func TestOggParser_CorruptionAndCRCResync(t *testing.T) {
	head, _, audio := tinyOggPackets(t)
	good1 := muxPage(oggFlagBOS, 0, 3, 0, packetSegments(len(head)), head, nil)
	badCRC := muxPage(0, 320, 3, 1, packetSegments(len(audio[0])), audio[0], nil)
	badCRCVal := uint32(0xDEADBEEF)
	binary.LittleEndian.PutUint32(badCRC[22:26], badCRCVal)
	good2 := muxPage(0, 640, 3, 2, packetSegments(len(audio[0])), audio[0], nil)

	stream := append(append(append([]byte{}, good1...), badCRC...), good2...)
	var pages int
	p := newOggPageReader()
	err := p.write(stream, func(oggPage) error { pages++; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if p.crcErrors != 1 {
		t.Fatalf("expected 1 CRC error, got %d", p.crcErrors)
	}
	// Хорошие страницы: BOS и good2 (badCRC пропущена с пересинхронизацией).
	if pages < 2 {
		t.Fatalf("valid pages not recovered after CRC error: %d", pages)
	}
	if p.resyncs == 0 {
		t.Fatal("no resync after CRC failure")
	}
}

// T11: разрыв sequence numbers фиксируется.
func TestOggParser_SequenceJump(t *testing.T) {
	head, _, audio := tinyOggPackets(t)
	p1 := muxPage(oggFlagBOS, 0, 4, 0, packetSegments(len(head)), head, nil)
	// seq 5 пропущена — сразу 6.
	p2 := muxPage(0, 640, 4, 6, packetSegments(len(audio[0])), audio[0], nil)
	p := newOggPageReader()
	emit := func(oggPage) error { return nil }
	if err := p.write(p1, emit); err != nil {
		t.Fatal(err)
	}
	if err := p.write(p2, emit); err != nil {
		t.Fatal(err)
	}
	if p.seqJumps == 0 {
		t.Fatal("sequence jump not detected")
	}
}

// T9b: мусор между страницами — пересинхронизация по магии.
func TestOggParser_ResyncOnGarbage(t *testing.T) {
	head, _, audio := tinyOggPackets(t)
	garbage := []byte{0x99, 0x00, 0xFF, 0xEE, 0x11}
	p1 := muxPage(oggFlagBOS, 0, 5, 0, packetSegments(len(head)), head, nil)
	p2 := muxPage(0, 320, 5, 1, packetSegments(len(audio[0])), audio[0], nil)
	stream := append(append(append([]byte{}, p1...), garbage...), p2...)
	var pages int
	p := newOggPageReader()
	if err := p.write(stream, func(oggPage) error { pages++; return nil }); err != nil {
		t.Fatal(err)
	}
	if pages != 2 {
		t.Fatalf("expected both pages recovered after garbage, got %d", pages)
	}
}

// Ограничение накопления: мусорный поток без страниц не растёт
// бесконечно (oggMaxPageSize) — парсер сбрасывает буфер и живёт.
func TestOggParser_PendingBound(t *testing.T) {
	p := newOggPageReader()
	big := make([]byte, oggMaxPageSize+64*1024) // мусор без "OggS"
	if err := p.write(big, func(oggPage) error { return nil }); err != nil {
		t.Fatalf("garbage must not error: %v", err)
	}
	if len(p.pending) > oggMaxPageSize {
		t.Fatalf("pending buffer unbounded: %d", len(p.pending))
	}
	if p.resyncs == 0 {
		t.Fatal("resync counter should track garbage")
	}
	// После мусора валидные страницы всё ещё разбираются.
	head, _, audio := tinyOggPackets(t)
	p1 := muxPage(oggFlagBOS, 0, 6, 0, packetSegments(len(head)), head, nil)
	if err := p.write(p1, func(oggPage) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if !p.gotBOS {
		t.Fatal("valid page after garbage not parsed")
	}
	_ = audio
}

// EOS-страница завершает разбор.
func TestOggParser_EOS(t *testing.T) {
	head, _, audio := tinyOggPackets(t)
	p1 := muxPage(oggFlagBOS, 0, 8, 0, packetSegments(len(head)), head, nil)
	p2 := muxPage(0, 320, 8, 1, packetSegments(len(audio[0])), audio[0], nil)
	p3 := muxPage(oggFlagEOS, 640, 8, 2, packetSegments(len(audio[0])), audio[0], nil)
	// После EOS идут байты-мусор — не должны выдавать страниц.
	stream := append(append(append(append([]byte{}, p1...), p2...), p3...), []byte("junkjunkjunk")...)

	var pages int
	var sawEOS bool
	p := newOggPageReader()
	err := p.write(stream, func(pg oggPage) error {
		pages++
		if pg.HeaderType&oggFlagEOS != 0 {
			sawEOS = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !sawEOS {
		t.Fatal("EOS page not delivered")
	}
	if pages != 3 {
		t.Fatalf("pages after EOS must not be emitted, got %d", pages)
	}
}

// Serial другой логической потоки игнорируется.
func TestOggParser_ForeignSerialIgnored(t *testing.T) {
	head, _, audio := tinyOggPackets(t)
	ours := muxPage(oggFlagBOS, 0, 100, 0, packetSegments(len(head)), head, nil)
	foreign := muxPage(0, 320, 200, 1, packetSegments(len(audio[0])), audio[0], nil)
	p := newOggPageReader()
	pages := 0
	emit := func(pg oggPage) error {
		if pg.Serial == 200 {
			t.Fatal("foreign serial page must not be emitted")
		}
		pages++
		return nil
	}
	if err := p.write(ours, emit); err != nil {
		t.Fatal(err)
	}
	if err := p.write(foreign, emit); err != nil {
		t.Fatal(err)
	}
	oursNext := muxPage(0, 960, 100, 1, packetSegments(len(audio[0])), audio[0], nil)
	if err := p.write(oursNext, emit); err != nil || pages != 2 || p.seqJumps != 0 {
		t.Fatalf("foreign page affected original stream: pages=%d jumps=%d err=%v", pages, p.seqJumps, err)
	}
}

// ── Декодер Opus ────────────────────────────────────────────────────────────

// T1d/T2/T3/T4: полный Ogg/Opus из фикстуры декодируется в S16 PCM:
// OpusHead распознан (pre-skip), OpusTags пропущен, mono.
func TestOpusTTSDecoder_FixtureDecode(t *testing.T) {
	data, err := os.ReadFile("testdata/tiny.ogg")
	if err != nil {
		t.Fatal(err)
	}
	var totalSamples int
	var chunks int
	dec, err := NewOpusTTSDecoder(func(pcm []int16) error {
		totalSamples += len(pcm)
		chunks++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := dec.Write(data); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if totalSamples == 0 {
		t.Fatal("no PCM decoded from fixture")
	}
	if chunks == 0 {
		t.Fatal("no PCM chunks")
	}
	if !dec.headSeen {
		t.Fatal("OpusHead not processed")
	}
	if dec.preSkip < 0 {
		t.Fatalf("preSkip invalid: %d", dec.preSkip)
	}
	if dec.channels != 1 {
		t.Fatalf("fixture channels = %d, want mono", dec.channels)
	}
	decoded, bad, _, _, _ := dec.Stats()
	if decoded == 0 {
		t.Fatal("no packets decoded")
	}
	if bad != 0 {
		t.Fatalf("unexpected bad packets on valid fixture: %d", bad)
	}
}

// T12: некорректный Opus-пакет пропускается без падения потока.
func TestOpusTTSDecoder_BadPacketSkipped(t *testing.T) {
	var total int
	dec, err := NewOpusTTSDecoder(func(pcm []int16) error {
		total += len(pcm)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	headPkt := opusHeadPkt(1, 0, 48000)
	// OpusHead — обязательно BOS-страницей (иначе парсер ждёт BOS).
	if err := dec.Write(muxPage(oggFlagBOS, 0, 77, 0, packetSegments(len(headPkt)), headPkt, nil)); err != nil {
		t.Fatal(err)
	}
	// Несколько «мусорных» пакетов: часть может оказаться валидной для
	// декодера (CELT-конфигурации), часть — отклонена; НИ ОДИН не роняет
	// поток и не паникует.
	for i, garbage := range [][]byte{
		{0x03, 0x00},                         // code 3, 0 фреймов (некорректно)
		{0x1F, 0x41, 0x00, 0x99, 0xFF, 0x00}, // произвольный CELT
		{0x78, 0x56, 0x34, 0x12},
	} {
		page := muxPage(0, 320, 77, uint16(i+1), packetSegments(len(garbage)), garbage, nil)
		if err := dec.Write(page); err != nil {
			t.Fatalf("garbage packet broke the stream: %v", err)
		}
	}
	// Валидный пакет после мусора продолжает декодироваться (та же сессия).
	_, _, audio := tinyOggPackets(t)
	page := muxPage(0, 320, 77, 4, packetSegments(len(audio[0])), audio[0], nil)
	if err := dec.Write(page); err != nil {
		t.Fatal(err)
	}
	if total == 0 {
		t.Fatal("valid packet after garbage did not decode")
	}
	decoded, _, _, _, _ := dec.Stats()
	if decoded == 0 {
		t.Fatal("no packets decoded in session")
	}
}

// T16: pre-skip — первые preSkip сэмплов (приведённые к 16 кГц) отбрасываются.
func TestOpusTTSDecoder_PreSkip(t *testing.T) {
	const preSkip48k = 312
	// Фикстура имеет preSkip=312 (@48кГц) → 312/3 = 104 сэмпла @16кГц.
	var total int
	dec, err := NewOpusTTSDecoder(func(pcm []int16) error { total += len(pcm); return nil })
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("testdata/tiny.ogg")
	if err != nil {
		t.Fatal(err)
	}
	if err := dec.Write(data); err != nil {
		t.Fatal(err)
	}
	if dec.dropped != preSkip48k/3 {
		t.Fatalf("pre-skip dropped %d samples, want %d", dec.dropped, preSkip48k/3)
	}
	_ = total
}

// T14: конец потока без EOS — данные до конца всё равно декодируются.
func TestOpusTTSDecoder_NoEOSStillDecodes(t *testing.T) {
	head, _, audio := tinyOggPackets(t)
	p1 := muxPage(oggFlagBOS, 0, 11, 0, packetSegments(len(head)), head, nil)
	p2 := muxPage(0, 320, 11, 1, packetSegments(len(audio[0])), audio[0], nil)
	var total int
	dec, err := NewOpusTTSDecoder(func(pcm []int16) error { total += len(pcm); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := dec.Write(append(append([]byte{}, p1...), p2...)); err != nil {
		t.Fatal(err)
	}
	if dec.IsEOS() {
		t.Fatal("EOS must not be set without EOS page")
	}
	if total == 0 {
		t.Fatal("no PCM without EOS page")
	}
}

// T5: stereo-поток — декодер отвергает как неподтверждённый формат TTS.
func TestOpusTTSDecoder_StereoRejected(t *testing.T) {
	stereoHead := opusHeadPkt(2, 312, 48000)
	dec, err := NewOpusTTSDecoder(func(pcm []int16) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	err = dec.Write(muxPage(oggFlagBOS, 0, 12, 0, packetSegments(len(stereoHead)), stereoHead, nil))
	if err == nil {
		t.Fatal("stereo OpusHead must be rejected (unconfirmed TTS format)")
	}
	if !errors.Is(err, errOpusUnsupported) {
		t.Fatalf("unexpected error: %v", err)
	}
}

// T13: прерванный поток — Write после EOS безопасен, повторный reset.
func TestOpusTTSDecoder_AbortedStream(t *testing.T) {
	dec, err := NewOpusTTSDecoder(func(pcm []int16) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := dec.Write([]byte{0x01, 0x02, 0x03}); err != nil {
		t.Fatal(err)
	}
	dec.MarkEOS()
	if !dec.IsEOS() {
		t.Fatal("EOS not marked")
	}
	// Повторная запись после EOS — без паник.
	if err := dec.Write([]byte{0x04, 0x05}); err != nil {
		t.Fatal(err)
	}
	if len(dec.pages.pending) != 3 {
		t.Fatalf("data after EOS changed the parser buffer")
	}
}

func TestOggParser_WideSequenceGapDiscardsOnlyOrphan(t *testing.T) {
	p := newOggPageReader()
	head, _, _ := tinyOggPackets(t)
	fragment := muxPage(0, ^uint64(0), 9, 1, []byte{255}, make([]byte, 255), nil)
	next := muxPage(oggFlagContinued, 960, 9, 2, []byte{1, 2}, []byte{9, 7, 8}, nil)
	binary.LittleEndian.PutUint32(next[18:22], 0x10002)
	clear(next[22:26])
	var crc uint32
	for _, b := range next {
		crc = (crc << 8) ^ oggCRCTable[byte(crc>>24)^b]
	}
	binary.LittleEndian.PutUint32(next[22:26], crc)
	var pages []oggPage
	for _, data := range [][]byte{MuxOggPage(oggFlagBOS, 0, 9, 0, head), fragment, next} {
		if err := p.write(data, func(pg oggPage) error {
			pages = append(pages, pg)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	recovered := pages[len(pages)-1]
	if p.seqJumps != 1 || recovered.Sequence != 0x10002 || len(recovered.Packets) != 1 ||
		!bytes.Equal(recovered.Packets[0], []byte{7, 8}) {
		t.Fatalf("bad continuation recovery: jumps=%d seq=%x packets=%v", p.seqJumps, recovered.Sequence, recovered.Packets)
	}
}

func TestOggParser_LargeBatchPreservesPartialPage(t *testing.T) {
	p := newOggPageReader()
	head, _, _ := tinyOggPackets(t)
	first := MuxOggPage(oggFlagBOS, 0, 73, 0, head)
	payload := bytes.Repeat([]byte{0x71}, 60000)
	const pageCount = 4
	data := append([]byte(nil), first[13:]...)
	for seq := uint32(1); seq <= pageCount; seq++ {
		data = append(data, MuxOggPage(0, uint64(seq)*960, 73, seq, payload)...)
	}
	count := 0
	emit := func(page oggPage) error {
		if page.Sequence > 0 && (len(page.Packets) != 1 || !bytes.Equal(page.Packets[0], payload)) {
			t.Fatalf("packet changed on page %d", page.Sequence)
		}
		count++
		return nil
	}
	if err := p.write(first[:13], emit); err != nil {
		t.Fatal(err)
	}
	if err := p.write(data, emit); err != nil || count != pageCount+1 || cap(p.pending) > oggMaxPageSize {
		t.Fatalf("pages=%d pending capacity=%d err=%v", count, cap(p.pending), err)
	}
}

func TestOggParser_OrphanContinuationWithConsecutiveSequence(t *testing.T) {
	p := newOggPageReader()
	head, _, _ := tinyOggPackets(t)
	page := muxPage(oggFlagContinued, 960, 30, 1, []byte{1, 2}, []byte{9, 7, 8}, nil)
	data := append(MuxOggPage(oggFlagBOS, 0, 30, 0, head), page...)
	var recovered [][]byte
	if err := p.write(data, func(page oggPage) error {
		if page.Sequence == 1 {
			recovered = page.Packets
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if p.seqJumps != 1 || len(recovered) != 1 || !bytes.Equal(recovered[0], []byte{7, 8}) {
		t.Fatalf("orphan continuation: gaps=%d recovered=%v", p.seqJumps, recovered)
	}
}
