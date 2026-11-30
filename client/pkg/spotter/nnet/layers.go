package nnet

import (
	"math"
)

// SVDFLayer реализует слой Singular Value Decomposition Filter с круговой памятью во времени.
type SVDFLayer struct {
	InDim      int
	Rank       int
	MemDepth   int       // Глубина истории по времени (напр. 8 кадров)
	FeatWeight []float32 // [InDim x Rank]
	TimeWeight []float32 // [MemDepth x Rank]
	Bias       []float32 // [Rank]

	memory  [][]float32
	memHead int
}

func NewSVDFLayer(inDim, rank, memDepth int, featW, timeW, bias []float32) *SVDFLayer {
	mem := make([][]float32, memDepth)
	for i := range mem {
		mem[i] = make([]float32, rank)
	}
	return &SVDFLayer{
		InDim:      inDim,
		Rank:       rank,
		MemDepth:   memDepth,
		FeatWeight: featW,
		TimeWeight: timeW,
		Bias:       bias,
		memory:     mem,
	}
}

// Forward выполняет раздельное вычисление признаков и свертку по времени без выделения памяти.
func (l *SVDFLayer) Forward(input []float32, out []float32) {
	// Сдвигаем круговой указатель времени
	l.memHead = (l.memHead + 1) % l.MemDepth
	zCurrent := l.memory[l.memHead]

	// 1. Проекция признаков: Z_t[r] = sum(input[d] * W_feat[d, r])
	for r := 0; r < l.Rank; r++ {
		var sum float32 = 0.0
		offset := r * l.InDim
		for d := 0; d < l.InDim && d < len(input); d++ {
			sum += input[d] * l.FeatWeight[offset+d]
		}
		zCurrent[r] = sum
	}

	// 2. Свертка по времени: Y_t[r] = sum(W_time[tau, r] * Z_{t-tau}[r]) + Bias[r]
	for r := 0; r < l.Rank && r < len(out); r++ {
		sum := l.Bias[r]
		for tau := 0; tau < l.MemDepth; tau++ {
			histIdx := (l.memHead - tau + l.MemDepth) % l.MemDepth
			wTime := l.TimeWeight[tau*l.Rank+r]
			sum += wTime * l.memory[histIdx][r]
		}
		// ReLU активация
		if sum < 0 {
			sum = 0
		}
		out[r] = sum
	}
}

// DenseLayer реализует полносвязный слой.
type DenseLayer struct {
	InDim   int
	OutDim  int
	Weights []float32 // [InDim x OutDim]
	Bias    []float32 // [OutDim]
}

func NewDenseLayer(inDim, outDim int, w, b []float32) *DenseLayer {
	return &DenseLayer{
		InDim:   inDim,
		OutDim:  outDim,
		Weights: w,
		Bias:    b,
	}
}

func (d *DenseLayer) Forward(input []float32, out []float32) {
	for j := 0; j < d.OutDim && j < len(out); j++ {
		sum := d.Bias[j]
		offset := j * d.InDim
		for i := 0; i < d.InDim && i < len(input); i++ {
			sum += input[i] * d.Weights[offset+i]
		}
		out[j] = sum
	}
}

// ComputeSoftmax рассчитывает вероятности классов с численной стабилизацией.
func ComputeSoftmax(input []float32, out []float32) {
	var maxVal float32 = -math.MaxFloat32
	for _, v := range input {
		if v > maxVal {
			maxVal = v
		}
	}

	var sumExp float32 = 0.0
	for i, v := range input {
		if i < len(out) {
			expVal := float32(math.Exp(float64(v - maxVal)))
			out[i] = expVal
			sumExp += expVal
		}
	}

	if sumExp > 0 {
		invSum := 1.0 / sumExp
		for i := range out {
			out[i] *= invSum
		}
	}
}
