package hardware

// Тесты 10.1: StreamAdapter.PlayReaderStream пробрасывает результат YASS
// PlayReader (включая ошибки превышения лимита SpeechKit) и не повреждает
// данные. Реальный путь YASS→ALSA покрыт тестами модуля YASS; здесь —
// звено адаптера и доставка ошибок наверх.

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/OpenYAS/yass/pkg/hal"

	"openquasar/client/adapters"
)

// fakeStreamAudio — AudioController с реализацией StreamAudioController,
// PlayReader которого читает источник (как настоящий OwnedProcess-копир) и
// возвращает заданную ошибку.
type fakeStreamAudio struct {
	hal.AudioController
	playReaderErr error
}

func (f *fakeStreamAudio) PlayReader(ctx context.Context, r io.Reader, format string) error {
	_, copyErr := io.Copy(io.Discard, r)
	if copyErr != nil {
		return copyErr
	}
	return f.playReaderErr
}

// Ошибка превышения лимита SpeechKit (limitedReadCloser) доходит через
// StreamAdapter.PlayReaderStream до вызывающего — частичное воспроизведение
// не превращается в успех.
func TestPlayReaderStream_PropagatesLimitExceeded(t *testing.T) {
	exceeded := errors.New("speechkit: response exceeded MaxResponseBytes")
	s := NewStreamAdapter(&fakeStreamAudio{playReaderErr: exceeded})

	body := io.NopCloser(strings.NewReader(strings.Repeat("x", 4096)))
	err := s.PlayReaderStream(context.Background(), body, "audio/x-pcm;rate=48000;channels=1")
	if !errors.Is(err, exceeded) {
		t.Fatalf("limit-exceeded error must reach the caller, got %v", err)
	}
}

// Ошибка чтения источника (обрыв сети) тоже пробрасывается.
func TestPlayReaderStream_PropagatesReadError(t *testing.T) {
	sentinel := errors.New("connection reset by peer")
	s := NewStreamAdapter(&fakeStreamAudio{playReaderErr: sentinel})

	body := io.NopCloser(errorReader{sentinel})
	err := s.PlayReaderStream(context.Background(), body, "audio/x-pcm;rate=48000;channels=1")
	if !errors.Is(err, sentinel) {
		t.Fatalf("read error must be propagated, got %v", err)
	}
}

type errorReader struct{ err error }

func (e errorReader) Read([]byte) (int, error) { return 0, e.err }

// Успешный путь: данные полностью переданы в PlayReader, ошибки нет.
func TestPlayReaderStream_SuccessDeliversAllBytes(t *testing.T) {
	var received []byte
	sub := &capturingStreamAudio{capture: func(p []byte) { received = append(received, p...) }}
	s := NewStreamAdapter(sub)

	payload := strings.Repeat("pcm", 1000)
	body := io.NopCloser(strings.NewReader(payload))
	if err := s.PlayReaderStream(context.Background(), body, "audio/x-pcm;rate=48000;channels=1"); err != nil {
		t.Fatal(err)
	}
	if string(received) != payload {
		t.Fatalf("data mismatch: got %d bytes", len(received))
	}
}

type capturingStreamAudio struct {
	hal.AudioController
	capture func(p []byte)
}

func (c *capturingStreamAudio) PlayReader(ctx context.Context, r io.Reader, format string) error {
	buf := make([]byte, 4096)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			c.capture(buf[:n])
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// Отсутствие StreamAudioController у модели — ErrUnsupported (не паника).
// В роли AudioController без streaming-методов используется пустая обёртка
// над nil — type assertion на StreamAudioController не проходит.
type noStreamAudio struct{ hal.AudioController }

func TestPlayReaderStream_Unsupported(t *testing.T) {
	s := NewStreamAdapter(&noStreamAudio{})
	if err := s.PlayReaderStream(context.Background(), strings.NewReader("x"), "f"); !errors.Is(err, adapters.ErrUnsupported) {
		t.Fatalf("expected ErrUnsupported, got %v", err)
	}
}
