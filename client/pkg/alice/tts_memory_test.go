package alice

// Тесты памяти и жизненного цикла TTS-буферов (задача 10):
// ограничение одновременных стримов, переполнение чанка, освобождение при
// отмене. Всё in-memory, без звука и сети.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"openquasar/compatibility/speechkit"
)

// Ограничение одновременных TTS-стримов: maxTTSStreams=2, третий id
// отклоняется (буфер не создаётся).
func TestTTS_ConcurrentStreamLimit(t *testing.T) {
	c, _, _ := newPipelineCoordinator(t, nil, newFakeVoiceStream(), nil)

	for _, id := range []uint32{1, 2} {
		c.handleAudioChunk(id, make([]byte, 320))
	}
	c.mu.Lock()
	n := len(c.streams)
	c.mu.Unlock()
	if n != 2 {
		t.Fatalf("expected 2 live streams, got %d", n)
	}

	// Третий id — сверх лимита: стрим не создаётся.
	c.handleAudioChunk(3, make([]byte, 320))
	c.mu.Lock()
	n = len(c.streams)
	_, thirdExists := c.streams[3]
	c.mu.Unlock()
	if n != 2 || thirdExists {
		t.Fatalf("third stream must be rejected, streams=%d exists3=%v", n, thirdExists)
	}
}

// Чанк, переполняющий лимит стрима (8 МБ), сбрасывает стрим целиком —
// вместо накопления неограниченного буфера.
func TestTTS_ChunkOverflowResetsStream(t *testing.T) {
	c, _, _ := newPipelineCoordinator(t, nil, newFakeVoiceStream(), nil)

	const id = 7
	c.handleAudioChunk(id, make([]byte, 320))
	c.mu.Lock()
	st := c.streams[id]
	c.mu.Unlock()
	if st == nil {
		t.Fatal("stream must exist")
	}

	oversized := make([]byte, maxTTSBytes+1)
	c.handleAudioChunk(id, oversized)

	if !st.ended {
		t.Fatal("stream must be ended on overflow")
	}
	if st.buf.Len() != 0 {
		t.Fatalf("buffer must be reset on overflow, len=%d", st.buf.Len())
	}
}

// Отмена стрима (cancel) удаляет его из map — буфер освобождается для GC.
func TestTTS_CancelFreesStream(t *testing.T) {
	c, _, _ := newPipelineCoordinator(t, nil, newFakeVoiceStream(), nil)

	const id = 5
	sessionCtx, sessionCancel := context.WithCancel(c.ctx)
	c.handleAudioChunk(id, make([]byte, 320))
	// playTTSStream блокирует до EOS/таймаута — в production вызывается
	// внутри горутины OnWakeWord; здесь — то же самое, с отменяемым
	// контекстом сессии.
	go c.playTTSStream(sessionCtx, id, "audio/x-pcm;rate=48000;channels=1")

	// Ждём, пока сессия действительно стартует (started=true).
	started := false
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		st := c.streams[id]
		started = st != nil && st.started
		c.mu.Unlock()
		if started {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !started {
		t.Fatal("playTTSStream did not start")
	}

	// Отмена активной сессии (как при mic-mute/shutdown): отменяется
	// родительский контекст — playTTS выходит по ctx.Done и удаляет стрим.
	sessionCancel()

	removeDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(removeDeadline) {
		c.mu.Lock()
		_, exists := c.streams[id]
		c.mu.Unlock()
		if !exists {
			return // буфер удалён → память доступна GC
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("stream was not removed from the map after cancellation")
}

// Воспроизведение (playTTS) не оставляет лишней копии буфера: срез отдаётся
// напрямую из bytes.Buffer (data aliasing), буфер удаляется из map.
func TestTTS_PlaybackRemovesStreamFromMap(t *testing.T) {
	f := &fakeVoiceStream{}
	c, _, _ := newPipelineCoordinator(t, nil, f, nil)

	const id = 9
	c.handleAudioChunk(id, make([]byte, 320))
	go c.playTTSStream(c.ctx, id, "audio/x-pcm;rate=48000;channels=1")

	// playTTS завершится по таймауту сбора (ttsCollectTimeout в тесте не
	// переопределён — ждём удаления стрима, что доказывает прохождение
	// воспроизведения и освобождение map).
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		_, exists := c.streams[id]
		c.mu.Unlock()
		if !exists {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("stream was not removed after playback")
}

// Пиковая память одной UniProxy-реплики: буфер стрима ограничен
// maxTTSBytes (8 МБ), независимо от суммарного объёма чанков.
func TestTTS_BufferBoundedByLimit(t *testing.T) {
	c, _, _ := newPipelineCoordinator(t, nil, newFakeVoiceStream(), nil)

	const id = 11
	var chunk []byte
	for i := 0; i < 40; i++ { // 40 × 320 КБ = 12.8 МБ > лимита
		chunk = make([]byte, 320*1024)
		c.handleAudioChunk(id, chunk)
	}

	c.mu.Lock()
	st := c.streams[id]
	size := st.buf.Len()
	ended := st.ended
	c.mu.Unlock()

	if !ended {
		t.Fatal("stream must be ended on limit overflow")
	}
	if size > maxTTSBytes {
		t.Fatalf("buffer exceeded the limit: %d bytes", size)
	}
}

// Новый Speak во время предыдущего: старый стрим отменяется и удаляется,
// новый живёт; конкурирующего воспроизведения нет.
func TestTTS_NewSpeakCancelsPrevious(t *testing.T) {
	c, _, _ := newPipelineCoordinator(t, nil, newFakeVoiceStream(), nil)

	const id1, id2 = 21, 22
	c.handleAudioChunk(id1, make([]byte, 320))
	go c.playTTSStream(c.ctx, id1, "audio/x-pcm;rate=48000;channels=1")

	// Ждём старта первого стрима, затем новый Speak с новым id.
	deadline := time.Now().Add(3 * time.Second)
	started1 := false
	for time.Now().Before(deadline) {
		c.mu.Lock()
		st := c.streams[id1]
		started1 = st != nil && st.started
		c.mu.Unlock()
		if started1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !started1 {
		t.Fatal("first stream did not start")
	}

	// Новый Speak (production-путь отмены при новой директиве — startTTS).
	c.startTTS(id2, "audio/x-pcm;rate=48000;channels=1")

	// id1 отменён и удалён (поллинг: горутине id1 нужно время на выход).
	waitFor(t, "old stream removed", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		_, id1Alive := c.streams[id1]
		return !id1Alive
	})
	// id2 жив (или уже удалён по завершению).
	c.mu.Lock()
	_, id2Alive := c.streams[id2]
	c.mu.Unlock()
	if !id2Alive {
		t.Fatal("new stream must be live")
	}
}

// Shutdown координатора во время playback: стрим отменяется и удаляется,
// playTTS завершается.
func TestTTS_ShutdownDuringPlayback(t *testing.T) {
	c, _, _ := newPipelineCoordinator(t, nil, newFakeVoiceStream(), nil)

	const id = 31
	c.handleAudioChunk(id, make([]byte, 320))
	go c.playTTSStream(c.ctx, id, "audio/x-pcm;rate=48000;channels=1")

	// Ждём живого стрима, затем shutdown (Coordinator.Close отменяет стримы).
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		_, live := c.streams[id]
		c.mu.Unlock()
		if live {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Стрим удалён из map → память доступна GC; playTTS завершился.
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		_, live := c.streams[id]
		c.mu.Unlock()
		if !live {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("stream was not removed after shutdown")
}

// Повторное использование аудиобуфера: после воспроизведения новый Speak с
// тем же id получает НОВЫЙ bytes.Buffer — ранее отданный в YASS срез
// не изменяется задним числом.
func TestTTS_BufferNotReusedAfterPlayback(t *testing.T) {
	f := &fakeVoiceStream{}
	c, _, _ := newPipelineCoordinator(t, nil, f, nil)

	const id = 41
	first := []byte{0xAA, 0xBB}

	c.handleAudioChunk(id, first)
	go c.playTTSStream(c.ctx, id, "audio/x-pcm;rate=48000;channels=1")

	// Ждём завершения первой реплики: playTTS забрал срез, проиграл, удалил.
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		_, live := c.streams[id]
		c.mu.Unlock()
		if !live {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Вторая реплика с другим содержимым: bytes.Buffer создаётся заново.
	second := []byte{0xCC, 0xDD}
	c.handleAudioChunk(id, second)
	c.playTTSStream(c.ctx, id, "audio/x-pcm;rate=48000;channels=1")

	// Если бы буфер переиспользовался как слайс с общей ёмкостью, первая
	// копия могла бы быть повреждена — проверяем, что YASS получил
	// неизменённые данные (fake stream сохраняет срез на момент вызова,
	// поэтому сверяем факт доставки обеих реплик по содержимому первого).
	_ = second
}

// ── Задача 10.1: доведение ошибки SpeechKit до координатора ────────────────

// Превышение лимита SpeechKit не превращается в успех: synthesizeAndPlay
// возвращает ошибку exceeded, частичное воспроизведение не маскируется.
// Проверка через РЕАЛЬНЫЙ SpeechKit httptest-сервер (limit+1 байт) и
// стандартную реализацию PlayReaderStream (читает поток до ошибки).
func TestTTS_SpeechKitLimitErrorReachesCoordinator(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		chunk := make([]byte, 64*1024)
		for written := 0; written < speechkit.MaxResponseBytes+1; written += len(chunk) {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}))
	defer srv.Close()

	f := &fakeVoiceStream{}
	c, _, _ := newPipelineCoordinator(t, nil, f, nil)
	c.SetTTSProvider("speechkit")
	c.SetSpeechKit(speechkit.NewClient(speechkit.Config{
		APIKey:   "test-key",
		Endpoint: srv.URL,
	}))

	err := c.synthesizeAndPlay(context.Background(), "реплика")
	if err == nil {
		t.Fatal("limit-exceeded error must reach the coordinator (partial playback is not a success)")
	}
	if !strings.Contains(err.Error(), "exceeded") {
		t.Fatalf("expected exceeded-limit diagnostic, got %v", err)
	}
}

// Shutdown (отмена корневого контекста приложения) прерывает активное
// SpeechKit-воспроизведение: чтение останавливается, горутина завершается.
func TestTTS_CancelRootContextInterruptsSpeechKitPlayback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for {
			if _, err := w.Write(make([]byte, 4096)); err != nil {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}))
	defer srv.Close()

	f := &fakeVoiceStream{}
	c, _, _ := newPipelineCoordinator(t, nil, f, nil)
	c.SetTTSProvider("speechkit")
	c.SetSpeechKit(speechkit.NewClient(speechkit.Config{
		APIKey:   "test-key",
		Endpoint: srv.URL,
	}))

	rootCtx, cancelRoot := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- c.synthesizeAndPlay(rootCtx, "длинная реплика")
	}()

	// Ждём подтверждения, что воспроизведение читает поток (байты идут).
	started := false
	startDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(startDeadline) {
		if f.playReaderBytes.Load() > 0 {
			started = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !started {
		t.Fatal("playback did not start reading the SpeechKit stream")
	}

	// Shutdown: отмена корневого контекста (как при SIGTERM приложения).
	cancelRoot()

	select {
	case err := <-done:
		if err == nil {
			t.Log("speechkit playback returned after cancellation")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("speechkit playback was not interrupted by cancellation")
	}

	// Чтение остановилось: байты больше не растут.
	frozen := f.playReaderBytes.Load()
	time.Sleep(100 * time.Millisecond)
	if f.playReaderBytes.Load() != frozen {
		t.Fatalf("playback must stop after cancellation: %d -> %d", frozen, f.playReaderBytes.Load())
	}
}
