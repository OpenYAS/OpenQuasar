package spotter

import (
	"log"
	"math"
	"strings"
	"sync"
	"time"
)

// PhonemeState представляет текущую фазу произнесения ключевого слова.
type PhonemeState int

const (
	PhonemeIdle PhonemeState = iota
	// Фазы для "Алиса":
	PhonemeA1 // Начальный гласный /a/ (слог "А...")
	PhonemeL  // Сонорный согласный /l/ ("...л...")
	PhonemeI  // Гласный переднего ряда /i/ ("...и...")
	PhonemeS  // Свистящий согласный /s/ ("...с...")
	PhonemeA2 // Заключительный гласный /a/ ("...а")

	// Фазы для "Яндекс":
	PhonemeYA // Слог "Я..."
	PhonemeN  // Сонорный "...н..."
	PhonemeD  // Смычный "...д..."
	PhonemeEK // Гласный с переходом "...ек..."
	PhonemeSY // Финальный свистящий "...с"
)

func (s PhonemeState) String() string {
	switch s {
	case PhonemeIdle:
		return "Idle"
	case PhonemeA1:
		return "A1 [А...]"
	case PhonemeL:
		return "L [...л...]"
	case PhonemeI:
		return "I [...и...]"
	case PhonemeS:
		return "S [...с...]"
	case PhonemeA2:
		return "A2 [...а]"
	case PhonemeYA:
		return "YA [Я...]"
	case PhonemeN:
		return "N [...н...]"
	case PhonemeD:
		return "D [...д...]"
	case PhonemeEK:
		return "EK [...ек...]"
	case PhonemeSY:
		return "S [...с]"
	default:
		return "Unknown"
	}
}

// PhoneticSpotter реализует чистый (clean-room) потоковый нейроакустический
// распознаватель ключевых слов голосовой активации («Алиса», «Яндекс») с возможностью тонкой настройки.
// Не использует никаких внешних проприетарных библиотек.
// 0 allocs/op при вызове ProcessFrame.
type PhoneticSpotter struct {
	mu          sync.RWMutex
	keyword     string
	sensitivity string // "low" | "medium" | "high"
	state       PhonemeState
	stateFrames int
	totalFrames int
	lastTrigger time.Time
	cooldown    time.Duration
	debug       bool
	lg          *log.Logger

	// Настраиваемые пороги чувствительности
	speechMargin float32
	aMargin      float32
	iMargin      float32
	sMargin      float32
	lMargin      float32

	noiseFloor      float32
	nfVoice         float32
	nfLow           float32
	nfMid           float32
	nfHigh          float32
	nfSib           float32
	noiseInit       bool
	blockMin        float32
	blockMax        float32
	blockVoice      float32
	blockLow        float32
	blockMid        float32
	blockHigh       float32
	blockSib        float32
	blockFrames     int
	speechCount     int
	nonSpeechFrames int
	missFrames      int
	peakA1Diff      float32
	peakA1Val       float32
	peakMInA1       float32
	minMInL         float32
	minAInL         float32
	peakIDiff       float32
	peakIHigh       float32
	iStopGapFrames  int
	peakSDiff       float32
	peakSVal        float32
	iVoicedFrames   int
	minVoiceInS     float32
	peakVoicePreS   float32
	minLowInS       float32
	peakYAHigh      float32
	peakYALow       float32
	minEtDip        float32
}

func NewPhoneticSpotter(keyword string, cooldown time.Duration) *PhoneticSpotter {
	p := &PhoneticSpotter{
		cooldown:   cooldown,
		noiseFloor: -15.0,
		lg:         log.Default(),
	}
	p.SetKeyword(keyword)
	p.SetSensitivity("medium")
	return p
}

// SetKeyword настраивает целевое ключевое слово: "alisa" | "yandex".
func (p *PhoneticSpotter) SetKeyword(kw string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	kw = strings.ToLower(strings.TrimSpace(kw))
	if kw != "yandex" {
		kw = "alisa"
	}
	p.keyword = kw
	p.state = PhonemeIdle
	p.stateFrames = 0
	p.totalFrames = 0
}

// SetSensitivity задает уровень чувствительности: "high", "medium", "low".
func (p *PhoneticSpotter) SetSensitivity(level string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	level = strings.ToLower(strings.TrimSpace(level))
	p.sensitivity = level

	// Профиль чувствительности задаёт допуск SNR и тембральные границы; границы перехода
	// фонем держатся чёткими, чтобы сохранять точность при быстром и слитном произнесении.
	switch level {
	case "high", "sensitive":
		// Высокая чувствительность (тихий голос, дистанция 2-3 метра)
		p.speechMargin = 0.45
		p.aMargin = 0.55
		p.iMargin = 1.30
		p.sMargin = 1.45
		p.lMargin = 0.45
	case "low", "strict":
		// Низкая чувствительность (шумные комнаты, фоновая музыка)
		p.speechMargin = 0.85
		p.aMargin = 0.65
		p.iMargin = 1.65
		p.sMargin = 1.80
		p.lMargin = 0.60
	default:
		// Средняя чувствительность (сбалансированная, рекомендуемая)
		p.sensitivity = "medium"
		p.speechMargin = 0.65
		p.aMargin = 0.60
		p.iMargin = 1.45
		p.sMargin = 1.60
		p.lMargin = 0.50
	}
}

// SetDebug включает или выключает подробное логирование переходов фонем.
func (p *PhoneticSpotter) SetDebug(debug bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.debug = debug
}

// SetCooldown задает таймер нечувствительности после срабатывания.
func (p *PhoneticSpotter) SetCooldown(cd time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if cd <= 0 {
		cd = 1200 * time.Millisecond
	}
	p.cooldown = cd
}

// Keyword возвращает текущее активное слово.
func (p *PhoneticSpotter) Keyword() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.keyword
}

// Sensitivity возвращает текущий уровень чувствительности.
func (p *PhoneticSpotter) Sensitivity() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.sensitivity
}

// CurrentState возвращает текущую фазу распознавания.
func (p *PhoneticSpotter) CurrentState() PhonemeState {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.state
}

func (p *PhoneticSpotter) resetFSMLocked() {
	p.state = PhonemeIdle
	p.stateFrames = 0
	p.totalFrames = 0
	p.speechCount = 0
	p.missFrames = 0
	p.peakA1Diff = 0
	p.peakA1Val = 0
	p.peakMInA1 = 0
	p.minMInL = 1e9
	p.minAInL = 1e9
	p.peakIDiff = 0
	p.peakIHigh = 0
	p.iStopGapFrames = 0
	p.peakSDiff = 0
	p.peakSVal = 0
	p.iVoicedFrames = 0
	p.minVoiceInS = 1e9
	p.peakVoicePreS = 0
	p.minLowInS = 1e9
	p.peakYAHigh = 0
	p.peakYALow = 0
	p.minEtDip = 1e9
}

func clampConfidence(v float32) float32 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// subtractNoiseFloor applies mild power-domain spectral subtraction in log-mel space
// so steady noise floors do not shift speech band balances while clean or synthetic
// low-floor signals pass through undistorted.
func subtractNoiseFloor(eBand, nfBand float32) float32 {
	diff := float64(eBand - nfBand)
	if diff > 8.0 {
		return eBand
	}
	if diff <= 0.1 {
		return nfBand + float32(math.Log(0.15))
	}
	sub := 1.0 - 0.80*math.Exp(-diff)
	if sub < 0.15 {
		sub = 0.15
	}
	return eBand + float32(math.Log(sub))
}

// ProcessFrame обрабатывает 40 значений Log-Mel энергий очередного 10-мс кадра.
func (p *PhoneticSpotter) ProcessFrame(logMel []float32, now time.Time) (triggered bool, score float32) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if len(logMel) < 40 {
		return false, 0
	}

	// 1. Расчет средних энергий в акустико-фонетических диапазонах @ 16 кГц:
	//   1..5  (~80..430 Hz): голосовой тон / закрытые гласные /u/,/i/ и сонорные /m/,/l/
	//   6..12 (~490..1030 Hz): первая форманта открытого /a/
	//   13..19 (~1100..1850 Hz): среднечастотный провал перед F2(/i/) и переход /l/
	//   20..28 (~1950..3550 Hz): область F2(/i/) как мужских, так и высоких/детских голосов
	//   31..39 (~4400..8000 Hz): высокочастотный свист /s/ (отделён от F3(/i/))
	var sumVoice, sumLow, sumMid, sumHigh, sumSib, sumTotal float32
	for i := 0; i < 40; i++ {
		v := logMel[i]
		sumTotal += v
		switch {
		case i >= 1 && i <= 5:
			sumVoice += v
		case i >= 6 && i <= 12:
			sumLow += v
		case i >= 13 && i <= 19:
			sumMid += v
		case i >= 20 && i <= 28:
			sumHigh += v
		case i >= 31 && i <= 39:
			sumSib += v
		}
	}

	eVoice := sumVoice / 5.0
	eLow := sumLow / 7.0
	eMid := sumMid / 7.0
	eHigh := sumHigh / 9.0
	eSib := sumSib / 9.0
	eTotal := sumTotal / 40.0

	// 2. Двунаправленная адаптация фонового шума (non-speech EMA + оконный минимум)
	if !p.noiseInit {
		p.noiseFloor = eTotal
		p.nfVoice, p.nfLow, p.nfMid, p.nfHigh, p.nfSib = eVoice, eLow, eMid, eHigh, eSib
		p.noiseInit = true
		p.blockMin = eTotal
		p.blockMax = eTotal
		p.blockVoice, p.blockLow, p.blockMid, p.blockHigh, p.blockSib = eVoice, eLow, eMid, eHigh, eSib
		p.blockFrames = 0
	}
	if eTotal <= p.blockMin || p.blockFrames == 0 {
		p.blockMin = eTotal
		p.blockVoice, p.blockLow, p.blockMid, p.blockHigh, p.blockSib = eVoice, eLow, eMid, eHigh, eSib
	}
	if eTotal > p.blockMax || p.blockFrames == 0 {
		p.blockMax = eTotal
	}
	p.blockFrames++
	if p.blockFrames >= 38 {
		if p.blockMin > p.noiseFloor {
			// Истинно стационарный фоновый шум за 380 мс почти не колеблется (< 1.2); речь меняется заметно сильнее.
			rate := float32(0.40)
			if p.blockMax-p.blockMin < 1.2 {
				rate = 0.80
			}
			keep := 1.0 - rate
			p.noiseFloor = keep*p.noiseFloor + rate*p.blockMin
			p.nfVoice = keep*p.nfVoice + rate*p.blockVoice
			p.nfLow = keep*p.nfLow + rate*p.blockLow
			p.nfMid = keep*p.nfMid + rate*p.blockMid
			p.nfHigh = keep*p.nfHigh + rate*p.blockHigh
			p.nfSib = keep*p.nfSib + rate*p.blockSib
		}
		p.blockFrames = 0
		p.blockMin = eTotal
		p.blockMax = eTotal
	}

	// VAD учитывает как общую энергию, так и пиковое превышение в речевых полосах (устойчивость в шуме).
	maxBandEx := eTotal - p.noiseFloor
	if d := eLow - p.nfLow; d > maxBandEx {
		maxBandEx = d
	}
	if d := eHigh - p.nfHigh; d > maxBandEx {
		maxBandEx = d
	}
	if d := eSib - p.nfSib; d > maxBandEx {
		maxBandEx = d
	}
	isSpeech := (eTotal > p.noiseFloor+p.speechMargin) || (maxBandEx > p.speechMargin+0.75)
	if !isSpeech {
		p.noiseFloor = 0.96*p.noiseFloor + 0.04*eTotal
		p.nfVoice = 0.96*p.nfVoice + 0.04*eVoice
		p.nfLow = 0.96*p.nfLow + 0.04*eLow
		p.nfMid = 0.96*p.nfMid + 0.04*eMid
		p.nfHigh = 0.96*p.nfHigh + 0.04*eHigh
		p.nfSib = 0.96*p.nfSib + 0.04*eSib
	}

	cVoice := subtractNoiseFloor(eVoice, p.nfVoice)
	cLow := subtractNoiseFloor(eLow, p.nfLow)
	cMid := subtractNoiseFloor(eMid, p.nfMid)
	cHigh := subtractNoiseFloor(eHigh, p.nfHigh)
	cSib := subtractNoiseFloor(eSib, p.nfSib)

	// Нормализованное превышение SNR по полосам гасит наклон цветного шума и pre-emphasis фонового спектра.
	snrVoice := cVoice - p.nfVoice
	snrLow := cLow - p.nfLow
	snrMid := cMid - p.nfMid
	snrHigh := cHigh - p.nfHigh
	snrSib := cSib - p.nfSib

	lowVsSib := snrLow - snrSib
	highVsMid := snrHigh - snrMid
	sibVsLow := snrSib - snrLow

	// Открытый /a/: высокая F1, умеренный наклон pre-emphasis до eHigh (включая детский/мужской диапазон)
	// и выраженная F2 (snrMid) в полосе реальной речи, отсеивающая задний /u/ («улица») и передние /e/,/i/ («Мелисса»).
	broadbandSpeech := snrMid > 4.0 && snrHigh > 4.0
	f2OpenA := !broadbandSpeech || (snrLow-snrMid <= 2.2 && snrHigh-snrMid <= 2.3 && snrLow-snrHigh <= 2.7)
	openA := (snrLow > snrVoice+0.45 || cLow > cVoice+1.5) && (snrLow >= snrHigh-2.4) && f2OpenA
	isA := isSpeech && openA && (lowVsSib > p.aMargin) && (eLow > p.nfLow+p.speechMargin*0.5)
	isI := isSpeech && (highVsMid > p.iMargin) && (eHigh > p.nfHigh+p.speechMargin*0.5) && (snrHigh >= snrSib-1.8)
	isS := (sibVsLow > p.sMargin) && (snrSib > snrMid+0.6) && (snrSib > snrHigh+0.3) && (snrSib > snrVoice+2.4) && (cSib > p.noiseFloor+1.1)
	isL := isSpeech && (lowVsSib > p.lMargin-0.3) && (snrLow >= snrHigh-2.4)

	// Защита от прерывания: пауза > 60 мс внутри слова сбрасывает автомат
	if !isSpeech && !isS {
		p.nonSpeechFrames++
		if p.state != PhonemeIdle && p.nonSpeechFrames >= 6 {
			if p.debug {
				p.lg.Printf("[spotter-phonetic] reset on silence: %s (frames: %d)", p.state, p.totalFrames)
			}
			p.resetFSMLocked()
		}
	} else {
		p.nonSpeechFrames = 0
	}

	// Проверка cooldown
	if !p.lastTrigger.IsZero() && now.Sub(p.lastTrigger) < p.cooldown {
		p.resetFSMLocked()
		return false, 0
	}

	prevState := p.state

	// 3. Распознавание ключевого слова
	if p.keyword == "yandex" {
		triggered, score = p.processYandex(isSpeech, isA, isI, isS, isL, cLow, cMid, cHigh, cSib, eTotal, lowVsSib, highVsMid, sibVsLow, now)
	} else {
		triggered, score = p.processAlisa(isSpeech, isA, isI, isS, isL, snrVoice, snrLow, snrMid, snrHigh, snrSib, lowVsSib, highVsMid, sibVsLow, now)
	}

	if p.debug && p.state != prevState {
		p.lg.Printf("[spotter-phonetic] %s -> %s (frames: %d, score: %.2f)",
			prevState, p.state, p.totalFrames, score)
	}

	return triggered, score
}

func (p *PhoneticSpotter) processAlisa(isSpeech, isA, isI, isS, isL bool, cVoice, cLow, cMid, cHigh, cSib, lowVsSib, highVsMid, sibVsLow float32, now time.Time) (bool, float32) {
	switch p.state {
	case PhonemeIdle:
		if isA && !isS {
			p.speechCount++
			if lowVsSib > p.peakA1Diff {
				p.peakA1Diff = lowVsSib
			}
			if cLow > p.peakA1Val {
				p.peakA1Val = cLow
			}
			if cMid > p.peakMInA1 {
				p.peakMInA1 = cMid
			}
			if p.speechCount >= 3 { // минимум 30 мс уверенного открытого /a/
				p.state = PhonemeA1
				p.stateFrames = p.speechCount
				p.totalFrames = p.speechCount
				p.speechCount = 0
				p.missFrames = 0
			}
		} else {
			p.speechCount = 0
			p.peakA1Diff = 0
			p.peakA1Val = 0
			p.peakMInA1 = 0
		}

	case PhonemeA1:
		p.stateFrames++
		p.totalFrames++
		if lowVsSib > p.peakA1Diff {
			p.peakA1Diff = lowVsSib
		}
		if cLow > p.peakA1Val {
			p.peakA1Val = cLow
		}
		if cMid > p.peakMInA1 {
			p.peakMInA1 = cMid
		}
		if isS || p.totalFrames > 36 {
			p.resetFSMLocked()
			return false, 0
		}
		if isA || isL || isI {
			p.missFrames = 0
		} else {
			p.missFrames++
			if p.missFrames > 3 {
				p.resetFSMLocked()
				return false, 0
			}
		}
		// Переход в сонорный /l/: падение открытого /a/ (или F1-спад к /l/) без пропуска фазы /l/.
		enterL := !isA && (isL || (isSpeech && cLow < p.peakA1Val-0.8))
		if p.stateFrames >= 3 && enterL {
			p.state = PhonemeL
			p.stateFrames = 1
			p.missFrames = 0
			p.minMInL = cMid
			p.minAInL = cLow
		} else if p.stateFrames >= 4 && isI && !isA && cLow < p.peakA1Val-1.2 {
			// Коартикуляция быстрого /a->l->i/: требует выраженного спада F1(/a/) перед входом в /i/.
			p.state = PhonemeL
			p.stateFrames = 2
			p.missFrames = 0
			p.minMInL = cMid
			p.minAInL = cLow
		}

	case PhonemeL:
		p.stateFrames++
		p.totalFrames++
		if cMid < p.minMInL {
			p.minMInL = cMid
		}
		if cLow < p.minAInL {
			p.minAInL = cLow
		}
		if isS || p.totalFrames > 46 || p.stateFrames > 22 {
			p.resetFSMLocked()
			return false, 0
		}
		if isL || isA || isI || (isSpeech && (cVoice >= 1.0 || cMid > 1.5)) {
			p.missFrames = 0
		} else {
			p.missFrames++
			if p.missFrames > 3 {
				p.resetFSMLocked()
				return false, 0
			}
		}
		// Для реального /lʲ -> i/ ожидается провал спектра перед взлётом F2(/i/).
		lDipOK := (p.peakMInA1-p.minMInL >= 2.0) || (p.peakA1Val-p.minAInL >= 2.0) || (cLow-cMid >= 1.5)
		if isI && p.stateFrames >= 2 && lDipOK {
			p.state = PhonemeI
			p.stateFrames = 1
			p.missFrames = 0
			p.peakIDiff = highVsMid
			p.peakIHigh = cHigh
			p.iStopGapFrames = 0
			p.peakVoicePreS = cVoice
			if cHigh >= cSib-1.0 && sibVsLow < 1.8 {
				p.iVoicedFrames = 1
			} else {
				p.iVoicedFrames = 0
			}
		}

	case PhonemeI:
		p.stateFrames++
		p.totalFrames++
		if highVsMid > p.peakIDiff {
			p.peakIDiff = highVsMid
		}
		if cHigh > p.peakIHigh {
			p.peakIHigh = cHigh
		}
		if cVoice > p.peakVoicePreS {
			p.peakVoicePreS = cVoice
		}
		if isI && cHigh >= cSib-1.0 && sibVsLow < 1.8 {
			p.iVoicedFrames++
		}
		// Аффриката /ts/ («улица», «полиция») содержит взрывную смычку [t] (провал ВЧ до старта шипящей) в отличие от фрикатива /s/.
		if !isS && sibVsLow < 1.5 && p.peakIHigh-cHigh >= 2.8 {
			p.iStopGapFrames++
		} else if isI {
			p.iStopGapFrames = 0
		}
		if p.totalFrames > 72 || p.stateFrames > 36 {
			p.resetFSMLocked()
			return false, 0
		}
		if isS {
			if p.stateFrames >= 4 && p.iVoicedFrames >= 3 && p.peakIDiff >= 2.0 && p.iStopGapFrames < 2 {
				p.state = PhonemeS
				p.stateFrames = 1
				p.missFrames = 0
				p.peakSDiff = sibVsLow
				p.peakSVal = cSib
				p.minLowInS = cLow
				p.minVoiceInS = cVoice
			} else {
				p.resetFSMLocked()
				return false, 0
			}
		} else if isI || (isSpeech && highVsMid >= 0.7) {
			p.missFrames = 0
		} else {
			p.missFrames++
			if p.missFrames > 3 {
				p.resetFSMLocked()
				return false, 0
			}
		}

	case PhonemeS:
		p.stateFrames++
		p.totalFrames++
		if sibVsLow > p.peakSDiff {
			p.peakSDiff = sibVsLow
		}
		if cSib > p.peakSVal {
			p.peakSVal = cSib
		}
		if cLow < p.minLowInS {
			p.minLowInS = cLow
		}
		if cVoice < p.minVoiceInS {
			p.minVoiceInS = cVoice
		}
		// Заключительное "-а" должно вернуть низкочастотную форманту /a/ выше минимума в /s/ без доминирования /i/ ("-ы"/"-е").
		finalALike := isSpeech && (cLow >= cSib-0.25 && (lowVsSib >= p.aMargin*0.35 || cLow >= p.minLowInS+2.0)) && (cLow >= cHigh-0.8) && (cLow >= cVoice+0.5 || cLow >= p.minLowInS+2.5)
		voicelessOK := (p.peakVoicePreS-p.minVoiceInS >= 2.5) || (p.peakSDiff >= 4.0 && p.peakSVal-p.minVoiceInS >= 5.0)
		if finalALike && !isS {
			if p.stateFrames >= 4 && p.peakSDiff >= 2.5 && voicelessOK {
				p.state = PhonemeA2
				p.stateFrames = 1
				p.missFrames = 0
			} else {
				p.resetFSMLocked()
				return false, 0
			}
		} else if isS {
			p.missFrames = 0
		} else {
			p.missFrames++
			if p.missFrames > 3 {
				p.resetFSMLocked()
				return false, 0
			}
		}
		if p.stateFrames > 26 || p.totalFrames > 92 {
			p.resetFSMLocked()
			return false, 0
		}

	case PhonemeA2:
		finalALike := isSpeech && (cLow >= cSib-0.25 && (lowVsSib >= p.aMargin*0.30 || cLow >= p.minLowInS+1.8)) && (cLow >= cHigh-0.8)
		if !finalALike {
			p.missFrames++
			if p.missFrames > 1 {
				p.resetFSMLocked()
				return false, 0
			}
		} else {
			p.missFrames = 0
		}
		p.stateFrames++
		p.totalFrames++
		if p.stateFrames >= 2 && p.missFrames == 0 && p.totalFrames >= 26 && p.totalFrames <= 94 {
			a1Part := clampConfidence((p.peakA1Diff - p.aMargin + 0.6) / 2.2)
			iPart := clampConfidence((p.peakIDiff - 1.5) / 3.2)
			sPart := clampConfidence((p.peakSDiff - 2.2) / 5.2)
			relPart := clampConfidence((cLow - p.minLowInS - 1.5) / 4.2)
			a2Part := clampConfidence((lowVsSib + 0.5) / 1.5)
			conf := 0.15*a1Part + 0.25*iPart + 0.25*sPart + 0.20*relPart + 0.15*a2Part
			if conf < 0.35 {
				conf = 0.35
			}
			if conf > 0.98 {
				conf = 0.98
			}
			p.lastTrigger = now
			p.resetFSMLocked()
			return true, conf
		}
		if p.stateFrames > 15 || p.totalFrames > 94 {
			p.resetFSMLocked()
			return false, 0
		}
	}

	progress := float32(p.state) / 5.0 * 0.42
	return false, progress
}

func (p *PhoneticSpotter) processYandex(isSpeech, isA, isI, isS, isL bool, cLow, cMid, cHigh, cSib, eTotal, lowVsSib, highVsMid, sibVsLow float32, now time.Time) (bool, float32) {
	switch p.state {
	case PhonemeIdle:
		if isSpeech && !isS && (isA || isI) && cLow > p.noiseFloor+1.0 {
			p.speechCount++
			if highVsMid > p.peakYAHigh {
				p.peakYAHigh = highVsMid
			}
			if cLow > p.peakYALow {
				p.peakYALow = cLow
			}
			if p.speechCount >= 3 {
				p.state = PhonemeYA
				p.stateFrames = p.speechCount
				p.totalFrames = p.speechCount
				p.speechCount = 0
				p.minEtDip = eTotal
			}
		} else {
			p.speechCount = 0
			p.peakYAHigh = 0
			p.peakYALow = 0
		}

	case PhonemeYA:
		p.stateFrames++
		p.totalFrames++
		if highVsMid > p.peakYAHigh {
			p.peakYAHigh = highVsMid
		}
		if cLow > p.peakYALow {
			p.peakYALow = cLow
		}
		if p.totalFrames > 48 {
			p.resetFSMLocked()
			return false, 0
		}
		if p.stateFrames >= 8 && p.peakYALow > p.noiseFloor+3.5 && cLow <= p.peakYALow-2.2 && lowVsSib < p.aMargin {
			p.state = PhonemeN
			p.stateFrames = 1
			p.minEtDip = eTotal
		}

	case PhonemeN:
		p.stateFrames++
		p.totalFrames++
		if eTotal < p.minEtDip {
			p.minEtDip = eTotal
		}
		if p.totalFrames > 72 || p.stateFrames > 28 {
			p.resetFSMLocked()
			return false, 0
		}
		if p.stateFrames >= 3 && eTotal >= p.minEtDip+1.5 && cHigh > cLow+0.3 && cHigh > cMid+0.6 {
			p.state = PhonemeEK
			p.stateFrames = 1
			p.peakIDiff = highVsMid
			p.minEtDip = eTotal
		}

	case PhonemeEK:
		p.stateFrames++
		p.totalFrames++
		if highVsMid > p.peakIDiff {
			p.peakIDiff = highVsMid
		}
		if eTotal < p.minEtDip {
			p.minEtDip = eTotal
		}
		if p.totalFrames > 86 || p.stateFrames > 28 {
			p.resetFSMLocked()
			return false, 0
		}
		if isS && p.stateFrames >= 4 {
			p.state = PhonemeSY
			p.stateFrames = 1
			p.peakSDiff = sibVsLow
			p.missFrames = 0
		}

	case PhonemeSY:
		if !isS {
			p.missFrames++
			if p.missFrames > 1 {
				p.resetFSMLocked()
				return false, 0
			}
		} else {
			p.missFrames = 0
		}
		p.stateFrames++
		p.totalFrames++
		if sibVsLow > p.peakSDiff {
			p.peakSDiff = sibVsLow
		}
		if p.stateFrames >= 5 && p.missFrames == 0 && p.totalFrames >= 36 && p.totalFrames <= 98 && p.peakSDiff >= 3.2 && p.peakIDiff >= 0.6 {
			yaPart := clampConfidence((p.peakYAHigh + 0.4) / 3.5)
			lPart := clampConfidence((p.peakYALow - p.noiseFloor - 2.0) / 8.0)
			ePart := clampConfidence((p.peakIDiff - 0.6) / 3.5)
			sPart := clampConfidence((p.peakSDiff - 2.8) / 5.5)
			conf := 0.20*yaPart + 0.20*lPart + 0.25*ePart + 0.35*sPart
			if conf < 0.25 {
				conf = 0.25
			}
			if conf > 0.98 {
				conf = 0.98
			}
			p.lastTrigger = now
			p.resetFSMLocked()
			return true, conf
		}
		if p.stateFrames > 30 || p.totalFrames > 98 {
			p.resetFSMLocked()
			return false, 0
		}
	}

	var progress float32
	if p.state >= PhonemeYA {
		progress = float32(p.state-PhonemeYA+1) / 5.0 * 0.42
	}
	return false, progress
}

func (p *PhoneticSpotter) Reset() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.resetFSMLocked()
	p.nonSpeechFrames = 0
	p.noiseInit = false
	p.blockFrames = 0
	p.blockMin = 0
	p.blockMax = 0
}
