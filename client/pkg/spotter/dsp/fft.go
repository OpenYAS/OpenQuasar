package dsp

import (
	"math"
)

// RealFFT512 выполняет быстрое преобразование Фурье для 512 вещественных сэмплов
// с предвычисленными тригонометрическими таблицами без выделений памяти в куче.
type RealFFT512 struct {
	bitRev  [256]uint16
	scratch [256]complex64
}

// Both the packed 256-point FFT and real-spectrum reconstruction use
// powers of the same 512th root of unity. Only scratch is frame-specific.
var twiddles = func() (table [256]complex64) {
	for i := range table {
		sin, cos := math.Sincos(-2 * math.Pi * float64(i) / 512)
		table[i] = complex(float32(cos), float32(sin))
	}
	return
}()

func NewRealFFT512() *RealFFT512 {
	fft := &RealFFT512{}
	for i := 0; i < 256; i++ {
		// Битовая реверсия для 256 точек (8 бит)
		var rev uint16
		v := uint16(i)
		for b := 0; b < 8; b++ {
			rev = (rev << 1) | (v & 1)
			v >>= 1
		}
		fft.bitRev[i] = rev
	}
	return fft
}

// ComputePowerSpectrum принимает 512 вещественных сэмплов и записывает 257 бинов мощности в out.
// Гарантирует 0 выделений памяти в куче (0 B/op).
func (f *RealFFT512) ComputePowerSpectrum(samples []float32, out []float32) {
	// 1. Упаковка 512 вещественных значений в 256 комплексных: z[n] = x[2n] + j*x[2n+1]
	for i := 0; i < 256; i++ {
		idx := f.bitRev[i]
		f.scratch[i] = complex(samples[idx*2], samples[idx*2+1])
	}

	// 2. Комплексный FFT Cooley-Tukey Radix-2 (256 точек)
	for step := 1; step < 256; step <<= 1 {
		jump := step << 1
		delta := 256 / jump
		for group := 0; group < step; group++ {
			k := group * delta
			w := twiddles[2*k]
			for i := group; i < 256; i += jump {
				j := i + step
				temp := f.scratch[j] * w
				f.scratch[j] = f.scratch[i] - temp
				f.scratch[i] = f.scratch[i] + temp
			}
		}
	}

	// 3. Распаковка в 257 положительных частотных бинов и вычисление мощности |X[k]|^2
	dc := real(f.scratch[0]) + imag(f.scratch[0])
	out[0] = dc * dc
	for k := 1; k < 256; k++ {
		z1 := f.scratch[k]
		z2 := conj(f.scratch[256-k])

		fEven := (z1 + z2) * 0.5
		fOdd := (z1 - z2) * complex(0, -0.5)

		xk := fEven + twiddles[k]*fOdd
		out[k] = real(xk)*real(xk) + imag(xk)*imag(xk)
	}

	// Бин Найквиста (f_s / 2 = 8000 Гц)
	nyq := real(f.scratch[0]) - imag(f.scratch[0])
	out[256] = nyq * nyq
}

func conj(c complex64) complex64 {
	return complex(real(c), -imag(c))
}
