package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"openquasar/client/pkg/asr"
	"openquasar/server/internal/speech"
)

func TestASRStream_FullDuplexPartialBeforeEOFAndConcurrencyLimit(t *testing.T) {
	firstFrameSeen := make(chan struct{})
	firstFrameOnce := sync.Once{}
	releaseSecond := make(chan struct{})

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/recognize/stream" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		rc := http.NewResponseController(w)
		_ = rc.EnableFullDuplex()
		w.Header().Set("Content-Type", "application/x-ndjson")

		buf := make([]byte, 640)
		if _, err := io.ReadFull(r.Body, buf); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		firstFrameOnce.Do(func() { close(firstFrameSeen) })
		_, _ = io.WriteString(w, `{"type":"partial","text":"включи"}`+"\n")
		_ = rc.Flush()

		// Read second frame while holding stream open until client advances.
		select {
		case <-releaseSecond:
		case <-r.Context().Done():
			return
		}
		rest, err := io.ReadAll(r.Body)
		if err != nil {
			return
		}
		if len(rest) != 640 {
			_, _ = io.WriteString(w, `{"type":"error","error":"unexpected length"}`+"\n")
			return
		}
		_, _ = io.WriteString(w, `{"type":"final","text":"включи свет"}`+"\n")
		_ = rc.Flush()
	}))
	defer upstream.Close()

	svc, err := speech.NewASR(speech.ASRConfig{
		Enabled: true, Backend: "vosk_local", BaseURL: upstream.URL, AllowLoopback: true,
		Model: "vosk-model-small-ru-0.22", Language: "ru", MaxDurationSec: 2, TimeoutSec: 2, MaxConcurrent: 1,
		AllowedProfiles: []string{"local"}, DefaultProfile: "local", AllowedDevices: []string{"device-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	hs, _ := newStack(t, svc)
	provider := asr.NewServerProvider(asr.Config{
		URL: hs.URL + "/api/v1/asr/recognize", DeviceID: "device-1", Token: "device-token-1", Profile: "local",
	})

	pr1, pw1 := io.Pipe()
	partialBeforeEOF := make(chan string, 1)
	stream1Done := make(chan struct {
		text string
		err  error
	}, 1)
	go func() {
		txt, callErr := provider.RecognizeStream(t.Context(), pr1, func(p string) {
			select {
			case partialBeforeEOF <- p:
			default:
			}
		})
		stream1Done <- struct {
			text string
			err  error
		}{txt, callErr}
	}()

	if _, err := pw1.Write(bytes.Repeat([]byte{1, 2}, 320)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-firstFrameSeen:
	case <-time.After(2 * time.Second):
		t.Fatal("upstream never received first chunk before EOF")
	}
	select {
	case p := <-partialBeforeEOF:
		if p != "включи" {
			t.Fatalf("unexpected early partial: %q", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("client did not receive live partial before PCM EOF (ResponseWriter/proxy buffering!)")
	}

	// Second concurrent stream must fail fast with 429 rate-limit while first stream is open.
	prBusy, pwBusy := io.Pipe()
	go func() {
		_, _ = pwBusy.Write(make([]byte, 640))
		_ = pwBusy.Close()
	}()
	if _, err := provider.RecognizeStream(t.Context(), prBusy, nil); err == nil || !strings.Contains(err.Error(), "429") {
		t.Fatalf("expected 429 ASR_BUSY on concurrent session exceeding MaxConcurrent=1, got %v", err)
	}

	close(releaseSecond)
	if _, err := pw1.Write(bytes.Repeat([]byte{3, 4}, 320)); err != nil {
		t.Fatal(err)
	}
	_ = pw1.Close()

	select {
	case res := <-stream1Done:
		if res.err != nil || res.text != "включи свет" {
			t.Fatalf("stream1 = (%q, %v)", res.text, res.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("stream1 did not finish")
	}
}

func TestASRStream_SlowSenderCancelAndMidStreamOversize(t *testing.T) {
	upstreamCanceled := make(chan struct{})
	var upstreamOnce sync.Once
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		_ = rc.EnableFullDuplex()
		w.Header().Set("Content-Type", "application/x-ndjson")
		buf := make([]byte, 320)
		if _, err := io.ReadFull(r.Body, buf); err != nil {
			upstreamOnce.Do(func() { close(upstreamCanceled) })
			return
		}
		_, _ = io.WriteString(w, `{"type":"partial","text":"таймер"}`+"\n")
		_ = rc.Flush()
		_, _ = io.Copy(io.Discard, r.Body)
		upstreamOnce.Do(func() { close(upstreamCanceled) })
	}))
	defer upstream.Close()

	svc, err := speech.NewASR(speech.ASRConfig{
		Enabled: true, Backend: "vosk_local", BaseURL: upstream.URL, AllowLoopback: true,
		Model: "vosk-model-small-ru-0.22", Language: "ru", MaxDurationSec: 1, TimeoutSec: 2, MaxConcurrent: 2,
		AllowedProfiles: []string{"local"}, DefaultProfile: "local", AllowedDevices: []string{"device-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	hs, _ := newStack(t, svc)
	provider := asr.NewServerProvider(asr.Config{
		URL: hs.URL + "/api/v1/asr/recognize", DeviceID: "device-1", Token: "device-token-1", Profile: "local",
		MaxRequestBytes: 64 * 1024, // allow sending > MaxDurationSec=1 (32000B) so server enforces 32KB limit mid-stream
	})

	// 1. Slow/stalled sender aborted via context cancellation propagates to upstream immediately.
	pr, pw := io.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	gotPartial := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		_, err := provider.RecognizeStream(ctx, pr, func(string) {
			select {
			case gotPartial <- struct{}{}:
			default:
			}
		})
		done <- err
	}()
	_, _ = pw.Write(make([]byte, 320))
	select {
	case <-gotPartial:
	case <-time.After(2 * time.Second):
		t.Fatal("missing partial on stalled sender stream")
	}
	cancel()
	_ = pw.CloseWithError(context.Canceled)
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("RecognizeStream hung on context cancel")
	}
	select {
	case <-upstreamCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("upstream handler did not terminate after client cancellation")
	}

	// 2. Exceeding server MaxPCMBytes (32000B) mid-stream returns clean error without panicking.
	prOver, pwOver := io.Pipe()
	go func() {
		_, _ = pwOver.Write(make([]byte, 16000))
		time.Sleep(15 * time.Millisecond)
		_, _ = pwOver.Write(make([]byte, 20000)) // 36000 > 32000
		_ = pwOver.Close()
	}()
	if _, err := provider.RecognizeStream(t.Context(), prOver, nil); err == nil {
		t.Fatal("expected mid-stream MaxPCMBytes error")
	}
}
