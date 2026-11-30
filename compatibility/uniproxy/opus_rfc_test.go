package uniproxy

// Тесты RFC 7845-точности декодера (задача 12.3.1 §3): pre-skip, end-trim
// по granule, output gain. Известная длительность → точное число сэмплов.

import (
	"bytes"
	"encoding/binary"
	"math"
	"testing"
)

// muxEOSPage — EOS-страница с granule.
func muxEOSPage(granule uint64, serial uint32, seq uint16, payload []byte) []byte {
	return muxPage(oggFlagEOS, granule, serial, seq, packetSegments(len(payload)), payload, nil)
}

// decodeOgg — полный прогон потока через декодер, возвращает все PCM-сэмплы.
func decodeOgg(t *testing.T, stream []byte) []int16 {
	t.Helper()
	dec, err := NewOpusTTSDecoder(func([]int16) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	var out []int16
	// Собираем PCM через повторный разбор: колбэк декодера копирует в out.
	dec2, err := NewOpusTTSDecoder(func(pcm []int16) error {
		out = append(out, pcm...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = dec
	if err := dec2.Write(stream); err != nil {
		t.Fatal(err)
	}
	return out
}

// T-endtrim-exact: N аудиопакетов, granule по RFC 7845 = весь декодированный
// объём @48 кГц (pre-skip входит в декодированный вывод первого пакета);
// играемые сэмплы = (granule − PreSkip)/3 @16 кГц — точное число.
func TestOpusTTSDecoder_EndTrimExactDuration(t *testing.T) {
	_, _, audio := tinyOggPackets(t)
	const nPackets = 10
	pkt := audio[0] // 20 мс → 320 сэмплов @16 кГц (960 @48 кГц)

	head := opusHeadPkt(1, 312, 48000)
	var stream []byte
	stream = append(stream, muxPage(oggFlagBOS, 0, 21, 0, packetSegments(len(head)), head, nil)...)
	// granule = весь декодированный объём: N×960 @48 кГц.
	granule := uint64(nPackets * 960)
	for i := 0; i < nPackets; i++ {
		stream = append(stream, muxPage(0, uint64(960*(i+1)), 21, uint16(i+1), packetSegments(len(pkt)), pkt, nil)...)
	}
	stream = append(stream, muxEOSPage(granule, 21, uint16(nPackets+1), pkt)...)

	pcm := decodeOgg(t, stream)
	// Играемые = decoded − preskip: (N×960 − 312)/3 = N×320 − 104.
	want := nPackets*320 - 104
	if len(pcm) != want {
		t.Fatalf("exact duration: got %d samples, want %d (end-trim/pre-skip mismatch)", len(pcm), want)
	}
}

// T-endtrim-short: granule короче декодированных данных — излишек последнего
// пакета обрезается (end trimming по RFC 7845 §4.1).
func TestOpusTTSDecoder_EndTrimShortGranule(t *testing.T) {
	_, _, audio := tinyOggPackets(t)
	const playedPackets = 5 // granule заявляет только 5×20 мс
	pkt := audio[0]

	head := opusHeadPkt(1, 312, 48000)
	var stream []byte
	stream = append(stream, muxPage(oggFlagBOS, 0, 22, 0, packetSegments(len(head)), head, nil)...)
	for i := 0; i < playedPackets; i++ {
		stream = append(stream, muxPage(0, uint64(960*(i+1)), 22, uint16(i+1), packetSegments(len(pkt)), pkt, nil)...)
	}
	// EOS-страница несёт ЛИШНИЙ пакет (декодер выдаст больше, чем granule):
	// granule = 5×960 @48к → playable = (4800−312)/3 = 1496 @16к —
	// излишек шестого пакета обрезается end-trim'ом.
	stream = append(stream, muxEOSPage(uint64(playedPackets*960), 22, uint16(playedPackets+1), pkt)...)

	pcm := decodeOgg(t, stream)
	want := playedPackets*320 - 104
	if len(pcm) != want {
		t.Fatalf("end trimming: got %d samples, want exactly %d", len(pcm), want)
	}
}

// T-gain: Output Gain +256 (1 дБ) усиливает PCM ×1.122 с ограничением;
// gain=0 — побайтовое совпадение с baseline.
func TestOpusTTSDecoder_OutputGain(t *testing.T) {
	_, _, audio := tinyOggPackets(t)
	pkt := audio[0]

	build := func(gain int) []int16 {
		head := opusHeadPkt(1, 0, 48000)
		binary.LittleEndian.PutUint16(head[16:18], uint16(int16(gain)))
		var stream []byte
		stream = append(stream, muxPage(oggFlagBOS, 0, 23, 0, packetSegments(len(head)), head, nil)...)
		stream = append(stream, muxPage(oggFlagEOS, 960, 23, 1, packetSegments(len(pkt)), pkt, nil)...)
		return decodeOgg(t, stream)
	}

	base := build(0)
	gained := build(256) // +1 дБ

	if len(base) == 0 || len(base) != len(gained) {
		t.Fatalf("decode mismatch: base=%d gained=%d", len(base), len(gained))
	}
	// Ожидание: та же формула, что в проде — pow(10, gain/5120); 256 ед. = 1 дБ.
	factor := math.Pow(10, 256.0/5120.0)
	matched := 0
	for i := range base {
		want := int32(math.Round(float64(base[i]) * factor))
		if want > 32767 {
			want = 32767
		} else if want < -32768 {
			want = -32768
		}
		if int32(gained[i]) != want {
			// Допуск ±2 на порядок округления float-умножения.
			if math.Abs(float64(gained[i])-float64(want)) > 2 {
				t.Fatalf("gain mismatch at %d: base=%d gained=%d want≈%d", i, base[i], gained[i], want)
			}
		}
		matched++
	}
	if matched == 0 {
		t.Fatal("no samples compared")
	}

	// Ослабление −256 (−1 дБ) уменьшает амплитуду.
	attenuated := build(-256)
	maxBase, maxAtt := int32(0), int32(0)
	for i := range base {
		if abs32(int32(base[i])) > maxBase {
			maxBase = abs32(int32(base[i]))
		}
		if abs32(int32(attenuated[i])) > maxAtt {
			maxAtt = abs32(int32(attenuated[i]))
		}
	}
	if maxAtt >= maxBase && maxBase > 0 {
		t.Fatalf("attenuation did not reduce amplitude: base=%d att=%d", maxBase, maxAtt)
	}
}

func abs32(v int32) int32 {
	if v < 0 {
		return -v
	}
	return v
}

// T-preskip-units: PreSkip в OpusHead — в сэмплах 48 кГц; при выходе
// 16 кГц отбрасывается ровно preSkip/3.
func TestOpusTTSDecoder_PreSkipUnits48k(t *testing.T) {
	// preSkip=960@48кГц = 320@16кГц — ровно один пакет 20 мс.
	head := opusHeadPkt(1, 960, 48000)
	_, _, audio := tinyOggPackets(t)
	pkt := audio[0]
	var stream []byte
	stream = append(stream, muxPage(oggFlagBOS, 0, 24, 0, packetSegments(len(head)), head, nil)...)
	for i := 0; i < 3; i++ {
		stream = append(stream, muxPage(0, uint64(960*(i+1)), 24, uint16(i+1), packetSegments(len(pkt)), pkt, nil)...)
	}
	stream = append(stream, muxEOSPage(uint64(3*960), 24, 4, pkt)...)

	dec, err := NewOpusTTSDecoder(func([]int16) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := dec.Write(stream); err != nil {
		t.Fatal(err)
	}
	if dec.dropped != 320 {
		t.Fatalf("pre-skip scaling wrong: dropped %d @16k, want 320 (960@48k)", dec.dropped)
	}
}

// T-content: декодирование детерминировано — два прогона дают одинаковый PCM
// (основа для сравнения «стриминг vs эталон» в alice-тестах).
func TestOpusTTSDecoder_Deterministic(t *testing.T) {
	_, _, audio := tinyOggPackets(t)
	head := opusHeadPkt(1, 312, 48000)
	var stream []byte
	stream = append(stream, muxPage(oggFlagBOS, 0, 25, 0, packetSegments(len(head)), head, nil)...)
	for i := 0; i < 5; i++ {
		stream = append(stream, muxPage(0, uint64(960*(i+1)), 25, uint16(i+1), packetSegments(len(audio[0])), audio[0], nil)...)
	}
	a := decodeOgg(t, stream)
	b := decodeOgg(t, stream)
	if !bytes.Equal(int16Bytes(a), int16Bytes(b)) {
		t.Fatal("decoder is not deterministic between runs")
	}
	// Играемые = декодированные − pre-skip: 5×320 − 104.
	if len(a) != 5*320-104 {
		t.Fatalf("unexpected volume: %d samples, want %d", len(a), 5*320-104)
	}
}

func int16Bytes(v []int16) []byte {
	out := make([]byte, len(v)*2)
	for i, s := range v {
		binary.LittleEndian.PutUint16(out[i*2:], uint16(s))
	}
	return out
}

func TestOpusTTSDecoder_GranuleOffsetAndZeroTrim(t *testing.T) {
	head, _, audio := tinyOggPackets(t)
	first := MuxOggPage(oggFlagBOS, 0, 31, 0, head)
	zero := append(append([]byte(nil), first...), MuxOggPage(oggFlagEOS, 312, 31, 1, audio[0])...)
	if pcm := decodeOgg(t, zero); len(pcm) != 0 {
		t.Fatalf("zero-length EOS yielded %d samples", len(pcm))
	}

	stream := func(offset uint64) []byte {
		data := append([]byte(nil), first...)
		data = append(data, MuxOggPage(0, offset+960, 31, 1, audio[0])...)
		return append(data, MuxOggPage(oggFlagEOS, offset+1440, 31, 2, audio[0])...)
	}
	reference := decodeOgg(t, stream(0))
	shifted := decodeOgg(t, stream(4800))
	if len(reference) != 376 || !bytes.Equal(int16Bytes(shifted), int16Bytes(reference)) {
		t.Fatalf("granule offset changed EOS trim: reference=%d shifted=%d", len(reference), len(shifted))
	}
}

func TestOpusTTSDecoder_ExtremeGainClipsBeforeConversion(t *testing.T) {
	var got []int16
	d, err := NewOpusTTSDecoder(func(pcm []int16) error {
		got = append(got, pcm...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	d.outputGain = 32767
	if err := d.emitPCM([]int16{20000, -20000, 0}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(int16Bytes(got), int16Bytes([]int16{32767, -32768, 0})) {
		t.Fatalf("extreme gain yielded %v", got)
	}
}
