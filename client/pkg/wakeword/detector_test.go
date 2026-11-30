package wakeword

import (
	"context"
	"errors"
	"io"
	"math"
	"math/rand"
	"testing"
)

// makeTone генерирует «слово»: короткая последовательность тонов с шумом —
// стабильный во времени сигнал, который DTW обязан узнавать.
func makeTone(freqs []float32, seconds float64, sampleRate int, noise float32) []int16 {
	n := int(seconds * float64(sampleRate))
	out := make([]int16, n)
	for i := 0; i < n; i++ {
		t := float64(i) / float64(sampleRate)
		// Огибающая: нарастание/спад по краям
		env := 1.0
		edge := float64(sampleRate) / 10
		if float64(i) < edge {
			env = float64(i) / edge
		}
		if float64(n-i) < edge {
			env = float64(n-i) / edge
		}
		var v float64
		for k, f := range freqs {
			// Разные частоты в разных третях — «мелодия»
			third := float64(i) * 3 / float64(n)
			if third >= float64(k) && third < float64(k+1) {
				v += math.Sin(2 * math.Pi * float64(f) * t)
			}
		}
		if v == 0 {
			v = math.Sin(2*math.Pi*float64(freqs[0])*t) * 0.5
		}
		out[i] = int16(v * env * 8000)
		if noise > 0 {
			out[i] += int16((rand.Float64()*2 - 1) * float64(noise))
		}
	}
	return out
}

func toFrames(f *Features, samples []int16) [][]float32 {
	frames, _ := framesFromSamples(f, samples)
	return frames
}

func TestFeatures_FrameNormalization(t *testing.T) {
	f := NewFeatures(DefaultFeatureParams())
	loud := make([]float32, 512)
	quiet := make([]float32, 512)
	for i := range loud {
		loud[i] = float32(math.Sin(float64(i)*0.05)) * 20000
		quiet[i] = float32(math.Sin(float64(i)*0.05)) * 500
	}
	fl := f.FrameFromSamples(loud)
	fq := f.FrameFromSamples(quiet)

	// Нормализованные кадры громкого и тихого сигнала должны быть близки:
	// mean ~ 0, std ~ 1.
	for _, fr := range [][]float32{fl, fq} {
		var mean, m2 float64
		for _, v := range fr {
			mean += float64(v)
		}
		mean /= float64(len(fr))
		for _, v := range fr {
			d := float64(v) - mean
			m2 += d * d
		}
		std := math.Sqrt(m2 / float64(len(fr)))
		if math.Abs(mean) > 0.01 || math.Abs(std-1) > 0.01 {
			t.Fatalf("frame not normalized: mean=%f std=%f", mean, std)
		}
	}
}

func TestDTW_IdenticalSequences(t *testing.T) {
	a := make([][]float32, 10)
	for i := range a {
		a[i] = []float32{float32(i), float32(i) * 2}
	}
	d := DTWDistance(a, a, 3)
	if d != 0 {
		t.Fatalf("DTW(a,a) = %f, want 0", d)
	}
}

func TestDTW_SimilarVsDifferent(t *testing.T) {
	f := NewFeatures(DefaultFeatureParams())
	word := toFrames(f, makeTone([]float32{400, 700, 1000}, 1.0, 16000, 50))
	wordNoisy := toFrames(f, makeTone([]float32{400, 700, 1000}, 1.0, 16000, 400))
	other := toFrames(f, makeTone([]float32{1800, 2400, 3000}, 1.0, 16000, 50))
	if len(word) < 6 || len(other) < 6 {
		t.Fatalf("too few frames: word=%d other=%d", len(word), len(other))
	}

	dSame := DTWDistance(word[:10], wordNoisy[:10], 5)
	dDiff := DTWDistance(word[:10], other[:10], 5)
	if dSame >= dDiff {
		t.Fatalf("expected noisy same-word closer (%f) than different (%f)", dSame, dDiff)
	}
}

func TestDetector_SyntheticHit(t *testing.T) {
	params := DefaultFeatureParams()
	f := NewFeatures(params)
	det := NewDetector(params, 2.0)

	// Шаблон слова из эталонного произнесения
	ref := makeTone([]float32{400, 700, 1000}, 1.2, 16000, 30)
	refFrames := toFrames(f, ref)
	if len(refFrames) < 10 {
		t.Fatalf("template too short: %d frames", len(refFrames))
	}
	det.SetWords([]Word{{
		Name: "джарвис", Enabled: true, Sensitivity: 0.8,
		Templates: [][][]float32{refFrames},
	}})

	// Аудио: тишина 1 c → слово (с шумом) → тишина. Feed чанками по 10 мс.
	chunk := make([]byte, 320)
	silence := make([]int16, 16000) // 1 секунда тишины
	hitFound := false
	feed := func(samples []int16) {
		for i := 0; i < len(samples); i += 160 {
			end := i + 160
			if end > len(samples) {
				end = len(samples)
			}
			for j := i; j < end; j++ {
				binaryPut(chunk, j-i, samples[j])
			}
			if hit := det.Feed(chunk); hit != nil && hit.Word == "джарвис" {
				hitFound = true
			}
		}
	}
	feed(silence)
	feed(makeTone([]float32{400, 700, 1000}, 1.2, 16000, 200))
	feed(silence)
	feed(silence) // 3-я секунда тишины: окно запроса должно покрыть слово

	if !hitFound {
		t.Fatal("detector did not fire on synthetic word")
	}
}

func binaryPut(chunk []byte, idx int, v int16) {
	chunk[idx*2] = byte(uint16(v))
	chunk[idx*2+1] = byte(uint16(v) >> 8)
}

func TestDetector_NoFalseHitOnSilence(t *testing.T) {
	params := DefaultFeatureParams()
	f := NewFeatures(params)
	det := NewDetector(params, 2.0)
	ref := toFrames(f, makeTone([]float32{900, 1300}, 1.0, 16000, 30))
	det.SetWords([]Word{{Name: "x", Enabled: true, Sensitivity: 0.9, Templates: [][][]float32{ref}}})

	chunk := make([]byte, 320)
	// 10 секунд тишины (с малым шумом) — срабатываний быть не должно
	rnd := rand.New(rand.NewSource(1))
	for ms := 0; ms < 10000; ms++ {
		for i := 0; i < 160; i++ {
			v := int16(rnd.Float64() * 60)
			binaryPut(chunk, i, v)
		}
		if hit := det.Feed(chunk); hit != nil {
			t.Fatalf("false hit on silence: %+v", hit)
		}
	}
}

func BenchmarkDTWDistance(b *testing.B) {
	params := DefaultFeatureParams()
	f := NewFeatures(params)
	seqA := toFrames(f, makeTone([]float32{400, 700, 1000}, 1.0, 16000, 30))
	seqB := toFrames(f, makeTone([]float32{400, 700, 1000}, 1.0, 16000, 100))
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = DTWDistance(seqA, seqB, 15)
	}
}

func BenchmarkDetector_Feed(b *testing.B) {
	params := DefaultFeatureParams()
	f := NewFeatures(params)
	det := NewDetector(params, 2.0)
	ref := toFrames(f, makeTone([]float32{400, 700, 1000}, 1.0, 16000, 30))
	det.SetWords([]Word{{Name: "test", Enabled: true, Sensitivity: 0.5, Templates: [][][]float32{ref}}})

	chunk := make([]byte, 320)
	for i := 0; i < 160; i++ {
		binaryPut(chunk, i, int16(i*100))
	}
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = det.Feed(chunk)
	}
}

func TestWakewordExactMatchConfidence(t *testing.T) {
	if scoreFromDistance(0, 1) != 1 {
		t.Fatal("exact match should have maximum confidence")
	}
}
func TestDetectorConcurrentTemplateRefresh(t *testing.T) {
	d := NewDetector(DefaultFeatureParams(), 0.1)
	word := Word{Name: "fixture", Enabled: true, Templates: [][][]float32{make([][]float32, 6)}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 1000 {
			d.SetWords([]Word{word})
		}
	}()
	for range 1000 {
		d.Feed(make([]byte, 320))
	}
	<-done
}

func TestClosedSharedCaptureCannotSaveEmptyTake(t *testing.T) {
	e := NewEnroll(nil, nil, DefaultFeatureParams())
	e.SetAudioSource(func() (<-chan []byte, func()) {
		ch := make(chan []byte)
		close(ch)
		return ch, func() {}
	})
	if _, err := e.RecordTake(context.Background(), "fixture", 1); !errors.Is(err, io.EOF) {
		t.Fatalf("closed shared capture: %v", err)
	}
}

func TestResetDiscardsPartialKeyword(t *testing.T) {
	d := NewDetector(DefaultFeatureParams(), 1)
	d.SetWords([]Word{{Name: "fixture", Enabled: true}})
	for range 20 {
		d.Feed(make([]byte, 320))
	}
	d.streak["fixture"] = 1
	d.Reset()
	if d.samplesFed != 0 || d.samplePos != 0 || len(d.streak) != 0 || len(d.Words()) != 1 {
		t.Fatal("stream reset must clear partial audio and retain enrollment")
	}
	for _, frame := range d.frameRing {
		if frame != nil {
			t.Fatal("retained old mel frame")
		}
	}
}
