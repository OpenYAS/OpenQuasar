package scoring

import (
	"testing"
	"time"
)

func TestChen14Scorer_PeakAndCooldown(t *testing.T) {
	scorer := NewChen14Scorer(0.50, 0.25, 1000*time.Millisecond, 4)
	now := time.Now()

	// 1. Постепенное нарастание вероятности ниже порога
	hit, _ := scorer.AddPosterior(0.2, now)
	if hit {
		t.Errorf("unexpected hit at low score")
	}
	hit, _ = scorer.AddPosterior(0.3, now.Add(10*time.Millisecond))
	if hit {
		t.Errorf("unexpected hit below threshold")
	}
	hit, _ = scorer.AddPosterior(0.6, now.Add(20*time.Millisecond))
	if hit {
		t.Errorf("unexpected hit below smoothed threshold")
	}

	// 2. Достижение сглаженного порога 0.50
	hit, _ = scorer.AddPosterior(0.9, now.Add(30*time.Millisecond))
	if !hit {
		t.Errorf("expected hit at peak >= 0.50")
	}

	// 3. Во время cooldown повторный триггер заблокирован
	hit, _ = scorer.AddPosterior(0.9, now.Add(100*time.Millisecond))
	if hit {
		t.Errorf("hit must be blocked during cooldown")
	}

	// 4. После истечения cooldown (1200 мс)
	hit, _ = scorer.AddPosterior(0.9, now.Add(1200*time.Millisecond))
	if !hit {
		t.Errorf("expected hit after cooldown expired")
	}
}

func TestDTWMatcher(t *testing.T) {
	// Создаем простой шаблон из 3 векторов размерности 4
	tmpl := [][]float32{
		{1, 0, 0, 0},
		{0, 1, 0, 0},
		{0, 0, 1, 0},
	}
	matcher := NewDTWMatcher(tmpl, 0.20)

	// Идентичная последовательность должна совпасть с расстоянием ~0
	dist, matched := matcher.Match(tmpl)
	if !matched || dist > 0.05 {
		t.Errorf("expected match for identical template, got dist=%f, matched=%v", dist, matched)
	}

	// Противоположная последовательность не должна совпасть
	diff := [][]float32{
		{0, 0, 0, 1},
		{0, 0, 0, 1},
		{0, 0, 0, 1},
	}
	dist, matched = matcher.Match(diff)
	if matched {
		t.Errorf("expected no match for different sequence, got dist=%f", dist)
	}
}

func TestDTWMatcher_Exact128Frames(t *testing.T) {
	tmpl := [][]float32{
		{1, 0, 0, 0},
		{0, 1, 0, 0},
	}
	matcher := NewDTWMatcher(tmpl, 0.50)

	// Test boundary: exactly 128 frames must not panic or go out of bounds
	input128 := make([][]float32, 128)
	for i := range input128 {
		input128[i] = []float32{1, 0, 0, 0}
	}
	_, _ = matcher.Match(input128)

	// Test beyond boundary: 129 frames must be safely rejected
	input129 := make([][]float32, 129)
	for i := range input129 {
		input129[i] = []float32{1, 0, 0, 0}
	}
	dist, matched := matcher.Match(input129)
	if matched || dist != 1.0 {
		t.Fatalf("expected 129 frames to be rejected with dist=1.0, got dist=%f, matched=%v", dist, matched)
	}
}

func TestResetStartsNewSmoothingWindow(t *testing.T) {
	s := NewChen14Scorer(1, 0, time.Second, 16)
	s.AddPosterior(0.1, time.Now())
	s.Reset()
	if _, score := s.AddPosterior(0.8, time.Now()); score != 0.8 {
		t.Fatalf("first score after reset = %v", score)
	}
}
