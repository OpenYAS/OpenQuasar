package spotter

import (
	"testing"
	"time"
)

func TestPhoneticSpotter_Silence(t *testing.T) {
	ps := NewPhoneticSpotter("alisa", 1000*time.Millisecond)
	now := time.Now()

	// 100 кадров тишины (низкий уровень энергии)
	silence := make([]float32, 40)
	for i := range silence {
		silence[i] = -25.0
	}

	for i := 0; i < 100; i++ {
		trig, score := ps.ProcessFrame(silence, now.Add(time.Duration(i*10)*time.Millisecond))
		if trig {
			t.Fatalf("silence must not trigger spotter")
		}
		if score > 0.1 {
			t.Fatalf("silence score must be ~0, got %f", score)
		}
	}
}

func TestPhoneticSpotter_AlisaSequence(t *testing.T) {
	ps := NewPhoneticSpotter("alisa", 1000*time.Millisecond)
	now := time.Now()

	// Симулируем фонемы
	frameA := make([]float32, 40)
	for i := range frameA {
		frameA[i] = -15.0
	}
	// /a/: высокая энергия в low (bins 6..14)
	for i := 6; i <= 14; i++ {
		frameA[i] = 2.0
	}

	frameL := make([]float32, 40)
	for i := range frameL {
		frameL[i] = -15.0
	}
	// /l/: энергия в low и mid (bins 8..20)
	for i := 8; i <= 20; i++ {
		frameL[i] = 1.0
	}

	frameI := make([]float32, 40)
	for i := range frameI {
		frameI[i] = -15.0
	}
	// /i/: низкая F1 (bins 2..4) и очень высокая F2 (bins 22..27)
	for i := 2; i <= 4; i++ {
		frameI[i] = 1.5
	}
	for i := 22; i <= 27; i++ {
		frameI[i] = 2.5
	}

	frameS := make([]float32, 40)
	for i := range frameS {
		frameS[i] = -15.0
	}
	// /s/: резкое высокочастотное шипение (bins 28..39), low заглушен
	for i := 28; i <= 39; i++ {
		frameS[i] = 3.5
	}

	curTime := now
	feedFrames := func(frame []float32, count int) bool {
		for i := 0; i < count; i++ {
			trig, _ := ps.ProcessFrame(frame, curTime)
			curTime = curTime.Add(10 * time.Millisecond)
			if trig {
				return true
			}
		}
		return false
	}

	// 1. Несколько кадров фонового шума
	silence := make([]float32, 40)
	for i := range silence {
		silence[i] = -18.0
	}
	feedFrames(silence, 10)

	// 2. /a/ слог: 8 кадров (80 мс)
	if feedFrames(frameA, 8) {
		t.Fatalf("unexpected trigger during A1")
	}

	// 3. /l/ переход: 5 кадров (50 мс)
	if feedFrames(frameL, 5) {
		t.Fatalf("unexpected trigger during L")
	}

	// 4. /i/ гласный: 8 кадров (80 мс)
	if feedFrames(frameI, 8) {
		t.Fatalf("unexpected trigger during I")
	}

	// 5. /s/ согласный: 8 кадров (80 мс)
	if feedFrames(frameS, 8) {
		t.Fatalf("unexpected trigger during S")
	}

	// 6. /a/ заключительный гласный: 6 кадров (60 мс) -> должно сработать!
	triggered := feedFrames(frameA, 6)
	if !triggered {
		t.Fatalf("expected spotter to trigger on complete 'alisa' sequence")
	}
}

func TestPhoneticSpotter_RejectsOtherWords(t *testing.T) {
	ps := NewPhoneticSpotter("alisa", 1000*time.Millisecond)
	now := time.Now()

	// Слово "Привет" (P-R-I-V-E-T): гласный /i/, /e/, без /s/
	frameP := make([]float32, 40)
	frameR := make([]float32, 40)
	frameI := make([]float32, 40)
	frameT := make([]float32, 40)
	for i := range frameP {
		frameP[i] = -12.0
		frameR[i] = -12.0
		frameI[i] = -12.0
		frameT[i] = -12.0
	}
	for i := 6; i <= 14; i++ {
		frameR[i] = 1.0
	}
	for i := 22; i <= 27; i++ {
		frameI[i] = 2.0
	}

	curTime := now
	feed := func(f []float32, n int) bool {
		for i := 0; i < n; i++ {
			if trig, _ := ps.ProcessFrame(f, curTime); trig {
				return true
			}
			curTime = curTime.Add(10 * time.Millisecond)
		}
		return false
	}

	// Подаем "Привет": P (30ms), R (50ms), I (80ms), V (40ms), E (80ms), T (30ms)
	if feed(frameP, 3) || feed(frameR, 5) || feed(frameI, 8) || feed(frameT, 8) {
		t.Fatalf("spotter must not trigger on 'privet'")
	}

	// Слово "Да" (D-A): 1 слог без /s/
	ps.Reset()
	frameA := make([]float32, 40)
	for i := range frameA {
		frameA[i] = -15.0
	}
	for i := 6; i <= 14; i++ {
		frameA[i] = 2.0
	}
	if feed(frameA, 20) {
		t.Fatalf("spotter must not trigger on 'da'")
	}
}

func TestPhoneticSpotter_NoiseFloorAdaptsUpwardAndYandexBounded(t *testing.T) {
	// Start at very low floor, then introduce steady broadband noise/music floor.
	ps := NewPhoneticSpotter("alisa", 100*time.Millisecond)
	now := time.Now()
	quiet := make([]float32, 40)
	for i := range quiet {
		quiet[i] = -23.0
	}
	ps.ProcessFrame(quiet, now)

	steadyNoise := make([]float32, 40)
	for i := range steadyNoise {
		steadyNoise[i] = 12.0
	}
	for i := 1; i <= 120; i++ {
		trig, _ := ps.ProcessFrame(steadyNoise, now.Add(time.Duration(i*10)*time.Millisecond))
		if trig {
			t.Fatalf("steady noise must not trigger")
		}
	}
	ps.mu.RLock()
	nf := ps.noiseFloor
	ps.mu.RUnlock()
	if nf < 5.0 {
		t.Fatalf("expected noiseFloor to adapt upward toward steady noise (12.0), got %.2f", nf)
	}

	// Yandex mode score must never exceed 1.0 (regression for 2.000 bug from PhonemeYA iota).
	py := NewPhoneticSpotter("yandex", 100*time.Millisecond)
	loud := make([]float32, 40)
	for i := 6; i <= 27; i++ {
		loud[i] = 18.0
	}
	for i := 0; i < 40; i++ {
		_, sc := py.ProcessFrame(loud, now.Add(time.Duration(i*10)*time.Millisecond))
		if sc < 0 || sc > 1.0 {
			t.Fatalf("yandex frame score out of [0,1]: %f", sc)
		}
	}
}

func BenchmarkPhoneticSpotter_ProcessFrame(b *testing.B) {
	ps := NewPhoneticSpotter("alisa", 1200*time.Millisecond)
	frame := make([]float32, 40)
	for i := 6; i <= 14; i++ {
		frame[i] = 2.0
	}
	now := time.Now()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ps.ProcessFrame(frame, now.Add(time.Duration(i)*time.Millisecond))
	}
}
