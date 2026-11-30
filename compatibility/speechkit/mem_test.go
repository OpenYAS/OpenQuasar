package speechkit_test

// Измерение памяти TTS-путей (задача 10): сравнение буферизованного
// Synthesize ([]byte, старый путь) и потокового SynthesizeReader → чтение
// (новый путь) на одном и том же ответе 4 МБ.
//
// Честные оговорки:
//   - измеряется Go-куча (runtime.MemStats: TotalAlloc/HeapAlloc) в тестовом
//     процессе, а НЕ RSS устройства;
//   - абсолютные числа зависят от версии Go и GC, значимы ОТНОШЕНИЯ
//     между путями;
//   - физический объём RAM Station Lite не подтверждён аппаратно.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"

	"openquasar/compatibility/speechkit"
)

const benchBodyBytes = 4 << 20 // 4 МБ LPCM (~40 с речи)

func benchServer(b *testing.T) *speechkit.Client {
	b.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Отдаём benchBodyBytes лPCM кусками по 64 КБ.
		chunk := make([]byte, 64*1024)
		w.Header().Set("Content-Type", "application/octet-stream")
		for written := 0; written < benchBodyBytes; written += len(chunk) {
			if _, err := w.Write(chunk); err != nil {
				return
			}
			w.(http.Flusher).Flush()
		}
	}))
	b.Cleanup(srv.Close)
	return speechkit.NewClient(speechkit.Config{
		APIKey:   "bench-key",
		Endpoint: srv.URL,
		Client:   srv.Client(),
	})
}

func heapStats() (totalAlloc, heapAlloc uint64) {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.TotalAlloc, m.HeapAlloc
}

func TestMem_StreamingVsBufferedOnSameResponse(t *testing.T) {
	c := benchServer(t)
	ctx := context.Background()
	req := speechkit.SynthesizeRequest{Text: "memory measurement"}

	gc := func() {
		runtime.GC()
		runtime.GC() // дважды: завершить отложенные финализаторы
	}

	// 1. Буферизованный путь: Synthesize ([]byte) — весь ответ в памяти.
	gc()
	beforeTotal, beforeHeap := heapStats()
	pcm, err := c.Synthesize(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(pcm) != benchBodyBytes {
		t.Fatalf("expected %d bytes, got %d", benchBodyBytes, len(pcm))
	}
	afterTotal, afterHeap := heapStats()
	bufferedTotal := afterTotal - beforeTotal
	bufferedHeap := afterHeap - beforeHeap
	gc()

	// 2. Потоковый путь: SynthesizeReader → чтение кусками 32 КБ.
	gc()
	beforeTotal2, beforeHeap2 := heapStats()
	body, err := c.SynthesizeReader(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	streamed := int64(0)
	buf := make([]byte, 32*1024) // фиксированный буфер читателя
	for {
		n, err := body.Read(buf)
		streamed += int64(n)
		if err != nil {
			break
		}
	}
	body.Close()
	afterTotal2, afterHeap2 := heapStats()
	streamedTotal := afterTotal2 - beforeTotal2
	streamedHeap := afterHeap2 - beforeHeap2
	gc()

	t.Logf("buffered: totalAlloc=%d КБ, heapAlloc=%d КБ, body=%d байт",
		bufferedTotal/1024, bufferedHeap/1024, benchBodyBytes)
	t.Logf("streamed: totalAlloc=%d КБ, heapAlloc peak-delta=%d КБ, read=%d байт",
		streamedTotal/1024, streamedHeap/1024, streamed)

	if streamedTotal > bufferedTotal {
		t.Fatalf("streaming path allocated more than buffered: %d > %d",
			streamedTotal, bufferedTotal)
	}
	// Ключевое свойство потокового пути: суммарные аллокации не растут
	// пропорционально размеру ответа.
	if streamedTotal > 512*1024 {
		t.Fatalf("streaming path allocated %d КБ — ожидаем O(размера буфера), не O(ответа)",
			streamedTotal/1024)
	}
	if streamedHeap > bufferedHeap && streamedHeap-bufferedHeap > benchBodyBytes {
		t.Fatalf("streaming heap delta (%d КБ) не должен превышать buffered (%d КБ) более чем на размер ответа",
			streamedHeap/1024, bufferedHeap/1024)
	}
}
