package scoring

import (
	"time"
)

// Chen14Scorer реализует алгоритм сглаживания постериорных вероятностей и детекции пика
// на основе работы Chen et al. (2014) с таймером нечувствительности (cooldown).
type Chen14Scorer struct {
	Threshold    float32
	SubThreshold float32
	Cooldown     time.Duration
	WindowSmooth int

	history     []float32
	head        int
	count       int
	lastTrigger time.Time
	prevSmooth  float32
}

func NewChen14Scorer(threshold, subThreshold float32, cooldown time.Duration, windowSmooth int) *Chen14Scorer {
	if windowSmooth <= 0 {
		windowSmooth = 16
	}
	if cooldown <= 0 {
		cooldown = 1200 * time.Millisecond
	}
	return &Chen14Scorer{
		Threshold:    threshold,
		SubThreshold: subThreshold,
		Cooldown:     cooldown,
		WindowSmooth: windowSmooth,
		history:      make([]float32, windowSmooth),
	}
}

// AddPosterior добавляет постериорную вероятность текущего кадра и проверяет условие срабатывания.
func (s *Chen14Scorer) AddPosterior(prob float32, now time.Time) (activated bool, smoothScore float32) {
	// Добавление в кольцевой буфер сглаживания
	s.history[s.head] = prob
	s.head = (s.head + 1) % s.WindowSmooth
	if s.count < s.WindowSmooth {
		s.count++
	}

	var sum float32 = 0.0
	for i := 0; i < s.count; i++ {
		sum += s.history[i]
	}
	smoothScore = sum / float32(s.count)

	// Проверка периода восстановления (cooldown)
	if !s.lastTrigger.IsZero() && now.Sub(s.lastTrigger) < s.Cooldown {
		s.prevSmooth = smoothScore
		return false, smoothScore
	}

	// Детекция локального максимума выше порога (hit-at-peak)
	if smoothScore >= s.Threshold && (s.prevSmooth <= smoothScore || s.count == 1) {
		s.lastTrigger = now
		// Очищаем буфер, чтобы предотвратить повторный запуск на спаде звука
		s.Reset()
		return true, smoothScore
	}

	s.prevSmooth = smoothScore
	return false, smoothScore
}

// Reset сбрасывает историю сглаживания.
func (s *Chen14Scorer) Reset() {
	s.head = 0
	s.count = 0
	s.prevSmooth = 0
}
