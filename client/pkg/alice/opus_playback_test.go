package alice

// Интеграционные тесты Opus TTS (задача 12.3): координатор + pion/opus +
// PlayReaderStream. Фикстура testdata/tiny.ogg — MIT (Pion), валидный
// Ogg/Opus 48 кГц mono.

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"openquasar/compatibility/uniproxy"
)

// ── Муксер страниц (через экспортируемые утилиты uniproxy) ────────────────

func alicePBVarint(field uint32, val uint64) []byte {
	out := binary.AppendUvarint(nil, uint64(field)<<3)
	return binary.AppendUvarint(out, val)
}

func alicePBBytes(field uint32, data []byte) []byte {
	out := binary.AppendUvarint(nil, uint64(field)<<3|2)
	out = binary.AppendUvarint(out, uint64(len(data)))
	return append(out, data...)
}

func alicePBString(field uint32, s string) []byte { return alicePBBytes(field, []byte(s)) }

func aliceOpusHead(channels, preSkip, inputRate int) []byte {
	h := make([]byte, 19)
	copy(h, "OpusHead")
	h[8], h[9] = 1, byte(channels)
	binary.LittleEndian.PutUint16(h[10:12], uint16(preSkip))
	binary.LittleEndian.PutUint32(h[12:16], uint32(inputRate))
	return h
}

// opusStreamFrames — последовательность страниц потока TTS:
// OpusHead (BOS) + repeat × аудио-пакеты фикстуры.
func opusStreamFrames(serial uint32, audioPackets [][]byte, repeat int) [][]byte {
	head := aliceOpusHead(1, 312, 48000)
	var pages [][]byte
	pages = append(pages, uniproxy.MuxOggPage(0x02, 0, serial, 0, head))
	seq := uint32(1)
	for i := 0; i < repeat; i++ {
		for _, pkt := range audioPackets {
			pages = append(pages, uniproxy.MuxOggPage(0, uint64(i*320+320), serial, seq, pkt))
			seq++
		}
	}
	return pages
}

// opusFixture читает фикстуру и возвращает (OpusHead, OpusTags, аудио-пакеты).
func opusFixture(t *testing.T) (head []byte, tags []byte, audio [][]byte) {
	t.Helper()
	data, err := os.ReadFile("../../../compatibility/uniproxy/testdata/tiny.ogg")
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}
	packets, err := uniproxy.ParseOggPackets(data)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(packets) < 3 {
		t.Fatalf("fixture packets: %d", len(packets))
	}
	return packets[0], packets[1], packets[2:]
}

func discardLoggerForTest() *log.Logger { return log.New(io.Discard, "", 0) }

type atomicInt64ForTest struct {
	mu sync.Mutex
	v  int64
}

func (a *atomicInt64ForTest) Add(n int64) int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.v += n
	return a.v
}

var wsUp = websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}

// ── T18/T21/T30: полный e2e — стриминг до конца потока ────────────────────

// PCM появляется в sink, пока сервер ещё отправляет кадры (стриминг,
// не буферизация всего TTS), и воспроизведение завершается корректно.
func TestOpusTTSPlayback_E2E(t *testing.T) {
	_, _, audio := opusFixture(t)
	frames := opusStreamFrames(1, audio, 60)
	reference := referencePCM(t, frames)
	firstPCM := make(chan struct{})
	captured := make(chan []byte, 1)
	releaseServer := make(chan struct{})
	serverErr := make(chan error, 1)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := wsUp.Upgrade(w, r, nil)
		if err != nil {
			serverErr <- err
			return
		}
		defer conn.Close()
		if _, _, err := conn.ReadMessage(); err != nil {
			serverErr <- err
			return
		}
		event := alicePBBytes(1, append(alicePBString(2, "tts-ref"), alicePBVarint(4, 1)...))
		event = append(event, alicePBBytes(14, alicePBString(1, "audio/opus"))...)
		if err := conn.WriteMessage(websocket.BinaryMessage, uniproxy.EncodeControlFrame(alicePBBytes(1, event))); err != nil {
			serverErr <- err
			return
		}
		for i, frame := range frames {
			for len(frame) > 0 {
				n := min(11, len(frame))
				if err := conn.WriteMessage(websocket.BinaryMessage, uniproxy.EncodeAudioFrame(1, frame[:n])); err != nil {
					serverErr <- err
					return
				}
				frame = frame[n:]
			}
			if i == 25 {
				select {
				case <-firstPCM:
				case <-releaseServer:
					return
				case <-time.After(3 * time.Second):
					serverErr <- fmt.Errorf("no PCM before sending the last Ogg pages")
					return
				}
			}
		}
		sc := append(alicePBVarint(1, 1), alicePBString(2, "srv-close")...)
		sc = append(sc, alicePBBytes(3, alicePBVarint(1, uint64(uniproxy.CloseReasonOK)))...)
		if err := conn.WriteMessage(websocket.BinaryMessage, uniproxy.EncodeControlFrame(alicePBBytes(2, sc))); err != nil {
			serverErr <- err
			return
		}
		<-releaseServer
	}))
	defer s.Close()
	defer close(releaseServer)

	uc := uniproxy.NewClient(uniproxy.Config{
		URL: "ws" + strings.TrimPrefix(s.URL, "http"), Logger: discardLoggerForTest(),
	})
	stream := newFakeVoiceStream()
	stream.playReaderStreamFunc = func(_ context.Context, r io.Reader, format string) error {
		if format != opusTTSPCMFormat {
			return fmt.Errorf("unexpected PCM format %q", format)
		}
		prefix := make([]byte, 37)
		n, err := io.ReadFull(r, prefix)
		if err != nil {
			return err
		}
		close(firstPCM)
		rest, err := io.ReadAll(r)
		captured <- append(prefix[:n], rest...)
		return err
	}
	c := NewCoordinator(uc, nil, stream, nil, discardLoggerForTest())
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	uc.Start(ctx)
	result := make(chan error, 1)
	go func() { result <- c.waitTTS(ctx, nil, "tts-ref", 4*time.Second, 1) }()
	select {
	case err := <-serverErr:
		t.Fatal(err)
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	}
	select {
	case pcm := <-captured:
		if !bytes.Equal(pcm, reference) || len(pcm) != (60*320-104)*2 {
			t.Fatalf("unexpected PCM from WS: got %d bytes, want %d", len(pcm), len(reference))
		}
	default:
		t.Fatal("result completed before PCM")
	}
}

// T9/T10: серверный Close TTS-канала завершает воспроизведение (EOF),
// поток удаляется из map; WebSocket-сессия не зависит от этого.
func TestOpusTTSPlayback_ServerCloseEndsStream(t *testing.T) {
	c, _, _ := newPipelineCoordinator(t, nil, newFakeVoiceStream(), nil)
	_, _, audio := opusFixture(t)
	c.startTTSOpus(1, "audio/opus")
	for _, f := range opusStreamFrames(1, audio, 3) {
		c.handleAudioChunk(1, f)
	}
	waitFor(t, "stream started", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		st := c.streams[1]
		return st != nil && st.started
	})

	c.handleStreamControl(uniproxy.StreamControlPayload{
		Kind:     uniproxy.StreamControlKindClose,
		Reason:   uniproxy.CloseReasonOK,
		StreamID: 1,
	})
	waitFor(t, "opus stream finished", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		_, live := c.streams[1]
		return !live
	})
}

// T22/T23: повторный TtsSpeak и переиспользование StreamId — новый
// декодер, старое аудио не смешивается с новым.
func TestOpusTTSPlayback_StreamIDReuse(t *testing.T) {
	sink := newFakeVoiceStream()
	c, _, _ := newPipelineCoordinator(t, nil, sink, nil)
	defer c.Close()
	_, _, audio := opusFixture(t)

	// Диалог 1: неполный поток, завершаем серверным Close.
	c.startTTSOpus(1, "audio/opus")
	for _, f := range opusStreamFrames(1, audio, 2) {
		c.handleAudioChunk(1, f)
	}
	waitFor(t, "first stream started", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		st := c.streams[1]
		return st != nil && st.started
	})
	c.handleStreamControl(uniproxy.StreamControlPayload{
		Kind: uniproxy.StreamControlKindClose, Reason: uniproxy.CloseReasonOK, StreamID: 1,
	})
	waitFor(t, "first dialog finished", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		_, live := c.streams[1]
		return !live
	})

	// Диалог 2: тот же streamID ПОСЛЕ завершения первого — новый стрим
	// и новый декодер (старое состояние освобождено).
	firstBytes := sink.playReaderBytes.Load()
	c.startTTSOpus(1, "audio/opus")
	c.mu.Lock()
	secondOpus := c.streams[1].opus
	started := c.streams[1].started
	c.mu.Unlock()
	if !started {
		t.Fatal("second dialog stream not started")
	}
	if secondOpus == nil {
		t.Fatal("second dialog must have fresh opus state")
	}

	// Кадры второго диалога декодируются новым состоянием (pump асинхронен).
	for _, f := range opusStreamFrames(1, audio, 2) {
		c.handleAudioChunk(1, f)
	}
	waitFor(t, "second dialog produced PCM", func() bool {
		return sink.playReaderBytes.Load() > firstBytes
	})
	// Завершаем второй диалог (garbage collection состояния).
	c.handleStreamControl(uniproxy.StreamControlPayload{
		Kind: uniproxy.StreamControlKindClose, Reason: uniproxy.CloseReasonOK, StreamID: 1,
	})
	waitFor(t, "second dialog finished", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		_, live := c.streams[1]
		return !live
	})
}

// T26: Coordinator.Close() останавливает активное Opus-воспроизведение
// и удаляет стрим (даже если playback уже не в карте).
func TestOpusTTSPlayback_CoordinatorCloseCancels(t *testing.T) {
	c, _, _ := newPipelineCoordinator(t, nil, newFakeVoiceStream(), nil)
	_, _, audio := opusFixture(t)
	c.startTTSOpus(1, "audio/opus")
	for _, f := range opusStreamFrames(1, audio, 3) {
		c.handleAudioChunk(1, f)
	}
	waitFor(t, "stream started", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		st := c.streams[1]
		return st != nil && st.started
	})

	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	waitFor(t, "stream removed after Close", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		_, live := c.streams[1]
		return !live
	})
}

// T19: медленный consumer — handleAudioChunk (readLoop) не блокируется:
// переполненная очередь кадров → drop, вызов быстрый.
func TestOpusTTSPlayback_SlowConsumerNoBlock(t *testing.T) {
	_, _, audio := opusFixture(t)

	// PlayReaderStream «залипает»: читатель не активен → pcmCh полон →
	// pump заблокирован → очередь кадров заполняется → drop.
	block := make(chan struct{})
	stream := newFakeVoiceStream()
	stream.playReaderStreamFunc = func(ctx context.Context, r io.Reader, format string) error {
		<-block // держим читатель в подвешенном состоянии
		return nil
	}
	var logBuf bytes.Buffer
	c := NewCoordinator(nil, &testAudio{vol: 50}, stream, nil, log.New(&logBuf, "", 0))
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

	// ~20000 пакетов (≈1.2 МБ opus > бюджета 512 КБ) при зависшем
	// потребителе: handleAudioChunk не блокируется (bounded бюджет +
	// контролируемая перегрузка, 12.3.1 §1).
	start := time.Now()
	for _, f := range opusStreamFrames(1, audio, 20000) {
		c.handleAudioChunk(1, f)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("handleAudioChunk blocked on budget overflow: %v", elapsed)
	}
	// Перегрузка зафиксирована (контролируемая политика, не молчаливый drop).
	c.mu.Lock()
	overflowed := c.streams[1] != nil && c.streams[1].opus != nil && c.streams[1].opus.Overflowed()
	c.mu.Unlock()
	if !overflowed {
		t.Fatal("expected congestion policy with a stalled consumer")
	}
	close(block)
	c.mu.Lock()
	st := c.streams[1]
	c.mu.Unlock()
	if st != nil {
		st.cancel(context.Canceled)
	}
}

// T24: два последовательных ответа — второй воспроизводится после первого.
func TestOpusTTSPlayback_TwoSequentialAnswers(t *testing.T) {
	c, _, _ := newPipelineCoordinator(t, nil, newFakeVoiceStream(), nil)
	_, _, audio := opusFixture(t)

	c.startTTSOpus(1, "audio/opus")
	for _, f := range opusStreamFrames(1, audio, 2) {
		c.handleAudioChunk(1, f)
	}
	c.handleStreamControl(uniproxy.StreamControlPayload{
		Kind: uniproxy.StreamControlKindClose, Reason: uniproxy.CloseReasonOK, StreamID: 1,
	})
	waitFor(t, "first answer finished", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		_, live := c.streams[1]
		return !live
	})

	// Второй ответ на новом StreamId.
	c.startTTSOpus(2, "audio/opus")
	for _, f := range opusStreamFrames(2, audio, 2) {
		c.handleAudioChunk(2, f)
	}
	waitFor(t, "second answer started", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		st := c.streams[2]
		return st != nil && st.started
	})
	c.handleStreamControl(uniproxy.StreamControlPayload{
		Kind: uniproxy.StreamControlKindClose, Reason: uniproxy.CloseReasonOK, StreamID: 2,
	})
	waitFor(t, "second answer finished", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		_, live := c.streams[2]
		return !live
	})
}

// T28: ошибка декодирования (полностью мусорные кадры) не вызывает
// deadlock readLoop — feed продолжает работать.
func TestOpusTTSPlayback_GarbageNoDeadlock(t *testing.T) {
	c, _, _ := newPipelineCoordinator(t, nil, newFakeVoiceStream(), nil)
	c.startTTSOpus(1, "audio/opus")
	waitFor(t, "stream started", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		st := c.streams[1]
		return st != nil && st.started
	})

	// Мусорные «кадры» без OggS — парсер пересинхронизируется, ошибки
	// не блокируют ни readLoop, ни pump.
	start := time.Now()
	for i := 0; i < 200; i++ {
		c.handleAudioChunk(1, []byte{byte(i), 0x42, 0x43, 0x44})
	}
	if elapsed := time.Since(start); elapsed > 1*time.Second {
		t.Fatalf("readLoop blocked on garbage: %v", elapsed)
	}
	// Поток жив (ждёт валидные данные или EOS).
	c.mu.Lock()
	_, live := c.streams[1]
	c.mu.Unlock()
	if !live {
		t.Fatal("stream died on garbage (should wait for EOS/idle)")
	}
	c.mu.Lock()
	st := c.streams[1]
	c.mu.Unlock()
	if st != nil {
		st.cancel(context.Canceled)
	}
}
