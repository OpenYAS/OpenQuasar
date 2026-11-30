package wakeword

import (
	"math"
	"sync"
	"time"
)

// Word — слово активации с шаблонами и настройками.
type Word struct {
	Name        string        `json:"name"`
	Enabled     bool          `json:"enabled"`
	Sensitivity float32       `json:"sensitivity"` // 0..1 (0.5 = по умолчанию)
	Templates   [][][]float32 `json:"templates"`   // каждый шаблон — последовательность mel-кадров
}

// Hit — срабатывание слова активации.
type Hit struct {
	Word  string  `json:"word"`
	Score float32 `json:"score"` // 0..1, ближе к 1 — увереннее
	At    int64   `json:"at"`    // unix seconds
}

// Detector — DTW-детектор слов активации в реальном времени.
// Скользящее окно mel-кадров сверяется с шаблонами каждого слова;
// два окна подряд выше порога + cooldown → срабатывание.
type Detector struct {
	feat  *Features
	mu    sync.Mutex
	words []Word

	// Мел-кадры: кольцевой буфер сэмплов + окно FFT
	sampleRing []float32 // последние FFTSize сэмплов
	samplePos  int
	samplesFed uint64    // всего сэмплов с начала (для выравнивания по hop)
	windowBuf  []float32 // OQ-A29: переиспользуемый буфер для FFT-окна (без аллокаций)

	// Кольцо mel-кадров
	frameRing   [][]float32
	frameLen    int // сколько кадров хранится (длина анализа)
	validFrames int // число заполненных последних кадров после старта/Reset

	// Состояние детекции
	streak  map[string]int
	lastHit map[string]time.Time

	// Последние срабатывания (для web-панели)
	recentMu       sync.Mutex
	recentHitsList []Hit
}

// NewDetector создает детектор.
func NewDetector(params FeatureParams, analysisSeconds float64) *Detector {
	frameLen := int(float64(params.FramesPerSecond()) * analysisSeconds)
	if frameLen < 8 {
		frameLen = 8
	}
	return &Detector{
		feat:       NewFeatures(params),
		frameLen:   frameLen,
		sampleRing: make([]float32, params.FFTSize),
		windowBuf:  make([]float32, params.FFTSize),
		frameRing:  make([][]float32, frameLen),
		streak:     make(map[string]int),
		lastHit:    make(map[string]time.Time),
	}
}

// SetWords заменяет набор слов (после переобучения/загрузки).
func (d *Detector) SetWords(words []Word) {
	d.mu.Lock()
	d.words = words
	d.streak = make(map[string]int)
	d.mu.Unlock()
}

// Reset clears transient audio and matching progress. Enrolled words and
// the cooldown for previously emitted hits survive a stream discontinuity.
func (d *Detector) Reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.samplesFed, d.samplePos, d.validFrames = 0, 0, 0
	clear(d.sampleRing)
	clear(d.frameRing)
	clear(d.streak)
}

// Words возвращает текущий набор слов.
func (d *Detector) Words() []Word {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]Word, len(d.words))
	copy(out, d.words)
	return out
}

// Feed подает 10-мс чанк PCM16 LE (160 сэмплов, 16 кГц моно) — тот же формат,
// что у SpotterEngine.ProcessChunk. По мере накопления hop-сэмплинга считает
// новые mel-кадры и прогоняет DTW. Возвращает сработавшее слово (или nil).
func (d *Detector) Feed(chunkBytes []byte) *Hit {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.words) == 0 {
		return nil
	}
	n := len(chunkBytes) / 2
	if n == 0 {
		return nil
	}
	for i := 0; i < n; i++ {
		v := int16(uint16(chunkBytes[i*2]) | uint16(chunkBytes[i*2+1])<<8)
		d.sampleRing[d.samplePos] = float32(v)
		d.samplePos = (d.samplePos + 1) % len(d.sampleRing)
		d.samplesFed++
		if d.samplesFed%uint64(d.feat.params.Hop) == 0 {
			if hit := d.onHop(); hit != nil {
				return hit
			}
		}
	}
	return nil
}

// onHop — шаг анализа на каждом hop-границе.
func (d *Detector) onHop() *Hit {
	// OQ-A29: сборка окна без аллокаций через два быстрых вызова copy вместо modulo-цикла
	n := copy(d.windowBuf, d.sampleRing[d.samplePos:])
	copy(d.windowBuf[n:], d.sampleRing[:d.samplePos])

	frame := d.feat.FrameFromSamples(d.windowBuf)
	copy(d.frameRing, d.frameRing[1:])
	d.frameRing[len(d.frameRing)-1] = frame
	if d.validFrames < d.frameLen {
		d.validFrames++
	}

	// До накопления первого полного FFT-окна детекция невозможна.
	if d.samplesFed < uint64(len(d.sampleRing)) {
		return nil
	}

	now := time.Now()
	for _, w := range d.words {
		if !w.Enabled || len(w.Templates) == 0 {
			continue
		}
		// Query строится per-template: дубли имеют разную длительность
		best := float32(math.MaxFloat32)
		for _, tmpl := range w.Templates {
			qLen := len(tmpl)
			if qLen < 6 || qLen > len(d.frameRing) || qLen > d.validFrames {
				continue
			}
			query := d.frameRing[len(d.frameRing)-qLen:]
			dist := DTWDistance(query, tmpl, len(tmpl)/2+2)
			if dist < best {
				best = dist
			}
		}

		threshold := wordThreshold(w.Sensitivity)
		if best <= threshold {
			d.streak[w.Name]++
		} else {
			d.streak[w.Name] = 0
			continue
		}
		// Два окна подряд выше порога + cooldown 3 c
		if d.streak[w.Name] >= 2 && now.Sub(d.lastHit[w.Name]) > 3*time.Second {
			d.lastHit[w.Name] = now
			d.streak[w.Name] = 0
			hit := &Hit{Word: w.Name, Score: scoreFromDistance(best, threshold), At: now.Unix()}
			d.recentMu.Lock()
			d.recentHitsList = append(d.recentHitsList, *hit)
			if len(d.recentHitsList) > 20 {
				d.recentHitsList = d.recentHitsList[len(d.recentHitsList)-20:]
			}
			d.recentMu.Unlock()
			return hit
		}
	}
	return nil
}

// wordThreshold — порог DTW-дистанции из чувствительности (0..1):
// выше чувствительность → выше порог (чаще срабатывает).
func wordThreshold(sensitivity float32) float32 {
	if sensitivity < 0 {
		sensitivity = 0.5
	}
	if sensitivity > 1 {
		sensitivity = 1
	}
	// Калибровка: чистая синтетика 0.4..1.8; живая русская речь того же диктора
	// с коартикуляцией в непрерывной фразе ~2.1..3.6; чужая речь >= 4.0..6.2;
	// музыка/белый шум >= 6.2. Диапазон: 2.0 (строго) .. 4.2 (высокая чувствительность).
	return 2.0 + sensitivity*2.2
}

// scoreFromDistance — нормировка дистанции в 0..1 для UI/webhook.
func scoreFromDistance(dist, threshold float32) float32 {
	if dist == 0 {
		return 1
	}
	if dist < 0 || math.IsInf(float64(dist), 0) {
		return 0
	}
	s := threshold / dist
	if s > 1 {
		s = 1
	}
	return s
}
