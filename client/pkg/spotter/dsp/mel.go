package dsp

import (
	"math"
)

// MelFilterbank преобразует спектр мощности 257 бинов в 40 значений Log-Mel энергий.
type MelFilterbank struct {
	numFilters int
	filterBins [40][2]int    // [startBin, endBin]
	weights    [40][]float32 // Веса треугольных фильтров
}

func NewMelFilterbank(sampleRate, fftSize, numFilters int, fLow, fHigh float64) *MelFilterbank {
	mfb := &MelFilterbank{numFilters: numFilters}
	hzToMel := func(hz float64) float64 { return 2595.0 * math.Log10(1.0+hz/700.0) }
	melToHz := func(mel float64) float64 { return 700.0 * (math.Pow(10.0, mel/2595.0) - 1.0) }

	melLow := hzToMel(fLow)
	melHigh := hzToMel(fHigh)
	melDelta := (melHigh - melLow) / float64(numFilters+1)

	binFreq := float64(sampleRate) / float64(fftSize)
	centerBins := make([]int, numFilters+2)
	for i := 0; i < numFilters+2; i++ {
		hz := melToHz(melLow + float64(i)*melDelta)
		centerBins[i] = int(math.Floor(hz / binFreq))
	}

	for m := 0; m < numFilters; m++ {
		start := centerBins[m]
		center := centerBins[m+1]
		end := centerBins[m+2]
		if end <= start {
			end = start + 1
		}
		if center <= start {
			center = start + 1
		}
		if end <= center {
			end = center + 1
		}

		mfb.filterBins[m] = [2]int{start, end}
		length := end - start + 1
		mfb.weights[m] = make([]float32, length)

		for k := start; k <= end; k++ {
			if k < center {
				mfb.weights[m][k-start] = float32(k-start) / float32(center-start)
			} else {
				mfb.weights[m][k-start] = float32(end-k) / float32(end-center)
			}
		}
	}
	return mfb
}

// ExtractLogMel вычисляет 40 значений Log-Mel энергий без выделений памяти.
func (mfb *MelFilterbank) ExtractLogMel(powerSpectrum []float32, out []float32) {
	const epsilon = 1e-10
	for m := 0; m < mfb.numFilters && m < len(out); m++ {
		start := mfb.filterBins[m][0]
		end := mfb.filterBins[m][1]
		w := mfb.weights[m]

		var sum float32 = 0.0
		for k := start; k <= end && k < len(powerSpectrum); k++ {
			sum += powerSpectrum[k] * w[k-start]
		}
		if sum < epsilon {
			sum = epsilon
		}
		out[m] = float32(math.Log(float64(sum)))
	}
}
