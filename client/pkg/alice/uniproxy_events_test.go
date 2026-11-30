package alice

// Тесты интеграции координатора с прототипом UniProxy/AAPI (задача 12.1):
// серверное закрытие голосового потока (proto StreamControl.Close) доходит
// до цикла захвата; промежуточные гипотезы AsrResult не маршрутизируются
// как команды; финальный AsrResult не порождает ложных реакций.

import (
	"strings"
	"testing"

	"openquasar/compatibility/uniproxy"
)

// Proto StreamControl.Close (STOP_RECORDING) на активном голосовом потоке
// закрывает voiceEOS — цикл захвата завершается сразу, без 7-секундного
// таймаута. Повторный Close не паникует (voiceEOS уже nil).
func TestCoordinator_ProtoStreamControlCloseSignalsEOS(t *testing.T) {
	c, _, _ := newPipelineCoordinator(t, nil, newFakeVoiceStream(), nil)

	const streamID = uint32(1)
	c.mu.Lock()
	c.activeVoiceStream = streamID
	c.voiceEOS = make(chan struct{})
	eos := c.voiceEOS
	c.mu.Unlock()

	c.handleStreamControl(uniproxy.StreamControlPayload{
		Kind:     uniproxy.StreamControlKindClose,
		Reason:   uniproxy.CloseReasonStopRecording,
		StreamID: streamID,
	})

	select {
	case <-eos:
		// EOS дошёл — серверное завершение записи не потеряно.
	default:
		t.Fatal("server Close did not signal voice EOS")
	}

	// Повторный Close того же потока — идемпотентен (voiceEOS уже закрыт).
	c.handleStreamControl(uniproxy.StreamControlPayload{
		Kind:     uniproxy.StreamControlKindClose,
		Reason:   uniproxy.CloseReasonOK,
		StreamID: streamID,
	})
}

// Close ЧУЖОГО потока не сигнализирует EOS текущей голосовой сессии
// (наблюдение alice-emulator: чужой StreamId не должен ломать состояние).
func TestCoordinator_ForeignStreamControlCloseIgnored(t *testing.T) {
	c, _, _ := newPipelineCoordinator(t, nil, newFakeVoiceStream(), nil)

	c.mu.Lock()
	c.activeVoiceStream = 1
	c.voiceEOS = make(chan struct{})
	eos := c.voiceEOS
	c.mu.Unlock()

	c.handleStreamControl(uniproxy.StreamControlPayload{
		Kind:     uniproxy.StreamControlKindClose,
		Reason:   uniproxy.CloseReasonStopRecording,
		StreamID: 99, // чужой поток
	})

	select {
	case <-eos:
		t.Fatal("foreign stream Close must not signal EOS of the active session")
	default:
	}
}

// SpotterEnd/LazyTTS от сервера — не EOS: захват продолжается.
func TestCoordinator_NonCloseStreamControlNotEOS(t *testing.T) {
	c, _, _ := newPipelineCoordinator(t, nil, newFakeVoiceStream(), nil)

	c.mu.Lock()
	c.activeVoiceStream = 1
	c.voiceEOS = make(chan struct{})
	eos := c.voiceEOS
	c.mu.Unlock()

	c.handleStreamControl(uniproxy.StreamControlPayload{
		Kind:     uniproxy.StreamControlKindSpotterEnd,
		StreamID: 1,
	})
	c.handleStreamControl(uniproxy.StreamControlPayload{
		Kind:     uniproxy.StreamControlKindLazyTTS,
		StreamID: 1,
	})

	select {
	case <-eos:
		t.Fatal("non-close StreamControl must not end the capture")
	default:
	}
}

// Промежуточные гипотезы и финалы AsrResult не вызывают никаких действий
// координатора (команды приходят только через ответ Алисы); паник нет,
// пустые финалы обрабатываются тихо.
func TestCoordinator_ASRResultNotRouted(t *testing.T) {
	c, _, diagnostics := newPipelineCoordinator(t, nil, newFakeVoiceStream(), nil)

	// Промежуточные гипотезы (в т.ч. кластер в 10+ гипотез) — без паник.
	for i := uint32(1); i <= 12; i++ {
		c.handleASRResult(uniproxy.ServerEvent{
			Kind:         uniproxy.KindAsrResult,
			RefMessageID: "req-1",
			ASR:          &uniproxy.AsrResultPayload{Text: "частичная", EndOfUtt: false, MessagesCount: i},
		})
	}
	// Финал с текстом — только лог.
	c.handleASRResult(uniproxy.ServerEvent{
		Kind:         uniproxy.KindAsrResult,
		RefMessageID: "req-1",
		ASR:          &uniproxy.AsrResultPayload{Text: "сколько времени", EndOfUtt: true},
	})
	// Пустой финал (endpoint) — без паник и без маршрутизации.
	c.handleASRResult(uniproxy.ServerEvent{
		Kind:         uniproxy.KindAsrResult,
		RefMessageID: "req-1",
		ASR:          &uniproxy.AsrResultPayload{Text: "", EndOfUtt: true},
	})
	// nil-ASR (событие без ASR-полезной нагрузки) — без паник.
	c.handleASRResult(uniproxy.ServerEvent{Kind: uniproxy.KindAsrResult})
	if strings.Contains(diagnostics.String(), "сколько времени") || strings.Contains(diagnostics.String(), "частичная") {
		t.Fatal("ASR diagnostics contain a transcript")
	}
}
