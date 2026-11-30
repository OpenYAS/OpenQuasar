package scoring

import (
	"math"
)

// DTWMatcher реализует сопоставление акустических траекторий методом Dynamic Time Warping
// для произвольных пользовательских фраз активации.
type DTWMatcher struct {
	Template  [][]float32 // Опорная последовательность кадров [T x 40]
	Threshold float32     // Порог максимального расстояния (напр. 0.25)
	dp        [][]float32
}

func NewDTWMatcher(template [][]float32, threshold float32) *DTWMatcher {
	if threshold <= 0 {
		threshold = 0.25
	}
	tLen := len(template)
	dp := make([][]float32, tLen+1)
	for i := range dp {
		dp[i] = make([]float32, 129) // 128 frames plus the empty-prefix column
	}
	return &DTWMatcher{
		Template:  template,
		Threshold: threshold,
		dp:        dp,
	}
}

// Match вычисляет нормированное расстояние DTW между шаблоном и поданным скользящим окном.
func (m *DTWMatcher) Match(input [][]float32) (dist float32, matched bool) {
	n := len(m.Template)
	p := len(input)
	if n == 0 || p == 0 || p > 128 {
		return 1.0, false
	}

	// Инициализация таблицы DP
	for i := 0; i <= n; i++ {
		for j := 0; j <= p; j++ {
			m.dp[i][j] = math.MaxFloat32
		}
	}
	m.dp[0][0] = 0

	for i := 1; i <= n; i++ {
		tVec := m.Template[i-1]
		for j := 1; j <= p; j++ {
			iVec := input[j-1]
			cost := cosineDistance(tVec, iVec)

			minPrev := m.dp[i-1][j]
			if m.dp[i][j-1] < minPrev {
				minPrev = m.dp[i][j-1]
			}
			if m.dp[i-1][j-1] < minPrev {
				minPrev = m.dp[i-1][j-1]
			}

			m.dp[i][j] = cost + minPrev
		}
	}

	totalCost := m.dp[n][p]
	normDist := totalCost / float32(n+p)
	return normDist, normDist <= m.Threshold
}

func cosineDistance(a, b []float32) float32 {
	var dot, normA, normB float32
	for k := 0; k < len(a) && k < len(b); k++ {
		dot += a[k] * b[k]
		normA += a[k] * a[k]
		normB += b[k] * b[k]
	}
	if normA <= 0 || normB <= 0 {
		return 1.0
	}
	denom := float32(math.Sqrt(float64(normA)) * math.Sqrt(float64(normB)))
	sim := dot / denom
	return 1.0 - sim
}
