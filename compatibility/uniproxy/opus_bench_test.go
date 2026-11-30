package uniproxy

// Benchmark и замеры памяти Ogg/Opus-тракта TTS (задача 12.3 §8).
// Синтетический поток: пакеты фикстуры testdata/tiny.ogg (MIT, Pion)
// повторяются 1500 раз (20 мс каждый) = 30 секунд TTS.
//
// ВАЖНО: показатели Go heap (B/op, allocs/op, HeapAlloc) в тестовом
// процессе на ПК — это НЕ RSS реальной Station Lite. RSS зависит от
// аллокатора, page cache и остального процесса; этап C даст реальные
// цифры на устройстве.

import (
	"os"
	"runtime"
	"testing"
	"time"
)

// buildOgg30s собирает Ogg-поток 30 с: OpusHead (BOS) + 1500 аудиопакетов
// фикстуры (каждый ≈ 20 мс). Возвращает байты страниц и число пакетов.
func buildOgg30s(b *testing.B) ([]byte, int) {
	b.Helper()
	packets, err := ParseOggPackets(mustReadFixture(b))
	if err != nil {
		b.Fatal(err)
	}
	if len(packets) < 3 {
		b.Fatalf("fixture packets: %d", len(packets))
	}
	head := packets[0]
	audio := packets[2]
	const packets30s = 1500 // 1500 × 20 мс = 30 с

	var out []byte
	out = append(out, MuxOggPage(oggFlagBOS, 0, 1, 0, head)...)
	granule := uint64(0)
	for i := 0; i < packets30s; i++ {
		granule += 960 // 320 сэмплов × 16 кГц выхода → 960 @48 кГц шкалы Opus
		out = append(out, MuxOggPage(0, granule, 1, uint32(i+1), audio)...)
	}
	return out, packets30s
}

func mustReadFixture(b *testing.B) []byte {
	b.Helper()
	data, err := os.ReadFile("testdata/tiny.ogg")
	if err != nil {
		b.Fatal(err)
	}
	return data
}

// BenchmarkOpusTTSDecode30s — потоковое декодирование 30 с TTS.
// Ожидание: B/op O(буферов страниц+пакета), НЕ O(30 с аудио).
func BenchmarkOpusTTSDecode30s(b *testing.B) {
	data, _ := buildOgg30s(b)
	sink := func(pcm []int16) error { return nil }

	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		dec, err := NewOpusTTSDecoder(sink)
		if err != nil {
			b.Fatal(err)
		}
		if err := dec.Write(data); err != nil {
			b.Fatal(err)
		}
	}
}

// TestOpusTTSMemory30s — peak heap декодирования 30 с TTS без playback:
// декодер не накапливает (PCM уходит в discard-колбэк).
func TestOpusTTSMemory30s(t *testing.T) {
	data, packets := buildOgg30s(&testing.B{})

	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)

	var totalPCM int
	var firstPCM time.Duration
	first := true
	start := time.Now()
	// Латентность: время от первого Write до первого PCM (тот же декодер).
	dec, err := NewOpusTTSDecoder(func(pcm []int16) error {
		if first {
			firstPCM = time.Since(start)
			first = false
		}
		totalPCM += len(pcm)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := dec.Write(data); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)

	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)

	heapGrew := int64(after.HeapAlloc) - int64(before.HeapAlloc)
	if heapGrew < 0 {
		heapGrew = 0
	}
	expected := packets * 320 // 1500 × 20 мс × 16 кГц
	if totalPCM < expected-int(expected/20) {
		t.Fatalf("PCM volume too low: %d of %d", totalPCM, expected)
	}
	t.Logf("30s TTS: decoded %d samples (%.1f s @16kHz) in %v (%.1fx realtime)",
		totalPCM, float64(totalPCM)/16000.0, elapsed, float64(totalPCM)/16000.0/elapsed.Seconds())
	t.Logf("first PCM chunk after %v (latency from first byte)", firstPCM)
	t.Logf("peak heap growth: %d KB (state + буферы; НЕ RSS устройства)", heapGrew/1024)
	if firstPCM > 100*time.Millisecond {
		t.Fatalf("first PCM latency too high: %v", firstPCM)
	}
}

// TestOpusTTSThroughput — пропускная способность декодера против реального
// времени (декодирование должно быть быстрее playback, иначе буферы растут).
func TestOpusTTSThroughput(t *testing.T) {
	data, packets := buildOgg30s(&testing.B{})
	dec, err := NewOpusTTSDecoder(func(pcm []int16) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := dec.Write(data); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	audioSeconds := float64(packets) * 0.02
	speed := audioSeconds / elapsed.Seconds()
	t.Logf("decoded %.0f s of audio in %v → %.1fx realtime", audioSeconds, elapsed, speed)
	if speed < 5 {
		t.Fatalf("decoder too slow for realtime playback: %.1fx", speed)
	}
}
