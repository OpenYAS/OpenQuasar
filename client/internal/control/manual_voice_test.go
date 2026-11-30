package control_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/gorilla/websocket"
	"openquasar/client/adapters"
	"openquasar/client/internal/control"
	"openquasar/client/pkg/alice"
	"openquasar/compatibility/uniproxy"
)

type manualVoiceCapture struct {
	adapters.NoopAudioStream
	opens chan struct{}
}

func (m *manualVoiceCapture) CaptureAvailable() bool { return true }
func (m *manualVoiceCapture) StartCapture(_ context.Context, hz, channels int) (io.ReadCloser, error) {
	if hz != 16000 || channels != 1 {
		return nil, fmt.Errorf("unexpected PCM capture format %d/%d", hz, channels)
	}
	m.opens <- struct{}{}
	pcm := append(bytes.Repeat([]byte{0, 0x10}, 160*35), make([]byte, 320*95)...)
	return io.NopCloser(bytes.NewReader(pcm)), nil
}

type manualASR struct{ heard chan bool }

func (a manualASR) Name() string { return "manual-test" }
func (a manualASR) Recognize(_ context.Context, pcm []byte) (string, error) {
	a.heard <- bytes.Contains(pcm, []byte{0, 0x10, 0, 0x10})
	return "сделай громче", nil
}

func TestManualActivationWithoutSpotterAndHardwareMute(t *testing.T) {
	for _, mode := range []string{"local", "uniproxy"} {
		t.Run(mode, func(t *testing.T) {
			logger := log.New(io.Discard, "", 0)
			var client *uniproxy.Client
			var voiceInput chan struct{}
			if mode == "uniproxy" {
				voiceInput = make(chan struct{}, 1)
				upgrade := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
				service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					conn, err := upgrade.Upgrade(w, r, nil)
					if err != nil {
						return
					}
					defer conn.Close()
					for {
						_, fram, err := conn.ReadMessage()
						if err != nil {
							return
						}
						if bytes.Contains(fram, []byte(uniproxy.DefaultVoiceFormat)) {
							select {
							case voiceInput <- struct{}{}:
							default:
							}
						}
					}
				}))
				defer service.Close()
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				client = uniproxy.NewClient(uniproxy.Config{URL: "ws" + strings.TrimPrefix(service.URL, "http"), Token: "fixture", DeviceID: "fixture-device", Logger: logger})
				defer client.Close()
				client.Start(ctx)
				deadline := time.Now().Add(2 * time.Second)
				for !client.IsConnected() && time.Now().Before(deadline) {
					time.Sleep(5 * time.Millisecond)
				}
				if !client.IsConnected() {
					t.Fatal("mock UniProxy not connected")
				}
			}
			capture := &manualVoiceCapture{opens: make(chan struct{}, 2)}
			coord := alice.NewCoordinator(client, nil, capture, nil, logger)
			defer coord.Close()
			coord.SetASRProvider(mode)
			heard := make(chan bool, 1)
			if mode == "local" {
				coord.SetASRClient(manualASR{heard: heard})
			}
			controller := control.NewButtonController(control.Deps{Alice: coord, Logger: logger})
			mute := hal.InputEvent{Button: hal.ButtonMicMute, Pressed: true}
			action := hal.InputEvent{Button: hal.ButtonAction, Pressed: true}
			controller.HandleEvent(mute)
			controller.HandleEvent(action)
			select {
			case <-capture.opens:
				t.Fatal("Action opened the microphone under hardware mute")
			default:
			}
			mute.Pressed = false
			controller.HandleEvent(mute)
			controller.HandleEvent(action)
			select {
			case <-capture.opens:
			case <-time.After(time.Second):
				t.Fatal("Action did not open direct capture without Spotter")
			}
			if mode == "local" {
				select {
				case ok := <-heard:
					if !ok {
						t.Fatal("local recognizer did not receive microphone speech PCM")
					}
				case <-time.After(3 * time.Second):
					t.Fatal("local recognizer did not run")
				}
			} else {
				select {
				case <-voiceInput:
				case <-time.After(3 * time.Second):
					t.Fatal("Original Alice activation did not send VoiceInput to the local mock")
				}
			}
		})
	}
}
