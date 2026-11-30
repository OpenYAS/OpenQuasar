package dsp

import (
	"math"
	"testing"
)

func TestRealFFT512_PeakDetection(t *testing.T) {
	fft := NewRealFFT512()
	samples := make([]float32, 512)
	power := make([]float32, 257)

	// Генерируем синусоиду 1000 Гц при fs = 16000 Гц
	// k = 1000 / (16000 / 512) = 1000 / 31.25 = 32
	const targetBin = 32
	for n := 0; n < 512; n++ {
		angle := 2.0 * math.Pi * float64(n*targetBin) / 512.0
		samples[n] = float32(math.Sin(angle))
	}

	fft.ComputePowerSpectrum(samples, power)

	maxBin := 0
	var maxVal float32 = -1
	for k := 0; k < 257; k++ {
		if power[k] > maxVal {
			maxVal = power[k]
			maxBin = k
		}
	}

	if maxBin != targetBin {
		t.Errorf("expected spectral peak at bin %d (1000 Hz), got %d (power %f)", targetBin, maxBin, maxVal)
	}
}

func TestMelFilterbank_Extraction(t *testing.T) {
	mfb := NewMelFilterbank(16000, 512, 40, 20.0, 8000.0)
	power := make([]float32, 257)
	power[32] = 100.0 // Пик на 1000 Гц

	logMel := make([]float32, 40)
	mfb.ExtractLogMel(power, logMel)

	hasNonZero := false
	for _, v := range logMel {
		if v != 0 {
			hasNonZero = true
			break
		}
	}
	if !hasNonZero {
		t.Errorf("expected non-zero Log-Mel energies")
	}
}

func TestDSP_ZeroAllocations(t *testing.T) {
	fft := NewRealFFT512()
	mfb := NewMelFilterbank(16000, 512, 40, 20.0, 8000.0)

	samples := make([]float32, 512)
	power := make([]float32, 257)
	logMel := make([]float32, 40)

	allocs := testing.AllocsPerRun(100, func() {
		fft.ComputePowerSpectrum(samples, power)
		mfb.ExtractLogMel(power, logMel)
	})

	if allocs != 0 {
		t.Errorf("expected 0 allocations per run, got %f", allocs)
	}
}

func TestRealFFT512_DCNyquistVsDirectDFT(t *testing.T) {
	fft := NewRealFFT512()
	samples := make([]float32, 512)
	power := make([]float32, 257)

	// Test 1: Constant DC signal x[n] = 2.0
	for n := 0; n < 512; n++ {
		samples[n] = 2.0
	}
	fft.ComputePowerSpectrum(samples, power)

	// Direct DFT at k=0: sum(x[n]) = 512 * 2.0 = 1024; power = 1024^2 = 1048576
	expectedDC := float32(1024.0 * 1024.0)
	if math.Abs(float64(power[0]-expectedDC)) > 1.0 {
		t.Fatalf("DC power mismatch: got %f, want %f", power[0], expectedDC)
	}
	if power[256] > 1e-4 {
		t.Fatalf("Nyquist power for pure DC should be ~0, got %f", power[256])
	}

	// Test 2: Nyquist alternating signal x[n] = (-1)^n * 1.5
	for n := 0; n < 512; n++ {
		if n%2 == 0 {
			samples[n] = 1.5
		} else {
			samples[n] = -1.5
		}
	}
	fft.ComputePowerSpectrum(samples, power)

	// Direct DFT at k=256 (Nyquist): sum(x[n] * (-1)^n) = 512 * 1.5 = 768; power = 768^2 = 589824
	expectedNyq := float32(768.0 * 768.0)
	if math.Abs(float64(power[256]-expectedNyq)) > 1.0 {
		t.Fatalf("Nyquist power mismatch: got %f, want %f", power[256], expectedNyq)
	}
	if power[0] > 1e-4 {
		t.Fatalf("DC power for pure Nyquist should be ~0, got %f", power[0])
	}
}

func BenchmarkRealFFT512(b *testing.B) {
	f := NewRealFFT512()
	var samples [512]float32
	var spectrum [257]float32
	for i := range samples {
		samples[i] = float32(i % 29)
	}
	b.ReportAllocs()
	for b.Loop() {
		f.ComputePowerSpectrum(samples[:], spectrum[:])
	}
}
