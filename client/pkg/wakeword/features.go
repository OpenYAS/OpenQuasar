// Package wakeword — свои слова активации для OpenQuasar: запись сэмплов
// микрофонами станции, DTW-шаблоны на mel-признаках, детектор в реальном
// времени и web-панель управления. Реализация полностью своя (без внешних
// весов и моделей) и работает поверх аудио-захвата OpenQuasar.
package wakeword

import (
	"math"

	"openquasar/client/pkg/spotter/dsp"
)

// FeatureParams — параметры mel-признаков детектора.
type FeatureParams struct {
	SampleRate int     // 16000
	FFTSize    int     // 512 (32 мс окно)
	Hop        int     // 320 сэмплов (20 мс) — шаг между кадрами
	NumMel     int     // 40 мел-фильтров
	FMin       float64 // 80 Гц
	FMax       float64 // 7600 Гц
}

// DefaultFeatureParams — дефолтные параметры признаков.
func DefaultFeatureParams() FeatureParams {
	return FeatureParams{
		SampleRate: 16000,
		FFTSize:    512,
		Hop:        320,
		NumMel:     40,
		FMin:       80,
		FMax:       7600,
	}
}

// FrameFramesPerSecond — кадров mel-признаков в секунде аудио.
func (p FeatureParams) FramesPerSecond() int { return p.SampleRate / p.Hop }

// Features извлекает нормализованные log-mel вектора из PCM16-сэмплов.
// Нормализация каждого кадра (вычет среднего, деление на СКО) делает
// DTW-дистанцию устойчивой к громкости произнесения.
type Features struct {
	params FeatureParams
	fft    *dsp.RealFFT512
	mel    *dsp.MelFilterbank
	spec   []float32
	feat   []float32
}

// NewFeatures создает экстрактор признаков.
func NewFeatures(params FeatureParams) *Features {
	return &Features{
		params: params,
		fft:    dsp.NewRealFFT512(),
		mel:    dsp.NewMelFilterbank(params.SampleRate, params.FFTSize, params.NumMel, params.FMin, params.FMax),
		spec:   make([]float32, params.FFTSize/2+1),
		feat:   make([]float32, params.NumMel),
	}
}

// FrameFromSamples считает один нормализованный log-mel кадр из окна сэмплов.
// Окно должно быть длиной params.FFTSize.
func (f *Features) FrameFromSamples(window []float32) []float32 {
	frame, _ := f.FrameFromSamplesEnergized(window)
	return frame
}

// FrameFromSamplesEnergized — то же, но возвращает и сырую энергию кадра
// (среднее log-mel ДО нормализации) — для trimSilence: после нормализации
// все кадры имеют std=1 и перестают отличать тишину от речи.
func (f *Features) FrameFromSamplesEnergized(window []float32) ([]float32, float32) {
	f.fft.ComputePowerSpectrum(window, f.spec)
	// Энергетическая нормализация спектра до мел: FFT512 на тихом сигнале
	// дает очень малые значения — масштабируем в разумный диапазон.
	scale := float32(1 << 20)
	for i := range f.spec {
		f.spec[i] *= scale
	}
	f.mel.ExtractLogMel(f.spec, f.feat)

	// Нормализация кадра: mean 0, std 1 (если кадр почти тишина — вернем нули).
	var mean, m2 float64
	n := float64(len(f.feat))
	for _, v := range f.feat {
		mean += float64(v)
	}
	energy := float32(mean) // сырая энергия log-mel (до нормализации)
	mean /= n
	for _, v := range f.feat {
		d := float64(v) - mean
		m2 += d * d
	}
	std := math.Sqrt(m2 / n)
	out := make([]float32, len(f.feat))
	if std < 1e-6 {
		return out, float32(energy) // тишина: нулевой кадр
	}
	inv := float32(1 / std)
	for i, v := range f.feat {
		out[i] = (v - float32(mean)) * inv
	}
	return out, energy
}
