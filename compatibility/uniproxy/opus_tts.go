package uniproxy

// Потоковый декодер Ogg/Opus TTS → S16LE PCM (задача 12.3).
//
// Тракт: произвольные куски WebSocket-кадров → oggPageReader → Opus-пакеты
// → pion/opus (pure Go, MIT) → int16 PCM через колбэк onPCM. Ничего не
// накапливает: PCM уходит колбэком сразу после декодирования пакета.
// Декодер привязан к одному логическому потоку (serial из OpusHead) и
// одному диалогу; Reset() готовит его к новому потоку.

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"

	"github.com/pion/opus"
)

const (
	// OpusTTSOutputRate — выходная частота декодера TTS: 16 кГц mono —
	// формат, который YASS PlayReader принимает контрактом
	// ("audio/x-pcm;rate=16000;channels=1"; ALSA plug ресемплирует в
	// 48 кГц stereo). Качество речи достаточно (bandwidth до wideband).
	OpusTTSOutputRate = 16000
	// opusTTSMaxChannels — UniProxy TTS наблюдается mono; stereo
	// поддерживается декодером, но канал 2 в TtsSpeak не подтверждён.
	opusTTSScratchSamples = 1920 // 120 мс × 16 кГц — максимум на пакет (RFC 6716)
)

var (
	errOpusNotOpusHead = errors.New("oggopus: first logical stream page is not OpusHead")
	errOpusBadHead     = errors.New("oggopus: malformed OpusHead")
	errOpusUnsupported = errors.New("oggopus: unsupported OpusHead channels")
	errOpusGranule     = errors.New("oggopus: invalid EOS granule")
	errOpusIncomplete  = errors.New("oggopus: incomplete or damaged input")
)

// OpusTTSDecoder — потоковый декодер. Не потокобезопасен: владеет
// одна горутина-владелец (pump координатора), отмена через контекст
// владельца (записи в очереди — с select по ctx).
type OpusTTSDecoder struct {
	pages   oggPageReader
	dec     *opus.Decoder
	scratch []int16 // переиспользуемый буфер декодирования (без аллокаций на пакет)

	outRate     int
	channels    int
	preSkip     int // сэмплов outRate к пропуску в начале (OpusHead PreSkip, приведённый к outRate)
	dropped     int // сэмплов уже пропущено
	headSeen    bool
	eos         bool
	decodedPkts int
	badPkts     int
	pcmSink     func(pcm []int16) error

	emittedSamples   int64 // сэмплов @outRate выдано потребителю (после pre-skip)
	trimTarget       int64
	trimKnown        bool
	lastAudioGranule int64
	haveAudioGranule bool
	decodedSamples   int64
	preSkip48k       int // исходный PreSkip в сэмплах 48 кГц (для расчёта trimTarget)
	outputGain       int // OpusHead Output Gain, единицы 1/256 дБ (RFC 7845 §4.2)
}

// NewOpusTTSDecoder создаёт декодер с выходом OpusTTSOutputRate mono.
// onPCM вызывается для каждого декодированного куска PCM (int16,
// interleaved mono); ошибка колбэка останавливает декодирование.
func NewOpusTTSDecoder(onPCM func(pcm []int16) error) (*OpusTTSDecoder, error) {
	dec, err := opus.NewDecoderWithOutput(OpusTTSOutputRate, 1)
	if err != nil {
		return nil, fmt.Errorf("oggopus: decoder init: %w", err)
	}
	return &OpusTTSDecoder{
		dec:     &dec,
		outRate: OpusTTSOutputRate,
		scratch: make([]int16, opusTTSScratchSamples),
		pcmSink: onPCM,
	}, nil
}

// Write добавляет произвольный кусок WebSocket-кадра (границы кадров не
// обязаны совпадать с границами страниц/пакетов).
func (d *OpusTTSDecoder) Write(chunk []byte) error {
	if d.eos {
		return nil
	}
	return d.pages.write(chunk, d.onPage)
}

// EOS сообщает об конце потока (страница EOS или серверный Close):
// последующие Write игнорируются.
func (d *OpusTTSDecoder) MarkEOS() { d.eos = true }

func (d *OpusTTSDecoder) IsEOS() bool { return d.eos }

// Stats — диагностика (без секретов).
func (d *OpusTTSDecoder) Stats() (decodedPackets, badPackets, crcErrors, resyncs, seqJumps int) {
	return d.decodedPkts, d.badPkts, d.pages.crcErrors, d.pages.resyncs, d.pages.seqJumps
}

// Finish checks a transport EOF after the last batch has been processed.
func (d *OpusTTSDecoder) Finish() error {
	if !d.headSeen || d.decodedPkts == 0 || len(d.pages.pending) != 0 ||
		len(d.pages.contPacket) != 0 || d.pages.crcErrors != 0 ||
		d.pages.seqJumps != 0 || d.pages.resyncs != 0 || d.badPkts != 0 {
		return errOpusIncomplete
	}
	return nil
}

func (d *OpusTTSDecoder) onPage(page oggPage) error {
	isEOS := page.HeaderType&oggFlagEOS != 0
	granule := int64(page.Granule)
	before := d.decodedSamples
	if isEOS && (len(page.Packets) > 0 || granule != -1) {
		keep48k := granule
		if d.haveAudioGranule {
			if granule < d.lastAudioGranule {
				return errOpusGranule
			}
			keep48k -= d.lastAudioGranule
		} else if granule < int64(d.preSkip48k) {
			return errOpusGranule
		}
		// Use the number of decoded samples before this page and the
		// granule delta for this page. A non-zero initial granule offset
		// must not inflate the amount of playable audio.
		if keep48k >= int64(d.preSkip48k) {
			d.trimTarget = before + (keep48k-int64(d.preSkip48k))/3
		} else {
			// Ceiling division of the amount to subtract (floor after
			// conversion to the output rate).
			d.trimTarget = max(0, before-(int64(d.preSkip48k)-keep48k+2)/3)
		}
		d.trimKnown = true
	}
	for _, pkt := range page.Packets {
		if err := d.onPacket(pkt); err != nil {
			return err
		}
	}
	if d.decodedSamples > before && granule >= 0 {
		d.lastAudioGranule = granule
		d.haveAudioGranule = true
	}
	d.eos = isEOS
	return nil
}

// onPacket — один Opus-пакет: заголовочные страницы и аудио.
func (d *OpusTTSDecoder) onPacket(pkt []byte) error {
	if len(pkt) >= 8 {
		switch string(pkt[:8]) {
		case "OpusHead":
			return d.onOpusHead(pkt)
		case "OpusTags":
			return nil // метаданные: пропускаем
		}
	}
	if !d.headSeen {
		// Аудио-пакеты до OpusHead — поток начался не с начала: сбрасываем.
		return errOpusNotOpusHead
	}
	return d.decodePacket(pkt)
}

// onOpusHead: channels + PreSkip. Входная частота в OpusHead —
// информационная (RFC 7845 §4.2); декодер всегда работает по 48 кГц
// внутренней шкале Opus, выход у нас фиксированный (OpusTTSOutputRate).
func (d *OpusTTSDecoder) onOpusHead(pkt []byte) error {
	if d.headSeen || len(pkt) < 19 {
		return errOpusBadHead
	}
	channels := int(pkt[9])
	if channels < 1 || channels > 2 {
		return errOpusUnsupported
	}
	preSkip := int(binary.LittleEndian.Uint16(pkt[10:12]))
	// PreSkip в сэмплах 48 кГц → в сэмплах выходной частоты.
	preSkipOut := preSkip * d.outRate / 48000
	if channels != 1 {
		// TTS UniProxy наблюдается mono; stereo не подтверждён —
		// фиксируем ограничение вместо ложного воспроизведения.
		return fmt.Errorf("%w: %d", errOpusUnsupported, channels)
	}
	d.channels = channels
	d.preSkip = preSkipOut
	d.dropped = 0
	d.headSeen = true
	// Output Gain (RFC 7845 §4.2): int16, единицы 1/256 дБ; применяется
	// к PCM с ограничением до int16 (0 = passthrough — обычный случай TTS).
	if len(pkt) >= 18 {
		d.outputGain = int(int16(binary.LittleEndian.Uint16(pkt[16:18])))
	}
	d.preSkip48k = preSkip
	return nil
}

// decodePacket декодирует аудио-пакет и отправляет PCM (без pre-skip и
// после end-trim по granule, когда известен).
func (d *OpusTTSDecoder) decodePacket(pkt []byte) error {
	n, err := d.dec.DecodeToInt16(pkt, d.scratch)
	if err != nil {
		// Повреждённый/неподдерживаемый пакет: пропускаем (без PLC —
		// длительность пакета неизвестна до успешного разбора TOC;
		// одиночный пропуск даёт короткий глитч, не падение потока).
		d.badPkts++
		return nil
	}
	d.decodedPkts++
	d.decodedSamples += int64(n)
	return d.emitPCM(d.scratch[:n])
}

// emitPCM применяет pre-skip, end-trim и output gain, затем отправляет PCM.
func (d *OpusTTSDecoder) emitPCM(pcm []int16) error {
	if d.preSkip > 0 {
		// OpusHead PreSkip: число сэмплов, уже «содержащихся» в начале
		// потока (state, который декодер должен отбросить).
		skip := d.preSkip - d.dropped
		if skip > 0 {
			if skip >= len(pcm) {
				d.dropped += len(pcm)
				return nil
			}
			pcm = pcm[skip:]
			d.dropped += skip
		}
	}
	if len(pcm) == 0 {
		return nil
	}
	// End trimming (RFC 7845 §4.1): излишек последнего пакета не выдаётся.
	if d.trimKnown && d.emittedSamples+int64(len(pcm)) > d.trimTarget {
		allowed := d.trimTarget - d.emittedSamples
		if allowed <= 0 {
			return nil
		}
		pcm = pcm[:allowed]
	}
	// Output Gain: усиление/ослабление с ограничением до int16
	// (пошаговое 10^(±1/20), без плавающей точки на каждый сэмпл).
	if d.outputGain != 0 {
		factor := gainFactor(d.outputGain)
		for i, s := range pcm {
			v := float64(s) * factor
			if v > 32767 {
				v = 32767
			} else if v < -32768 {
				v = -32768
			}
			pcm[i] = int16(v)
		}
	}
	d.emittedSamples += int64(len(pcm))
	return d.pcmOut(pcm)
}

// gainFactor — линейный коэффициент из Output Gain: единицы 1/256 дБ,
// коэффициент = 10^(gain/(256·20)) = 10^(gain/5120); 256 единиц = +1 дБ.
func gainFactor(gain int) float64 {
	if gain == 0 {
		return 1
	}
	return math.Pow(10, float64(gain)/5120.0)
}

// pcmOut — фактическая отправка колбэку.
func (d *OpusTTSDecoder) pcmOut(pcm []int16) error {
	if d.pcmSink == nil {
		return nil
	}
	return d.pcmSink(pcm)
}
