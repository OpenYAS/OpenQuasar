package wakeword

import "math"

// DTWDistance вычисляет нормализованную DTW-дистанцию между двумя
// последовательностями mel-кадров (каждый кадр — вектор NumMel).
// Используется полоса Сакоэ-Чибы (±band кадров) для скорости.
// OQ-A29: оптимизировано для 0 аллокаций памяти на стек-буферах.
// Возвращает среднюю стоимость пути; 0 — идентичные последовательности.
func DTWDistance(a, b [][]float32, band int) float32 {
	na, nb := len(a), len(b)
	if na == 0 || nb == 0 {
		return math.MaxFloat32
	}
	if band <= 0 {
		band = na/2 + 1
	}
	if band < nb/2+1 {
		band = nb/2 + 1
	}

	// Двухстрочный DP: prev/cur — стоимости путей до (i, j).
	const inf = math.MaxFloat32 / 4

	var prevStack [128]float32
	var curStack [128]float32
	var prev, cur []float32

	if nb+1 <= len(prevStack) {
		prev = prevStack[:nb+1]
		cur = curStack[:nb+1]
	} else {
		prev = make([]float32, nb+1)
		cur = make([]float32, nb+1)
	}

	prev[0] = 0
	for j := 1; j <= nb; j++ {
		prev[j] = inf
	}
	for i := 1; i <= na; i++ {
		cur[0] = inf
		lo := jLow(i, band)
		hi := jHigh(i, nb, band)
		for j := 1; j <= nb; j++ {
			if j < lo || j > hi {
				cur[j] = inf
				continue
			}
			cost := frameDistance(a[i-1], b[j-1])
			cur[j] = cost + min3(prev[j], cur[j-1], prev[j-1])
		}
		prev, cur = cur, prev
	}
	d := prev[nb]
	if math.IsInf(float64(d), 0) {
		return math.MaxFloat32
	}
	// Нормализация на длину пути (гармоническое среднее длин) —
	// чтобы длинные слова не проигрывали коротким только из-за длины.
	path := float32(na+nb) / 2
	if path < 1 {
		path = 1
	}
	return d / path
}

func jLow(i, band int) int {
	lo := i - band
	if lo < 1 {
		lo = 1
	}
	return lo
}

func jHigh(i, nb, band int) int {
	hi := i + band
	if hi > nb {
		hi = nb
	}
	return hi
}

func min3(a, b, c float32) float32 {
	m := a
	if b < m {
		m = b
	}
	if c < m {
		m = c
	}
	return m
}

// frameDistance — евклидова дистанция между mel-кадрами с разверткой цикла (OQ-A29).
func frameDistance(a, b []float32) float32 {
	var sum float32
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	i := 0
	for ; i+4 <= n; i += 4 {
		d0 := a[i] - b[i]
		d1 := a[i+1] - b[i+1]
		d2 := a[i+2] - b[i+2]
		d3 := a[i+3] - b[i+3]
		sum += d0*d0 + d1*d1 + d2*d2 + d3*d3
	}
	for ; i < n; i++ {
		d := a[i] - b[i]
		sum += d * d
	}
	return float32(math.Sqrt(float64(sum)))
}
