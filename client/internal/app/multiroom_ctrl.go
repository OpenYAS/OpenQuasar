package app

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"openquasar/client/adapters"
	"openquasar/client/pkg/device"
	"openquasar/client/pkg/multiroom"
)

var multiroomUnsupportedSources = []string{"spotify", "bluetooth_capture"}

type nativeMultiroomController struct {
	mgr    *multiroom.Manager
	stream adapters.AudioStreamAdapter

	mu          sync.Mutex
	slaveCancel context.CancelFunc
	pcmListen   string
}

func expandMultiroomPeers(peers []string) []string {
	out := make([]string, 0, len(peers)*2)
	seen := make(map[string]struct{}, len(peers)*2)
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	for _, p := range peers {
		add(p)
		if host, _, err := net.SplitHostPort(strings.TrimSpace(p)); err == nil && host != "" {
			add(host)
		}
	}
	return out
}

func (c *nativeMultiroomController) Configure(ctx context.Context, params json.RawMessage) (json.RawMessage, *device.CommandError) {
	var in struct {
		Role            string   `json:"role"`
		SessionID       string   `json:"session_id"`
		Source          string   `json:"source,omitempty"`
		Peers           []string `json:"peers,omitempty"`
		PCMPeers        []string `json:"pcm_peers,omitempty"`
		AuthKeyHex      string   `json:"auth_key_hex,omitempty"`
		ExperimentalPCM *bool    `json:"experimental_pcm,omitempty"`
		EncryptPayload  *bool    `json:"encrypt_payload,omitempty"`
		OutputDelayMs   *float64 `json:"output_delay_ms,omitempty"`
		SlavePCMListen  bool     `json:"slave_pcm_listen,omitempty"`
		SlavePCMAddr    string   `json:"slave_pcm_addr,omitempty"`
		PCMRate         int      `json:"pcm_rate,omitempty"`
		PCMChannels     int      `json:"pcm_channels,omitempty"`
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, device.ErrPayload("invalid multiroom.configure payload")
		}
	}

	switch strings.ToLower(strings.TrimSpace(in.Source)) {
	case "", "media", "radio", "mediaplayer":
	case "spotify", "bluetooth", "bluetooth_capture":
		return nil, device.ErrUnsupported("experimental multiroom does not support Spotify Connect or Bluetooth capture; use MediaPlayer streams")
	default:
		return nil, device.ErrPayload("unsupported multiroom source")
	}

	role := multiroom.Role(strings.ToLower(strings.TrimSpace(in.Role)))
	switch role {
	case multiroom.RoleStandalone, multiroom.RoleMaster, multiroom.RoleSlave:
	default:
		return nil, device.ErrPayload("multiroom role must be standalone, master or slave")
	}

	if role != multiroom.RoleStandalone && strings.TrimSpace(in.SessionID) == "" {
		return nil, device.ErrPayload("multiroom master/slave requires session_id")
	}

	c.stopSlavePCM()

	if in.AuthKeyHex != "" {
		rawKey, err := hex.DecodeString(strings.TrimSpace(in.AuthKeyHex))
		if err != nil || len(rawKey) < multiroom.MinPCMSharedKeyBytes {
			return nil, device.ErrPayload(fmt.Sprintf("auth_key_hex must encode at least %d bytes", multiroom.MinPCMSharedKeyBytes))
		}
		if err := c.mgr.SetAuthKey(rawKey); err != nil {
			return nil, device.ErrPayload(err.Error())
		}
	}

	if in.OutputDelayMs != nil {
		d := time.Duration(*in.OutputDelayMs * float64(time.Millisecond))
		if err := c.mgr.SetOutputDelay(d); err != nil {
			return nil, device.ErrPayload(err.Error())
		}
	}

	if in.EncryptPayload != nil {
		c.mgr.SetPayloadEncryptionEnabled(*in.EncryptPayload)
	}

	expandedPeers := expandMultiroomPeers(in.Peers)
	c.mgr.SetPeers(expandedPeers)
	if len(in.PCMPeers) > 0 || role != multiroom.RoleMaster {
		if err := c.mgr.SetPCMPeers(in.PCMPeers); err != nil {
			return nil, device.ErrPayload(err.Error())
		}
	}
	c.mgr.SetRole(role, strings.TrimSpace(in.SessionID))
	if in.ExperimentalPCM != nil {
		c.mgr.SetExperimentalPCMEnabled(*in.ExperimentalPCM)
	}

	if role == multiroom.RoleSlave {
		slaveCtx, cancel := context.WithCancel(context.Background())
		if len(expandedPeers) > 0 {
			c.convergeSlaveClock(ctx, expandedPeers)
		}
		var pcmAddr string
		if in.SlavePCMListen {
			rate := in.PCMRate
			if rate == 0 {
				rate = 48000
			}
			chans := in.PCMChannels
			if chans == 0 {
				chans = 2
			}
			addr := strings.TrimSpace(in.SlavePCMAddr)
			if addr == "" {
				addr = "127.0.0.1:0"
			}
			rx, _, err := c.mgr.StartSlavePCMPlayback(slaveCtx, addr, multiroom.PCMStreamFormat{Rate: rate, Channels: chans}, c.stream)
			if err != nil {
				cancel()
				return nil, device.ErrPayload(err.Error())
			}
			pcmAddr = rx.Addr()
		}
		if len(expandedPeers) > 0 {
			go c.runSlaveSyncKeepalive(slaveCtx)
		}
		c.mu.Lock()
		c.slaveCancel = cancel
		c.pcmListen = pcmAddr
		c.mu.Unlock()
	}

	return c.marshalStatus()
}

func (c *nativeMultiroomController) convergeSlaveClock(ctx context.Context, peers []string) {
	if !slices.ContainsFunc(peers, func(p string) bool { return strings.Contains(p, ":") }) {
		return
	}
	deadline := time.Now().Add(600 * time.Millisecond)
	for !c.mgr.ClockSync().Stats().Converged && time.Now().Before(deadline) && ctx.Err() == nil {
		_ = c.mgr.SendSyncPing()
		time.Sleep(20 * time.Millisecond)
	}
}

func (c *nativeMultiroomController) runSlaveSyncKeepalive(ctx context.Context) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = c.mgr.SendSyncPing()
		}
	}
}

func (c *nativeMultiroomController) Status(_ context.Context) (json.RawMessage, *device.CommandError) {
	return c.marshalStatus()
}

func (c *nativeMultiroomController) Stop(_ context.Context) (json.RawMessage, *device.CommandError) {
	c.stopSlavePCM()
	c.mgr.SetExperimentalPCMEnabled(false)
	_ = c.mgr.SetPCMPeers(nil)
	c.mgr.SetPeers(nil)
	c.mgr.SetRole(multiroom.RoleStandalone, "")
	return c.marshalStatus()
}

func (c *nativeMultiroomController) stopSlavePCM() {
	c.mu.Lock()
	cancel := c.slaveCancel
	c.slaveCancel = nil
	c.pcmListen = ""
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (c *nativeMultiroomController) marshalStatus() (json.RawMessage, *device.CommandError) {
	c.mu.Lock()
	pcmAddr := c.pcmListen
	c.mu.Unlock()
	b, _ := json.Marshal(struct {
		multiroom.DiagnosticsSnapshot
		PCMListenAddr      string   `json:"pcm_listen_addr,omitempty"`
		UnsupportedSources []string `json:"unsupported_sources"`
	}{
		DiagnosticsSnapshot: c.mgr.Diagnostics(),
		PCMListenAddr:       pcmAddr,
		UnsupportedSources:  multiroomUnsupportedSources,
	})
	return b, nil
}
