package wakeword

import (
	"context"
	"fmt"
	"io"
	"time"

	"openquasar/client/adapters"
)

// Enroll — запись сэмплов и построение DTW-шаблонов из дублей.
type Enroll struct {
	stream   adapters.AudioStreamAdapter
	audioSrc func() (<-chan []byte, func())
	store    *Store
	params   FeatureParams
}

// NewEnroll создает enroll-хелпер.
func NewEnroll(stream adapters.AudioStreamAdapter, store *Store, params FeatureParams) *Enroll {
	return &Enroll{stream: stream, store: store, params: params}
}

// SetAudioSource подключает общий источник аудио (например, подписку SpotterEngine.SubscribeAudio).
func (e *Enroll) SetAudioSource(src func() (<-chan []byte, func())) {
	e.audioSrc = src
}

// RecordTake записывает seconds секунд с микрофонов станции в WAV-дубль слова.
// Захват 16 кГц моно — тот же, что у детектора (штатный ALSA multi_capture).
func (e *Enroll) RecordTake(ctx context.Context, word string, seconds int) (string, error) {
	if seconds < 1 {
		seconds = 3
	}
	if seconds > 15 {
		seconds = 15
	}

	targetSamples := e.params.SampleRate * seconds

	// Если подключен общий источник аудио (например, активный SpotterEngine),
	// считываем чанки из него без открытия конкурирующей ALSA-сессии (предотвращает EBUSY).
	if e.audioSrc != nil {
		audioCh, unsub := e.audioSrc()
		defer unsub()

		var samples []int16
		total := 0
		timer := time.NewTimer(time.Duration(seconds)*time.Second + 2*time.Second)
		defer timer.Stop()

	loop:
		for total < targetSamples {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-timer.C:
				if total > 0 {
					break loop
				}
				return "", fmt.Errorf("wakeword: capture timeout")
			case chunk, ok := <-audioCh:
				if !ok {
					if total == 0 {
						return "", fmt.Errorf("wakeword: shared capture closed: %w", io.EOF)
					}
					break loop
				}
				nChunkSamples := len(chunk) / 2
				for i := 0; i < nChunkSamples && total < targetSamples; i++ {
					v := int16(uint16(chunk[i*2]) | uint16(chunk[i*2+1])<<8)
					samples = append(samples, v)
					total++
				}
			}
		}

		n := len(e.store.ListTakes(word)) + 1
		return e.store.SaveTake(word, n, samples, e.params.SampleRate)
	}

	if e.stream == nil || !e.stream.CaptureAvailable() {
		return "", fmt.Errorf("wakeword: audio capture not available")
	}

	capCtx, cancel := context.WithTimeout(ctx, time.Duration(seconds)*time.Second+2*time.Second)
	defer cancel()
	stream, err := e.stream.StartCapture(capCtx, e.params.SampleRate, 1)
	if err != nil {
		return "", fmt.Errorf("wakeword: start capture: %w", err)
	}
	defer stream.Close()

	var samples []int16
	buf := make([]byte, 320) // 160 сэмплов = 10 мс
	total := 0
	for total < targetSamples {
		if _, err := io.ReadFull(stream, buf); err != nil {
			if total > 0 {
				break // успели записать часть — сохраним
			}
			return "", fmt.Errorf("wakeword: capture: %w", err)
		}
		for i := 0; i < 160; i++ {
			v := int16(uint16(buf[i*2]) | uint16(buf[i*2+1])<<8)
			samples = append(samples, v)
		}
		total += 160
	}

	n := len(e.store.ListTakes(word)) + 1
	return e.store.SaveTake(word, n, samples, e.params.SampleRate)
}

// DeleteTake удаляет дубль слова.
func (e *Enroll) DeleteTake(word, name string) error {
	return e.store.DeleteTake(word, name)
}

// maxTemplateFrames — максимальная длительность слова в кадрах (1 секунда).
func (e *Enroll) maxTemplateFrames() int {
	return e.params.FramesPerSecond()
}

// TakeTemplatesErr пересчитывает шаблоны слова из всех его WAV-дублей.
func (e *Enroll) TakeTemplatesErr(word string) ([][][]float32, error) {
	templates := e.takeTemplatesFor(word)
	if len(templates) == 0 {
		return nil, fmt.Errorf("wakeword: all takes for %q were too short or silent", word)
	}
	return templates, nil
}

// TakeTemplates — то же без ошибки (для совместимости).
func (e *Enroll) TakeTemplates(word string) [][][]float32 {
	return e.takeTemplatesFor(word)
}

func (e *Enroll) takeTemplatesFor(word string) [][][]float32 {
	feat := NewFeatures(e.params)
	var templates [][][]float32
	for _, path := range e.store.ListTakes(word) {
		samples, sr, err := readWav(path)
		if err != nil || sr != e.params.SampleRate {
			// Чужая частота несовместима с детектором — пропускаем
			continue
		}
		frames, energies := framesFromSamples(feat, samples)
		trimmedFrames, trimmedEnergies := trimSilence(frames, energies, 20) // тишина: энергия < 20% пика записи
		trimmed := centerOnPeak(trimmedFrames, trimmedEnergies, e.maxTemplateFrames())
		if len(trimmed) < 6 { // слово короче 6 кадров (~120 мс) не бывает
			continue
		}
		templates = append(templates, trimmed)
	}
	return templates
}

// BuildTemplates (legacy) — пересборка шаблонов с сохранением уже имеющихся
// (дозапись). Используется тестами.
func (e *Enroll) BuildTemplates(word string, existing *Word) (int, error) {
	templates := e.takeTemplatesFor(word)
	if existing != nil && existing.Name == word {
		templates = append(existing.Templates, templates...)
	}
	if len(templates) == 0 {
		return 0, fmt.Errorf("wakeword: all takes for %q were too short or silent", word)
	}
	return len(templates), nil
}

// framesFromSamples — последовательность mel-кадров по сэмплам (hop-шаг).
// Возвращает нормализованные кадры и сырые энергии log-mel (до
// нормализации) — последние нужны trimSilence.
func framesFromSamples(feat *Features, samples []int16) ([][]float32, []float32) {
	n := feat.params.FFTSize
	if len(samples) < n {
		return nil, nil
	}
	window := make([]float32, n)
	var frames [][]float32
	var energies []float32
	for start := 0; start+n <= len(samples); start += feat.params.Hop {
		for i := 0; i < n; i++ {
			window[i] = float32(samples[start+i])
		}
		frame, energy := feat.FrameFromSamplesEnergized(window)
		frames = append(frames, frame)
		energies = append(energies, energy)
	}
	return frames, energies
}

// trimSilence обрезает тихие кадры по краям и синхронно обрезает массив энергий (OQ-A17).
// ВАЖНО: работает по энергиям сырого log-mel (до per-frame нормализации) — после нормализации
// все кадры имеют std=1 и порог вырождается. Порог — доля от максимальной энергии
// записи (не медианы: на шумном фоне медиана ≈ энергия речи).
func trimSilence(frames [][]float32, energies []float32, pct float32) ([][]float32, []float32) {
	if len(frames) == 0 || len(frames) != len(energies) {
		return frames, energies
	}
	minE, maxE := energies[0], energies[0]
	for _, e := range energies[1:] {
		if e < minE {
			minE = e
		}
		if e > maxE {
			maxE = e
		}
	}
	if maxE <= minE {
		if maxE <= 0 {
			return nil, nil
		}
		return frames, energies
	}
	th := minE + (maxE-minE)*pct/100
	start, end := 0, len(frames)-1
	for start < len(frames) && energies[start] < th {
		start++
	}
	for end > start && energies[end] < th {
		end--
	}
	if start > end {
		return nil, nil
	}
	return frames[start : end+1], energies[start : end+1]
}

// centerOnPeak — оставляет окно вокруг пика энергии (а не первые кадры):
// пользователь мог начать говорить не сразу после нажатия записи (OQ-A17: синхронизировано с trimmedEnergies).
func centerOnPeak(frames [][]float32, energies []float32, maxLen int) [][]float32 {
	if len(frames) <= maxLen || len(frames) == 0 {
		return frames
	}
	if len(frames) != len(energies) {
		return frames[:maxLen]
	}
	peak := 0
	for i, e := range energies {
		if e > energies[peak] {
			peak = i
		}
	}
	start := peak - maxLen/2
	if start < 0 {
		start = 0
	}
	if start+maxLen > len(frames) {
		start = len(frames) - maxLen
	}
	if start < 0 {
		start = 0
	}
	return frames[start : start+maxLen]
}
