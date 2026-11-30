package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"openquasar/pkg/wire"
)

func connectMultiroomMockDevice(t *testing.T, hs *httptest.Server, id, token string, caps map[string]bool, ctrlPort int, pcmListenAddr string) *[]string {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(hs.URL, "http") + "/api/v1/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("ws dial %s: %v", id, err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	if err := conn.WriteJSON(wire.Hello(wire.ProtocolVersion, wire.DeviceInfo{
		ID: id, Name: "Multiroom " + id, Model: "station-lite", Platform: "yandexmicro", Caps: caps,
	}, token)); err != nil {
		t.Fatal(err)
	}
	var ack wire.Envelope
	if err := conn.ReadJSON(&ack); err != nil || ack.Type != wire.TypeServerWelcome {
		t.Fatalf("expected server.welcome, got %+v err=%v", ack, err)
	}

	var mu sync.Mutex
	var cmds []string
	pushState := func(role string, enc bool, expPCM bool, converged bool, offsetUs string) {
		st := &wire.DeviceState{
			Extra: map[string]string{
				"multiroom_role":              role,
				"multiroom_experimental":      "true",
				"multiroom_experimental_pcm":  boolStr(expPCM),
				"multiroom_payload_encrypted": boolStr(enc),
				"multiroom_hw_verified":       "false",
				"multiroom_sync_converged":    boolStr(converged),
				"multiroom_sync_offset_us":    offsetUs,
			},
		}
		_ = conn.WriteJSON(wire.State(st, true))
	}

	go func() {
		for {
			var env wire.Envelope
			if err := conn.ReadJSON(&env); err != nil {
				return
			}
			if env.Type == wire.TypeStateRequest {
				pushState("standalone", false, false, false, "")
				continue
			}
			if env.Type != wire.TypeDeviceCommand {
				continue
			}
			mu.Lock()
			cmds = append(cmds, env.Command)
			mu.Unlock()

			switch env.Command {
			case wire.CmdMultiroomStatus:
				res, _ := json.Marshal(map[string]any{
					"role": "standalone", "control_port": ctrlPort, "experimental": true,
				})
				_ = conn.WriteJSON(wire.CommandResultOK(env.RequestID, res))
			case wire.CmdMultiroomConfigure:
				var p struct {
					Role            string `json:"role"`
					AuthKeyHex      string `json:"auth_key_hex"`
					EncryptPayload  bool   `json:"encrypt_payload"`
					ExperimentalPCM bool   `json:"experimental_pcm"`
				}
				_ = json.Unmarshal(env.Params, &p)
				out := map[string]any{
					"role": p.Role, "payload_encrypted": p.EncryptPayload, "experimental": true, "control_port": ctrlPort,
				}
				if p.Role == "slave" && p.ExperimentalPCM {
					out["pcm_listen_addr"] = pcmListenAddr
				}
				res, _ := json.Marshal(out)
				_ = conn.WriteJSON(wire.CommandResultOK(env.RequestID, res))
				pushState(p.Role, p.EncryptPayload, p.ExperimentalPCM, p.Role == "slave", "12.5")
			case wire.CmdMultiroomStop:
				res, _ := json.Marshal(map[string]any{"role": "standalone", "experimental": true})
				_ = conn.WriteJSON(wire.CommandResultOK(env.RequestID, res))
				pushState("standalone", false, false, false, "")
			default:
				_ = conn.WriteJSON(wire.CommandResultOK(env.RequestID, json.RawMessage(`{"ok":true}`)))
			}
		}
	}()
	return &cmds
}

func boolStr(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

func TestMultiroomGroupUX_EndToEndFlowAndUnsupportedSources(t *testing.T) {
	hs, cfg := newStack(t)
	cfg.Auth.Devices["mr-master"] = "tok-m"
	cfg.Auth.Devices["mr-slave"] = "tok-s"
	cfg.Auth.Devices["no-mr"] = "tok-n"

	capsFull := map[string]bool{
		wire.CapDeviceState:   true,
		wire.CapAudioPlayback: true,
		wire.CapMultiroom:     true,
	}
	masterCmds := connectMultiroomMockDevice(t, hs, "mr-master", "tok-m", capsFull, 11124, "")
	slaveCmds := connectMultiroomMockDevice(t, hs, "mr-slave", "tok-s", capsFull, 11125, "127.0.0.1:41125")
	connectMultiroomMockDevice(t, hs, "no-mr", "tok-n", map[string]bool{wire.CapAudioPlayback: true}, 0, "")

	for i := 0; i < 40; i++ {
		_, bm := adminGet(t, hs, "/api/v1/devices/mr-master")
		_, bs := adminGet(t, hs, "/api/v1/devices/mr-slave")
		_, bn := adminGet(t, hs, "/api/v1/devices/no-mr")
		if strings.Contains(bm, `"online":true`) && strings.Contains(bs, `"online":true`) && strings.Contains(bn, `"online":true`) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// 1. Create group including device without CapMultiroom -> configuring must reject cleanly.
	code, _ := adminPost(t, hs, "/api/v1/groups", `{"id":"bad-mr","name":"No MR","device_ids":["mr-master","no-mr"]}`)
	if code != http.StatusCreated {
		t.Fatalf("create bad-mr failed: %d", code)
	}
	code, body := adminPost(t, hs, "/api/v1/groups/bad-mr/multiroom", `{"master_id":"mr-master"}`)
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 when member lacks device.multiroom, got %d (%s)", code, body)
	}

	// 2. Create real group -> Master -> Slaves (AES-256-GCM enabled) -> Play -> Pause -> Telemetry -> Stop -> Delete.
	code, body = adminPost(t, hs, "/api/v1/groups", `{"id":"living-room","name":"Гостиная","device_ids":["mr-master","mr-slave"]}`)
	if code != http.StatusCreated {
		t.Fatalf("create group failed (%d): %s", code, body)
	}

	// Reject unsupported Spotify / Bluetooth sources upfront.
	if c, _ := adminPost(t, hs, "/api/v1/groups/living-room/multiroom", `{"master_id":"mr-master","source":"spotify"}`); c != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for spotify multiroom configure, got %d", c)
	}

	code, body = adminPost(t, hs, "/api/v1/groups/living-room/multiroom", `{"master_id":"mr-master","slave_ids":["mr-slave"],"experimental_pcm":true,"encrypt_payload":true}`)
	if code != http.StatusOK {
		t.Fatalf("configure multiroom failed (%d): %s", code, body)
	}
	var cfgResp struct {
		Experimental bool `json:"experimental"`
		Session      struct {
			EncryptPayload bool `json:"encrypt_payload"`
		} `json:"session"`
		Slaves []struct {
			PCMListenAddr string `json:"pcm_listen_addr"`
		} `json:"slaves"`
	}
	if err := json.Unmarshal([]byte(body), &cfgResp); err != nil {
		t.Fatal(err)
	}
	if !cfgResp.Experimental || !cfgResp.Session.EncryptPayload || len(cfgResp.Slaves) != 1 || cfgResp.Slaves[0].PCMListenAddr != "127.0.0.1:41125" {
		t.Fatalf("unexpected configure response: %s", body)
	}
	if strings.Contains(body, "auth_key_hex") {
		t.Fatal("multiroom PSK key leaked in HTTP configure response")
	}

	// Play MediaPlayer URL -> succeeds; Spotify/BT -> honest Unsupported (422).
	if c, b := adminPost(t, hs, "/api/v1/groups/living-room/multiroom/play", `{"source":"spotify"}`); c != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for spotify play, got %d: %s", c, b)
	}
	if c, b := adminPost(t, hs, "/api/v1/groups/living-room/multiroom/play", `{"source":"bluetooth"}`); c != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for bluetooth play, got %d: %s", c, b)
	}
	if c, b := adminPost(t, hs, "/api/v1/groups/living-room/multiroom/play", `{"url":"http://127.0.0.1/stream.wav","title":"Radio"}`); c != http.StatusOK {
		t.Fatalf("expected 200 for MediaPlayer URL play, got %d: %s", c, b)
	}

	// Pause & read sync telemetry.
	if c, b := adminPost(t, hs, "/api/v1/groups/living-room/multiroom/pause", `{}`); c != http.StatusOK {
		t.Fatalf("pause failed (%d): %s", c, b)
	}

	time.Sleep(50 * time.Millisecond)
	code, body = adminGet(t, hs, "/api/v1/groups/living-room/multiroom")
	if code != http.StatusOK {
		t.Fatalf("getGroupMultiroom failed (%d): %s", code, body)
	}
	var gm struct {
		Experimental       bool             `json:"experimental"`
		Active             bool             `json:"active"`
		UnsupportedSources []string         `json:"unsupported_sources"`
		Members            []map[string]any `json:"members"`
	}
	if err := json.Unmarshal([]byte(body), &gm); err != nil {
		t.Fatal(err)
	}
	if !gm.Experimental || !gm.Active || len(gm.UnsupportedSources) != 2 || len(gm.Members) != 2 {
		t.Fatalf("unexpected getGroupMultiroom payload: %s", body)
	}

	// Stop -> Delete group cleanly.
	if c, b := adminPost(t, hs, "/api/v1/groups/living-room/multiroom/stop", `{}`); c != http.StatusOK {
		t.Fatalf("stop failed (%d): %s", c, b)
	}
	reqDel, _ := http.NewRequest(http.MethodDelete, hs.URL+"/api/v1/groups/living-room", nil)
	reqDel.Header.Set("Authorization", "Bearer test-admin-key")
	delResp, err := hs.Client().Do(reqDel)
	if err != nil {
		t.Fatal(err)
	}
	_ = delResp.Body.Close()
	if delResp.StatusCode != http.StatusOK {
		t.Fatalf("delete group failed: %d", delResp.StatusCode)
	}
	if len(*masterCmds) < 3 || len(*slaveCmds) < 2 {
		t.Fatalf("expected commands dispatched to master and slave, got master=%v slave=%v", *masterCmds, *slaveCmds)
	}
}
