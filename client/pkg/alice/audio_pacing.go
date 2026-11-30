package alice

// Pacing микрофонного аплинка (задача 12.2).
//
// Наблюдение alice-emulator: несколько секунд аудио, отправленные
// значительно быстрее реального времени, дают пустой результат ASR.
// Живой ALSA capture физически ограничен темпом чтения и не требует
// искусственной задержки — pacing применяется ТОЛЬКО к накопленным
// буферам (pre-roll + речь, собранная во время настройки сессии),
// которые иначе ушли бы одним мгновенным burst'ом.

import (
	"context"
	"time"
)

// Clock — подменяемые часы: в тестах используется fake-реализация,
// в production — realClock. Sleep всегда прерывается по ctx.
type Clock interface {
	Now() time.Time
	Since(t time.Time) time.Duration
	Sleep(ctx context.Context, d time.Duration) error
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

func (realClock) Since(t time.Time) time.Duration { return time.Since(t) }

func (realClock) Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// bytesPerMs — скорость S16LE 16 кГц моно (аплинк-формат UniProxy):
// 16000 сэмплов/с × 2 байта = 32000 байт/с = 32 байта/мс.
const bytesPerMs = 32

// pacedAudioChunks разбивает накопленный буфер на чанки
// (10 мс аудио = 320 байт — размер чанка споттера).
func pacedAudioChunks(data []byte, chunkSize int) [][]byte {
	if chunkSize <= 0 {
		chunkSize = 320
	}
	var chunks [][]byte
	for off := 0; off < len(data); off += chunkSize {
		end := off + chunkSize
		if end > len(data) {
			end = len(data)
		}
		chunks = append(chunks, data[off:end])
	}
	return chunks
}

// flushPacedAudio отправляет накопленный аудиобуфер в темпе реального
// времени: после каждого чанка ждём длительность ЭТОГО чанка минус время,
// ушедшее на отправку (clock.Now замеряет elapsed — при медленной сети
// задержка уменьшается, не суммируется). Отмена ctx прерывает отправку.
// Ошибка отправки останавливает цикл (соединение мертво — нет смысла
// продолжать, зависших goroutines не остаётся).
func flushPacedAudio(ctx context.Context, clock Clock, send func([]byte) error, data []byte) error {
	if len(data) == 0 {
		return nil
	}
	chunks := pacedAudioChunks(data, bytesPerMs*10) // 320 байт = 10 мс
	for i, chunk := range chunks {
		start := clock.Now()
		if err := send(chunk); err != nil {
			return err
		}
		if i == len(chunks)-1 {
			return nil // после последнего чанка ждать нечего
		}
		audioMs := time.Duration(len(chunk)/bytesPerMs) * time.Millisecond
		elapsed := clock.Since(start)
		wait := audioMs - elapsed
		if wait > 0 {
			if err := clock.Sleep(ctx, wait); err != nil {
				return err
			}
		}
	}
	return nil
}
