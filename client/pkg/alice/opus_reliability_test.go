package alice

// Тесты надёжности Opus TTS (задача 12.3.1): backpressure при медленном
// потребителе, контролируемая перегрузка, drain после EOS, конкурентность.

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"sync"
	"testing"
	"time"

	"openquasar/compatibility/uniproxy"
)

// buildOpusStream — страницы потока заданной длительности (N пакетов × 20 мс).
func buildOpusStream(serial uint32, packets int) [][]byte {
	_, _, audio := opusFixtureForReliability()
	head := aliceOpusHead(1, 312, 48000)
	var pages [][]byte
	pages = append(pages, uniproxy.MuxOggPage(0x02, 0, serial, 0, head))
	seq := uint32(1)
	for i := 0; i < packets; i++ {
		pages = append(pages, uniproxy.MuxOggPage(0, uint64(960*(i+1)), serial, seq, audio[0]))
		seq++
	}
	return pages
}

func opusFixtureForReliability() ([]byte, []byte, [][]byte) {
	data, err := os.ReadFile("../../../compatibility/uniproxy/testdata/tiny.ogg")
	if err != nil {
		panic(err)
	}
	packets, err := uniproxy.ParseOggPackets(data)
	if err != nil {
		panic(err)
	}
	return packets[0], packets[1], packets[2:]
}

// referencePCM — эталонное декодирование потока (весь сразу, без очередей).
func referencePCM(t *testing.T, frames [][]byte) []byte {
	t.Helper()
	var stream []byte
	for _, f := range frames {
		stream = append(stream, f...)
	}
	var out []byte
	dec2, err := uniproxy.NewOpusTTSDecoder(func(pcm []int16) error {
		for _, s := range pcm {
			out = append(out, byte(s), byte(s>>8))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := dec2.Write(stream); err != nil {
		t.Fatal(err)
	}
	return out
}

// splitRandom — разрезание кадра на куски псевдослучайных размеров
// (детерминированный seed: воспроизводимость стресс-теста).
func splitRandom(seed int64, b []byte) [][]byte {
	var out [][]byte
	r := seed
	for len(b) > 0 {
		r = r*6364136223846793005 + 1442695040888963407
		ur := uint64(r)           // overflow is intentional; use unsigned bits
		n := 1 + int((ur>>33)%57) // 1..57 байт — очень мелкие фрагменты
		if n > len(b) {
			n = len(b)
		}
		out = append(out, b[:n])
		b = b[n:]
	}
	return out
}

func TestOpusTTS_Stress30s_FastProducerSlowConsumer(t *testing.T) {
	frames := buildOpusStream(1, 1500)
	reference := referencePCM(t, frames)
	stream := newFakeVoiceStream()
	read := make(chan struct{})
	pcm := make(chan []byte, 1)
	stream.playReaderStreamFunc = func(ctx context.Context, r io.Reader, format string) error {
		select {
		case <-read:
		case <-ctx.Done():
			return ctx.Err()
		}
		data, err := io.ReadAll(r)
		pcm <- data
		return err
	}
	c, _, _ := newPipelineCoordinator(t, nil, stream, nil)
	result := c.announceTTS(nil, 1, "audio/opus", "stress")
	// The producer runs to completion while the sink is blocked. The pump
	// must hit PCM backpressure before a downstream read is permitted.
	for i, frame := range frames {
		for _, piece := range splitRandom(int64(i)+42, frame) {
			c.handleAudioChunk(1, piece)
		}
	}
	c.mu.Lock()
	o := c.streams[1].opus
	c.mu.Unlock()
	waitFor(t, "PCM backpressure", func() bool { return len(o.pcmCh) == cap(o.pcmCh) })
	c.handleStreamControl(uniproxy.StreamControlPayload{Kind: uniproxy.StreamControlKindClose, StreamID: 1})
	close(read)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := c.waitTTS(ctx, nil, "stress", time.Second); err != nil {
		t.Fatal(err)
	}
	<-result.done
	data := <-pcm
	if !bytes.Equal(data, reference) {
		t.Fatalf("PCM mismatch: delivered %d bytes, reference %d", len(data), len(reference))
	}
}

// ── Контролируемая перегрузка: поток больше бюджета ────────────────────────

// Поток ~1.5 МБ opus (≫ бюджета 512 КБ) при ЗАВИСШЕМ потребителе:
// политика перегрузки усекает поток КОНТРОЛИРОВАННО (регистрация,
// воспроизведение завершается, readLoop не блокируется, никакого
// молчаливого drop фрагментов).
func TestOpusTTS_CongestionControlledTruncation(t *testing.T) {
	stream := newFakeVoiceStream()
	release := make(chan struct{})
	var once sync.Once
	stream.playReaderStreamFunc = func(ctx context.Context, r io.Reader, format string) error {
		<-release // потребитель завис: очередь переполняется
		return nil
	}
	c := NewCoordinator(nil, &testAudio{vol: 50}, stream, nil, discardLoggerForTest())
	c.SetASRProvider("uniproxy")
	c.ipc = nil
	c.clock = newFakeClock()

	c.startTTSOpus(1, "audio/opus")
	waitFor(t, "stream started", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		st := c.streams[1]
		return st != nil && st.started
	})

	// Поток ~1.5 МБ (бюджет 512 КБ): 2500 пакетов ≈ 1.3 МБ opus-страниц.
	frames := buildOpusStream(1, 25000) // ~600 КБ opus > бюджета 512 КБ

	// Производитель: все кадры, handleAudioChunk НЕ блокируется надолго.
	start := time.Now()
	for _, f := range frames {
		c.handleAudioChunk(1, f)
	}
	elapsed := time.Since(start)
	if elapsed > 3*time.Second {
		t.Fatalf("readLoop blocked on congestion: %v", elapsed)
	}

	// Перегрузка зафиксирована.
	c.mu.Lock()
	st := c.streams[1]
	overflowed := st != nil && st.opus != nil && st.opus.Overflowed()
	c.mu.Unlock()
	if !overflowed {
		t.Fatal("congestion policy did not trigger on budget overflow")
	}

	// Воспроизведение завершается (усечённый поток → EOF), стрим удалён.
	once.Do(func() { close(release) })
	waitFor(t, "stream finished after congestion", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		_, live := c.streams[1]
		return !live
	})
}

// ── EOS + drain: весь TTS приходит за миллисекунды, потребитель медленный ──

// EOS-страница закрывает ПРИЁМ, но не обрывает передачу: потребителю
// доставляется ВСЁ доступное PCM до обычного EOF; input-idle не усекает
// нормальное воспроизведение (прогресс = reset idle).
func TestOpusTTS_EOSDrainWithSlowConsumer(t *testing.T) {
	stream := newFakeVoiceStream()
	decoded := make(chan []byte, 1)
	releaseDrain := make(chan struct{})
	stream.playReaderStreamFunc = func(ctx context.Context, r io.Reader, _ string) error {
		var pcm bytes.Buffer
		_, err := io.CopyBuffer(&pcm, struct{ io.Reader }{r}, make([]byte, 29))
		decoded <- pcm.Bytes()
		select {
		case <-releaseDrain:
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	c, _, _ := newPipelineCoordinator(t, nil, stream, nil)
	_, _, audio := opusFixtureForReliability()
	frames := buildOpusStream(1, 40)
	frames = append(frames, uniproxy.MuxOggPage(0x04, uint64(40*960), 1, 41, audio[0]))
	reference := referencePCM(t, frames)
	result := c.announceTTS(nil, 1, "audio/opus", "drain")
	for _, f := range frames {
		c.handleAudioChunk(1, f)
	}
	select {
	case pcm := <-decoded:
		if !bytes.Equal(pcm, reference) || len(pcm) != (40*320-104)*2 {
			t.Fatalf("unexpected EOS PCM: %d bytes", len(pcm))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no PCM EOF")
	}
	select {
	case <-result.done:
		t.Fatal("completion reported before backend drain")
	default:
	}
	close(releaseDrain)
	if err := c.waitTTS(context.Background(), nil, "drain", time.Second); err != nil {
		t.Fatal(err)
	}
}

// ── Конкурентность ─────────────────────────────────────────────────────────

// Close() во время заблокированного PlayReaderStream: playback останавливается,
// стрим удаляется, goroutines завершаются.
func TestOpusTTS_Concurrency_CloseDuringBlockedPlayback(t *testing.T) {
	stream := newFakeVoiceStream()
	reader := make(chan io.ReadCloser, 1)
	started := make(chan struct{})
	exited := make(chan struct{})
	stream.playReaderStreamFunc = func(_ context.Context, r io.Reader, _ string) error {
		defer close(exited)
		reader <- r.(io.ReadCloser)
		close(started)
		_, err := r.Read(make([]byte, 10))
		return err
	}
	c, _, _ := newPipelineCoordinator(t, nil, stream, nil)
	result := c.announceTTS(nil, 1, "audio/opus", "shutdown")
	<-started
	if err := (<-reader).Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
	default:
		t.Fatal("Close returned before playback exited")
	}
	if err := result.err; !errors.Is(err, context.Canceled) {
		t.Fatalf("result = %v, want canceled", err)
	}
	if c.announceTTS(nil, 2, "audio/opus", "after-close") != nil {
		t.Fatal("accepted Speak after shutdown")
	}
}

// EOS одновременно с отменой: гонка завершений без паник и send-on-closed.
func TestOpusTTS_Concurrency_EOSPlusCancelRace(t *testing.T) {
	for i := 0; i < 20; i++ {
		c, _, _ := newPipelineCoordinator(t, nil, newFakeVoiceStream(), nil)
		c.startTTSOpus(1, "audio/opus")
		frames := buildOpusStream(1, 3)
		done := make(chan struct{})
		go func() {
			defer close(done)
			for _, f := range frames {
				c.handleAudioChunk(1, f)
			}
			c.handleStreamControl(uniproxy.StreamControlPayload{
				Kind: uniproxy.StreamControlKindClose, Reason: uniproxy.CloseReasonOK, StreamID: 1,
			})
		}()
		go func() {
			time.Sleep(time.Duration(i%5) * time.Millisecond)
			c.mu.Lock()
			if vc := c.voiceCancel; vc != nil {
				vc()
			}
			c.mu.Unlock()
		}()
		<-done
		waitFor(t, "finished", func() bool {
			c.mu.Lock()
			defer c.mu.Unlock()
			_, live := c.streams[1]
			return !live
		})
	}
}

// Серверный Close одновременно с shutdown.
func TestOpusTTS_Concurrency_ServerClosePlusShutdown(t *testing.T) {
	for i := 0; i < 10; i++ {
		c, _, _ := newPipelineCoordinator(t, nil, newFakeVoiceStream(), nil)
		c.startTTSOpus(1, "audio/opus")
		frames := buildOpusStream(1, 2)
		done := make(chan struct{})
		go func() {
			defer close(done)
			for _, f := range frames {
				c.handleAudioChunk(1, f)
			}
			c.handleStreamControl(uniproxy.StreamControlPayload{
				Kind: uniproxy.StreamControlKindClose, Reason: uniproxy.CloseReasonOK, StreamID: 1,
			})
		}()
		go func() {
			time.Sleep(time.Duration(i%3) * time.Millisecond)
			_ = c.Close()
		}()
		<-done
		_ = c.Close() // повторный Close безопасен
		waitFor(t, "settled", func() bool {
			c.mu.Lock()
			defer c.mu.Unlock()
			_, live := c.streams[1]
			return !live
		})
	}
}

// Ошибка playback до окончания pump: stream удаляется, pump останавливается,
// висящих goroutines нет.
func TestOpusTTS_Concurrency_PlaybackErrorEarly(t *testing.T) {
	for _, tt := range []struct {
		name       string
		backendErr error
		want       error
	}{
		{"backend error", errOpusNoProgress, errOpusNoProgress},
		{"return without EOF", nil, errOpusDrain},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stream := newFakeVoiceStream()
			stream.playReaderStreamFunc = func(context.Context, io.Reader, string) error {
				return tt.backendErr
			}
			c, _, _ := newPipelineCoordinator(t, nil, stream, nil)
			defer c.Close()
			c.announceTTS(nil, 1, "audio/opus", "failure")
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			err := c.waitTTS(ctx, nil, "failure", time.Second)
			if !errors.Is(err, tt.want) || errors.Is(err, context.Canceled) {
				t.Fatalf("result = %v, want backend error %v without cancellation", err, tt.want)
			}
		})
	}
}

// ── Границы памяти ─────────────────────────────────────────────────────────

// Гигантский одиночный WS-payload (до 2 МБ — лимит readLoop) при пустой
// очереди: превышает байтовый бюджет → контролируемая перегрузка, без паник.
func TestOpusTTS_MemBounds_GiantChunk(t *testing.T) {
	stream := newFakeVoiceStream()
	stream.playReaderStreamFunc = func(ctx context.Context, r io.Reader, format string) error {
		buf := make([]byte, 4096)
		for {
			if _, err := r.Read(buf); err != nil {
				return nil
			}
		}
	}
	c := NewCoordinator(nil, &testAudio{vol: 50}, stream, nil, discardLoggerForTest())
	c.SetASRProvider("uniproxy")
	c.ipc = nil
	c.clock = newFakeClock()
	result := c.announceTTS(nil, 1, "audio/opus", "giant")
	c.mu.Lock()
	opus := c.streams[1].opus
	c.mu.Unlock()

	giant := make([]byte, 2*1024*1024) // 2 МБ
	c.handleAudioChunk(1, giant)       // должен вернуть быстро (перегрузка)

	if !opus.Overflowed() || opus.LostBytes() != int64(len(giant)) {
		t.Fatal("giant chunk must be discarded exactly once")
	}
	if err := c.waitTTS(context.Background(), nil, "giant", time.Second); !errors.Is(err, errOpusCongestion) {
		t.Fatalf("result = %v, want overflow", err)
	}
	<-result.done
	// Стрим завершён контролируемо.
	waitFor(t, "stream finished", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		_, live := c.streams[1]
		return !live
	})
}

// Частичные входные данные (обрыв посреди страницы): idle/Close завершают
// стрим; обрезанная страница не портит уже воспроизведённое.
func TestOpusTTS_MemBounds_PartialPageAbort(t *testing.T) {
	c, _, _ := newPipelineCoordinator(t, nil, newFakeVoiceStream(), nil)
	_, _, audio := opusFixtureForReliability()
	c.startTTSOpus(1, "audio/opus")
	page := uniproxy.MuxOggPage(0x02, 0, 1, 0, aliceOpusHead(1, 312, 48000))
	c.handleAudioChunk(1, page)
	page2 := uniproxy.MuxOggPage(0, 960, 1, 1, audio[0])
	c.handleAudioChunk(1, page2[:len(page2)/2]) // обрыв посреди страницы
	waitFor(t, "started", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		st := c.streams[1]
		return st != nil && st.started
	})
	// Close завершает стрим; частичная страница отброшена контролируемо.
	_ = c.Close()
	waitFor(t, "finished", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		_, live := c.streams[1]
		return !live
	})
}

func TestOpusTTS_OverflowSealsFIFO(t *testing.T) {
	o, err := newOpusTTSPlayback(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	first := bytes.Repeat([]byte{0x31}, opusTTSBatchBytes+17)
	o.feed(first)
	// Exercise the same enqueue operation as the periodic flush while
	// an older batch is already waiting.
	o.feedMu.Lock()
	o.flushLocked()
	o.feedMu.Unlock()
	o.feed(make([]byte, opusTTSFramesBudgetBytes))
	o.feed([]byte("late"))
	var got []byte
	for b := range o.frames {
		got = append(got, b...)
	}
	if !bytes.Equal(got, first) || !o.Overflowed() || o.LostBytes() != opusTTSFramesBudgetBytes+int64(len("late")) {
		t.Fatalf("FIFO/overflow mismatch: bytes=%d lost=%d", len(got), o.LostBytes())
	}
}

func TestOpusTTS_ReusedIDAndEarlyAudioAreScopedToRequest(t *testing.T) {
	sink := newFakeVoiceStream()
	firstStarted := make(chan struct{})
	got := make(chan []byte, 1)
	calls := 0
	sink.playReaderStreamFunc = func(ctx context.Context, r io.Reader, _ string) error {
		calls++
		data, err := io.ReadAll(r)
		if calls == 1 {
			close(firstStarted)
			<-ctx.Done() // hold backend drain beyond the announcement
			return ctx.Err()
		}
		got <- data
		return err
	}
	c, _, _ := newPipelineCoordinator(t, nil, sink, nil)
	t.Cleanup(func() { _ = c.Close() })
	frames := buildOpusStream(17, 7)
	// The first response's OpusHead arrives before its announcement.
	c.handleAudioChunk(17, frames[0])
	a := c.announceTTS(nil, 17, "audio/opus", "one", "say-one")
	for _, frame := range frames[1:] {
		c.handleAudioChunk(17, frame)
	}
	c.handleStreamControl(uniproxy.StreamControlPayload{Kind: uniproxy.StreamControlKindClose, StreamID: 17})
	select {
	case <-firstStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("first response never drained PCM")
	}
	b := c.announceTTS(nil, 17, "audio/opus", "two", "say-two")
	if b == a {
		t.Fatal("second reply was treated as a duplicate")
	}
	if dup := c.announceTTS(nil, 17, "audio/opus", "two", "say-two"); dup != b {
		t.Fatal("repeated announcement replaced the same reply")
	}
	for _, frame := range frames {
		c.handleAudioChunk(17, frame)
	}
	c.handleStreamControl(uniproxy.StreamControlPayload{Kind: uniproxy.StreamControlKindClose, StreamID: 17})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := c.waitTTS(ctx, nil, "one", time.Second, 17); !errors.Is(err, context.Canceled) {
		t.Fatalf("first result: %v", err)
	}
	if err := c.waitTTS(ctx, nil, "two", time.Second, 17); err != nil {
		t.Fatalf("second result: %v", err)
	}
	if data := <-got; !bytes.Equal(data, referencePCM(t, frames)) {
		t.Fatalf("second response had bad PCM (%d bytes)", len(data))
	}
}

func TestOpusTTS_ProgressWatchdogSurvivesPumpEOF(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	o, err := newOpusTTSPlayback(ctx)
	if err != nil {
		t.Fatal(err)
	}
	o.endInput()
	// Pump EOF does not finish an ALSA drain. A backend that never returns
	// after the last read must still hit the playback watchdog.
	_ = o.pump()
	stop := make(chan struct{})
	if !o.stalled(stop, 5*time.Millisecond) {
		t.Fatal("backend drain stall was not detected")
	}
	cancel()
	if o.stalled(stop, time.Second) {
		t.Fatal("cancellation was reported as a stall")
	}
}

func TestCanceledWaitDoesNotCancelReplacementTTS(t *testing.T) {
	backend := newFakeVoiceStream()
	started := make(chan context.Context, 2)
	backend.playReaderStreamFunc = func(ctx context.Context, _ io.Reader, _ string) error {
		started <- ctx
		<-ctx.Done()
		return ctx.Err()
	}
	c, _, _ := newPipelineCoordinator(t, nil, backend, nil)
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c.announceTTS(nil, 1, "audio/opus", "shared-ref")
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("first playback did not start")
	}
	c.announceTTS(nil, 2, "audio/opus", "shared-ref")
	select {
	case replacement := <-started:
		if err := c.waitReplyTTS(ctx, nil, "shared-ref", time.Second, 1); !errors.Is(err, context.Canceled) {
			t.Fatalf("old playback result: %v", err)
		}
		if replacement.Err() != nil {
			t.Fatal("old wait canceled the replacement")
		}
		stopped, stop := context.WithCancel(ctx)
		stop()
		if err := c.waitReplyTTS(stopped, nil, "shared-ref", time.Second, 2); !errors.Is(err, context.Canceled) {
			t.Fatalf("replacement wait result: %v", err)
		}
		if replacement.Err() == nil {
			t.Fatal("canceled waiter left its own playback running")
		}
	case <-ctx.Done():
		t.Fatal("replacement playback did not start")
	}
}

func TestTTSAnnouncementAfterWaitCancellationIsIgnored(t *testing.T) {
	c, _, _ := newPipelineCoordinator(t, nil, newFakeVoiceStream(), nil)
	defer c.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.waitReplyTTS(ctx, nil, "abandoned", time.Second, 7); !errors.Is(err, context.Canceled) {
		t.Fatalf("wait result = %v", err)
	}
	c.handleAudioChunk(7, []byte("early"))
	if result := c.announceTTS(nil, 7, "audio/opus", "abandoned"); result != nil {
		t.Fatal("canceled wait admitted late playback")
	}
	if result := c.announceTTS(nil, 7, "audio/opus", "fresh"); result == nil {
		t.Fatal("the same stream ID could not be reused by a fresh request")
	}
}
