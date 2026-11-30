// Package clientcli реализует интерактивную консоль и командный интерфейс
// непосредственно для Quasar Client на устройстве (или хосте).
//
// Поддерживает:
// 1. Однобуквенные клавиши-шорткаты (как в оригинальном maind --cli: p, +, -, o, n, l, s, g, x);
// 2. Текстовые команды (volume, play, pause, stop, state, info, glagol, help, exit);
// 3. Одноразовый запуск команд: openquasar-client cli volume 50.
package clientcli

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	yassdevice "github.com/OpenYAS/yass/pkg/device"
	"github.com/OpenYAS/yass/pkg/hal"

	"openquasar/client/adapters"
	"openquasar/client/pkg/device"
	"openquasar/client/pkg/media"
	"openquasar/client/pkg/paths"
	"openquasar/client/pkg/spotter"
	"openquasar/client/pkg/yandexmusic"
	"openquasar/compatibility/glagol"
	"openquasar/compatibility/quasarcfg"
	"openquasar/compatibility/uniproxy"
	"openquasar/pkg/wire"
)

type TextSender interface {
	Ask(ctx context.Context, text string) (string, error)
}

type CLI struct {
	Handler       device.Handler
	Audio         adapters.AudioAdapter
	AudioStream   adapters.AudioStreamAdapter
	Station       hal.StationHAL
	GlagolPort    int
	QuasarCfg     *quasarcfg.QuasarConfig
	Log           *log.Logger
	In            io.Reader
	Out           io.Writer
	Alice         TextSender
	Media         *media.MediaPlayer
	PlaybackAddon adapters.PlaybackAddon
	SpotterEngine *spotter.Engine
	SpotterCfg    spotter.SpotterConfig
	MusicToken    string
	interactive   bool
}

// SetPlaybackAddon регистрирует опциональное дополнение плеера (adapters.PlaybackAddon).
func (c *CLI) SetPlaybackAddon(a adapters.PlaybackAddon) {
	c.PlaybackAddon = a
}

func (c *CLI) SetMedia(m *media.MediaPlayer) {
	c.Media = m
}

func (c *CLI) SetAlice(a TextSender) {
	c.Alice = a
}

func (c *CLI) SetStation(st hal.StationHAL) {
	c.Station = st
}

func (c *CLI) SetSpotterEngine(e *spotter.Engine) {
	c.SpotterEngine = e
	if e != nil {
		c.SpotterCfg = e.Config()
	}
}

func New(h device.Handler, audio adapters.AudioAdapter, glagolPort int, qcfg *quasarcfg.QuasarConfig, lg *log.Logger) *CLI {
	if audio == nil {
		audio = adapters.NoopAudio{}
	}
	if glagolPort <= 0 {
		glagolPort = paths.GlagolPort
	}
	if lg == nil {
		lg = log.Default()
	}
	return &CLI{
		Handler:    h,
		Audio:      audio,
		GlagolPort: glagolPort,
		QuasarCfg:  qcfg,
		Log:        lg,
		In:         os.Stdin,
		Out:        os.Stdout,
		SpotterCfg: spotter.DefaultConfig(),
	}
}

// RunInteractive запускает цикл интерактивной консоли с клавиатурным вводом.
func (c *CLI) RunInteractive(ctx context.Context) error {
	c.interactive = true
	defer func() { c.interactive = false }()
	c.printBanner()

	scanner := bufio.NewScanner(c.In)
	for {
		fmt.Fprint(c.Out, "> ")
		if !scanner.Scan() {
			break
		}
		line := strings.TrimSpace(uniproxy.SanitizeUTF8(scanner.Text()))
		if line == "" {
			continue
		}

		exit, err := c.Execute(line)
		if err != nil {
			fmt.Fprintf(c.Out, "error: %v\n", err)
		}
		if exit {
			fmt.Fprintln(c.Out, "Goodbye!")
			return nil
		}
	}
	return scanner.Err()
}

// RunCommand выполняет одиночную команду из аргументов командной строки.
func (c *CLI) RunCommand(args []string) error {
	if len(args) == 0 {
		return errors.New("no command specified; try 'openquasar-client cli help'")
	}
	sanitized := make([]string, len(args))
	for i, a := range args {
		sanitized[i] = uniproxy.SanitizeUTF8(a)
	}
	cmdLine := strings.Join(sanitized, " ")
	_, err := c.Execute(cmdLine)
	return err
}

// Execute разбирает и исполняет одну строку команды. Возвращает exit=true при команде выхода.
func (c *CLI) Execute(line string) (exit bool, err error) {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return false, nil
	}
	cmd := strings.ToLower(fields[0])

	// --- 1. Однобуквенные шорткаты (совместимость с maind --cli) ---
	switch cmd {
	case "p":
		return false, c.togglePlay()
	case "+":
		return false, c.adjustVolume(5)
	case "-":
		return false, c.adjustVolume(-5)
	case "o":
		return false, c.pause()
	case "n":
		return false, c.next()
	case "l":
		return false, c.prev()
	case "s":
		return false, c.showState()
	case "i":
		return false, c.showInfo()
	case "g":
		return false, c.probeGlagol()
	case "w":
		return false, c.triggerWakeWord()
	case "q":
		if len(fields) > 1 {
			return false, c.askAlice(strings.Join(fields[1:], " "))
		}
		if c.Alice != nil {
			fmt.Fprint(c.Out, "Alice query: ")
			reader := bufio.NewReader(c.In)
			queryLine, _ := reader.ReadString('\n')
			queryLine = strings.TrimSpace(uniproxy.SanitizeUTF8(queryLine))
			if queryLine != "" {
				return false, c.askAlice(queryLine)
			}
			return false, nil
		}
		return true, nil
	case "x", "exit", "quit":
		return true, nil
	}

	// --- 2. Текстовые команды ---
	switch cmd {
	case "help", "?":
		c.printHelp()
		return false, nil

	case "spotter":
		if len(fields) == 1 {
			return false, c.showSpotter()
		}
		switch strings.ToLower(fields[1]) {
		case "on":
			c.SpotterCfg.Enabled = true
			fmt.Fprintln(c.Out, "Spotter: ENABLED")
			return false, nil
		case "off":
			c.SpotterCfg.Enabled = false
			fmt.Fprintln(c.Out, "Spotter: DISABLED")
			return false, nil
		case "keyword":
			if len(fields) < 3 {
				return false, errors.New("usage: spotter keyword <alisa|yandex>")
			}
			c.SpotterCfg.Keyword = fields[2]
			if c.SpotterEngine != nil {
				c.SpotterEngine.SetKeyword(fields[2])
				_ = c.SpotterEngine.SaveConfig("")
			}
			fmt.Fprintf(c.Out, "Spotter keyword set to %q (saved)\n", c.SpotterCfg.Keyword)
			return false, nil
		case "sensitivity", "sens":
			if len(fields) < 3 {
				return false, errors.New("usage: spotter sensitivity <low|medium|high>")
			}
			c.SpotterCfg.Sensitivity = fields[2]
			if c.SpotterEngine != nil {
				c.SpotterEngine.SetSensitivity(fields[2])
				_ = c.SpotterEngine.SaveConfig("")
			}
			fmt.Fprintf(c.Out, "Spotter sensitivity set to %s (saved)\n", c.SpotterCfg.Sensitivity)
			return false, nil
		case "threshold", "th":
			if len(fields) < 3 {
				return false, errors.New("usage: spotter threshold <0.0..1.0>")
			}
			th, err := strconv.ParseFloat(fields[2], 64)
			if err != nil {
				return false, err
			}
			c.SpotterCfg.Threshold = float32(th)
			if c.SpotterEngine != nil {
				c.SpotterEngine.SetThreshold(float32(th))
				_ = c.SpotterEngine.SaveConfig("")
			}
			fmt.Fprintf(c.Out, "Spotter threshold set to %.2f (saved)\n", c.SpotterCfg.Threshold)
			return false, nil
		case "gain":
			if len(fields) < 3 {
				return false, errors.New("usage: spotter gain <0..48>")
			}
			g, err := strconv.Atoi(fields[2])
			if err != nil || g < 0 || g > 48 {
				return false, errors.New("gain must be 0..48")
			}
			c.SpotterCfg.MicGain = &g
			if c.SpotterEngine != nil {
				if err := c.SpotterEngine.SetMicGain(g); err != nil {
					fmt.Fprintf(c.Out, "error: %v\n", err)
					return false, nil
				}
				_ = c.SpotterEngine.SaveConfig("")
			}
			fmt.Fprintf(c.Out, "Spotter microphone gain set to %d/48 (saved)\n", g)
			return false, nil
		case "min-amp", "amp":
			if len(fields) < 3 {
				return false, errors.New("usage: spotter min-amp <100..2000>")
			}
			amp, err := strconv.Atoi(fields[2])
			if err != nil {
				return false, err
			}
			c.SpotterCfg.MinAmplitude = int16(amp)
			if c.SpotterEngine != nil {
				c.SpotterEngine.SetMinAmplitude(int16(amp))
				_ = c.SpotterEngine.SaveConfig("")
			}
			fmt.Fprintf(c.Out, "Spotter minimum speech amplitude set to %d (saved)\n", amp)
			return false, nil
		case "cooldown":
			if len(fields) < 3 {
				return false, errors.New("usage: spotter cooldown <ms>")
			}
			ms, err := strconv.Atoi(fields[2])
			if err != nil {
				return false, err
			}
			c.SpotterCfg.Cooldown = time.Duration(ms) * time.Millisecond
			if c.SpotterEngine != nil {
				c.SpotterEngine.SetCooldown(c.SpotterCfg.Cooldown)
				_ = c.SpotterEngine.SaveConfig("")
			}
			fmt.Fprintf(c.Out, "Spotter cooldown set to %v (saved)\n", c.SpotterCfg.Cooldown)
			return false, nil
		case "debug":
			dbg := true
			if len(fields) >= 3 && (fields[2] == "off" || fields[2] == "0" || fields[2] == "false") {
				dbg = false
			}
			c.SpotterCfg.Debug = dbg
			if c.SpotterEngine != nil {
				c.SpotterEngine.SetDebug(dbg)
				_ = c.SpotterEngine.SaveConfig("")
			}
			fmt.Fprintf(c.Out, "Spotter debug logging: %v (saved)\n", dbg)
			return false, nil
		case "save":
			path := ""
			if len(fields) >= 3 {
				path = fields[2]
			}
			if c.SpotterEngine != nil {
				if err := c.SpotterEngine.SaveConfig(path); err != nil {
					return false, fmt.Errorf("save config: %w", err)
				}
			}
			fmt.Fprintln(c.Out, "Spotter configuration saved successfully.")
			return false, nil
		case "load":
			path := ""
			if len(fields) >= 3 {
				path = fields[2]
			}
			if c.SpotterEngine != nil {
				if err := c.SpotterEngine.LoadConfig(path); err != nil {
					return false, fmt.Errorf("load config: %w", err)
				}
				c.SpotterCfg = c.SpotterEngine.Config()
			}
			fmt.Fprintln(c.Out, "Spotter configuration loaded successfully.")
			return false, nil
		case "live":
			sec := 60
			if len(fields) >= 3 {
				if s, err := strconv.Atoi(fields[2]); err == nil && s > 0 {
					sec = s
				}
			}
			return false, c.testSpotterListening(sec)
		case "listen", "test":
			sec := 5
			if len(fields) >= 3 {
				if s, err := strconv.Atoi(fields[2]); err == nil && s > 0 {
					sec = s
				}
			}
			return false, c.testSpotterListening(sec)
		default:
			return false, c.showSpotter()
		}

	case "listen", "live":
		sec := 60
		if len(fields) >= 2 {
			if s, err := strconv.Atoi(fields[1]); err == nil && s > 0 {
				sec = s
			}
		}
		return false, c.testSpotterListening(sec)

	case "station", "platform":
		return false, c.showStation(fields[1:])

	case "alice", "ask":
		if len(fields) < 2 {
			return false, errors.New("usage: alice <query>")
		}
		return false, c.askAlice(strings.Join(fields[1:], " "))

	case "volume", "vol":
		if len(fields) == 1 {
			return false, c.printVolume()
		}
		v, err := strconv.Atoi(fields[1])
		if err != nil || v < 0 || v > 100 {
			return false, fmt.Errorf("volume must be an integer 0..100, got %q", fields[1])
		}
		return false, c.setVolume(v)

	case "play":
		return false, c.play()

	case "play-track":
		if len(fields) < 2 {
			return false, errors.New("usage: play-track <track_id>")
		}
		return false, c.playTrack(fields[1])

	case "pause":
		return false, c.pause()

	case "stop":
		return false, c.stop()

	case "next":
		return false, c.next()

	case "prev":
		return false, c.prev()

	case "state", "status":
		return false, c.showState()

	case "info":
		return false, c.showInfo()

	case "glagol":
		if len(fields) < 2 {
			return false, c.probeGlagol()
		}
		return false, c.sendGlagol(fields[1], fields[2:])

	case "spotify":
		if len(fields) < 2 {
			return false, c.showSpotifyStatus()
		}
		return false, c.handleSpotifyCommand(fields[1], fields[2:])

	default:
		return false, fmt.Errorf("unknown command %q (type 'help' for available commands)", fields[0])
	}
}

func (c *CLI) printBanner() {
	fmt.Fprintln(c.Out, "============================================================")
	fmt.Fprintln(c.Out, "          OpenQuasar Client Interactive Console             ")
	fmt.Fprintln(c.Out, "============================================================")
	if c.QuasarCfg != nil && c.QuasarCfg.Authd.DeviceName != "" {
		fmt.Fprintf(c.Out, "Device: %s\n", c.QuasarCfg.Authd.DeviceName)
	}
	fmt.Fprintf(c.Out, "Glagol API Port: %d\n", c.GlagolPort)
	fmt.Fprintln(c.Out, "Shortcuts: [p] Play/Pause  [+] Vol+  [-] Vol-  [s] State  [g] Glagol  [x] Exit")
	fmt.Fprintln(c.Out, "Type 'help' for full command list.")
	fmt.Fprintln(c.Out, "------------------------------------------------------------")
}

func (c *CLI) printHelp() {
	fmt.Fprintln(c.Out, `
Commands:
  volume <0..100>   - установить громкость звука
  volume            - показать текущую громкость
  play              - начать воспроизведение
  pause             - приостановить воспроизведение
  stop              - остановить воспроизведение
  next              - следующий трек
  prev              - предыдущий трек
  state             - показать текущее состояние (JSON)
  info              - показать параметры устройства и quasar.cfg
  glagol <cmd> [val]- отправить команду в локальный Glagol API :1961
  glagol            - проверить доступность Glagol API
  help              - показать эту справку
  exit / quit       - выход

Single-key Shortcuts:
  [p] Play/Pause Toggle   [+] Volume +5%     [-] Volume -5%
  [o] Pause               [n] Next Track     [l] Prev Track
  [s] Show State          [i] Show Info      [g] Glagol Probe
  [x] / [q] Exit
`[1:])
}

func (c *CLI) setVolume(vol int) error {
	if c.Audio.AudioAvailable() {
		if err := c.Audio.SetVolume(vol); err != nil {
			return fmt.Errorf("audio set volume: %w", err)
		}
	}
	if c.Handler != nil {
		p, _ := json.Marshal(map[string]int{"volume": vol})
		c.Handler.HandleCommand(context.Background(), wire.CmdVolumeSet, p)
	}
	fmt.Fprintf(c.Out, "Volume set to %d%%\n", vol)
	return nil
}

func (c *CLI) adjustVolume(delta int) error {
	cur := 35
	if c.Audio.AudioAvailable() {
		if v, err := c.Audio.Volume(); err == nil {
			cur = v
		}
	} else if c.Handler != nil {
		st := c.Handler.State()
		if st != nil && st.Volume != nil {
			cur = *st.Volume
		}
	}
	target := cur + delta
	if target < 0 {
		target = 0
	}
	if target > 100 {
		target = 100
	}
	return c.setVolume(target)
}

func (c *CLI) printVolume() error {
	if c.Audio.AudioAvailable() {
		if v, err := c.Audio.Volume(); err == nil {
			fmt.Fprintf(c.Out, "Current volume: %d%% (via ALSA)\n", v)
			return nil
		}
	}
	if c.Handler != nil {
		st := c.Handler.State()
		if st != nil && st.Volume != nil {
			fmt.Fprintf(c.Out, "Current volume: %d%% (via state)\n", *st.Volume)
			return nil
		}
	}
	fmt.Fprintln(c.Out, "Volume not available")
	return nil
}

func (c *CLI) togglePlay() error {
	playing := false
	if c.Audio.AudioAvailable() {
		p, err := c.Audio.Playing()
		if err == nil {
			playing = p
		}
	} else if c.Handler != nil {
		st := c.Handler.State()
		if st != nil && st.Playing != nil {
			playing = *st.Playing
		}
	}

	if playing {
		return c.pause()
	}
	return c.play()
}

func (c *CLI) play() error {
	if c.Audio.AudioAvailable() {
		c.Audio.Play()
	}
	if c.Handler != nil {
		c.Handler.HandleCommand(context.Background(), wire.CmdPlaybackPlay, nil)
	}
	fmt.Fprintln(c.Out, "Playback: PLAYING")
	return nil
}

func (c *CLI) pause() error {
	if c.Audio.AudioAvailable() {
		c.Audio.Pause()
	}
	if c.Handler != nil {
		c.Handler.HandleCommand(context.Background(), wire.CmdPlaybackPause, nil)
	}
	fmt.Fprintln(c.Out, "Playback: PAUSED")
	return nil
}

func (c *CLI) stop() error {
	if c.Media != nil {
		if err := c.Media.Stop(); err != nil {
			return err
		}
	}
	if c.Audio.AudioAvailable() {
		c.Audio.Stop()
	}
	if c.Handler != nil {
		c.Handler.HandleCommand(context.Background(), wire.CmdPlaybackStop, nil)
	}
	fmt.Fprintln(c.Out, "Playback: STOPPED")
	return nil
}

func (c *CLI) next() error {
	if c.Audio.AudioAvailable() {
		c.Audio.Next()
	}
	if c.Handler != nil {
		c.Handler.HandleCommand(context.Background(), wire.CmdPlaybackNext, nil)
	}
	fmt.Fprintln(c.Out, "Playback: NEXT TRACK")
	return nil
}

func (c *CLI) prev() error {
	if c.Audio.AudioAvailable() {
		c.Audio.Prev()
	}
	if c.Handler != nil {
		c.Handler.HandleCommand(context.Background(), wire.CmdPlaybackPrev, nil)
	}
	fmt.Fprintln(c.Out, "Playback: PREVIOUS TRACK")
	return nil
}

func (c *CLI) showState() error {
	if c.Handler == nil {
		fmt.Fprintln(c.Out, "Handler not initialized")
		return nil
	}
	st := c.Handler.State()
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	fmt.Fprintln(c.Out, string(b))
	return nil
}

func (c *CLI) showInfo() error {
	res := map[string]any{}
	if c.QuasarCfg != nil {
		res["device_name"] = c.QuasarCfg.Authd.DeviceName
		res["firmware"] = c.QuasarCfg.Common.SoftwareVersion
		res["uniproxy_url"] = c.QuasarCfg.Aliced.UniProxyUrl
		res["backend_url"] = c.QuasarCfg.Common.BackendUrl
		res["arpc_url"] = c.QuasarCfg.ArpcClient.ServerUrl
		res["glagol_external_port"] = c.QuasarCfg.Glagold.ExternalPort
		res["glagol_internal_port"] = c.QuasarCfg.Glagold.Port
		res["authd_port"] = c.QuasarCfg.Authd.Port
	}
	if c.Handler != nil {
		res["capabilities"] = c.Handler.Capabilities()
	}
	b, _ := json.MarshalIndent(res, "", "  ")
	fmt.Fprintln(c.Out, string(b))
	return nil
}

func (c *CLI) probeGlagol() error {
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(c.GlagolPort))
	dialer := websocket.Dialer{
		TLSClientConfig:  &tls.Config{InsecureSkipVerify: true, ServerName: "localhost"},
		HandshakeTimeout: 2 * time.Second,
	}
	conn, resp, err := dialer.Dial("wss://"+addr+"/", nil)
	if err != nil {
		return fmt.Errorf("Glagol WS connection failed on %s: %w", addr, err)
	}
	defer conn.Close()

	fmt.Fprintf(c.Out, "Glagol WS CONNECTED on %s! (Server: %s)\n", addr, resp.Header.Get("Server"))

	req := glagol.InboundMessage{
		ConversationToken: "cli-probe-token",
		ID:                "cli-probe",
		SentTime:          time.Now().UnixMilli(),
		Payload:           glagol.InboundPayload{Command: "softwareVersion"},
	}
	conn.WriteJSON(req)

	var reply glagol.OutboundReply
	if err := conn.ReadJSON(&reply); err != nil {
		return fmt.Errorf("read Glagol reply: %w", err)
	}
	b, _ := json.MarshalIndent(reply, "", "  ")
	fmt.Fprintln(c.Out, string(b))
	return nil
}

func (c *CLI) sendGlagol(command string, args []string) error {
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(c.GlagolPort))
	dialer := websocket.Dialer{
		TLSClientConfig:  &tls.Config{InsecureSkipVerify: true, ServerName: "localhost"},
		HandshakeTimeout: 2 * time.Second,
	}
	conn, _, err := dialer.Dial("wss://"+addr+"/", nil)
	if err != nil {
		return fmt.Errorf("connect to Glagol %s: %w", addr, err)
	}
	defer conn.Close()

	payload := glagol.InboundPayload{Command: command}
	if command == "setVolume" && len(args) > 0 {
		v, err := strconv.ParseFloat(args[0], 64)
		if err == nil {
			if v > 1.0 {
				v = v / 100.0 // поддержка как 0..1, так и 0..100
			}
			payload.Volume = &v
		}
	}

	req := glagol.InboundMessage{
		ConversationToken: "cli-cmd-token",
		ID:                fmt.Sprintf("cli-%d", time.Now().UnixMilli()),
		SentTime:          time.Now().UnixMilli(),
		Payload:           payload,
	}
	if err := conn.WriteJSON(req); err != nil {
		return fmt.Errorf("write Glagol JSON: %w", err)
	}

	var reply glagol.OutboundReply
	if err := conn.ReadJSON(&reply); err != nil {
		return fmt.Errorf("read Glagol reply: %w", err)
	}
	b, _ := json.MarshalIndent(reply, "", "  ")
	fmt.Fprintln(c.Out, string(b))
	return nil
}

func stripOuterQuotes(s string) string {
	s = strings.TrimSpace(s)
	for len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			s = strings.TrimSpace(s[1 : len(s)-1])
		} else {
			break
		}
	}
	return s
}

func (c *CLI) askAlice(query string) error {
	if c.Alice == nil {
		return errors.New("alice voice client is not enabled")
	}
	query = stripOuterQuotes(uniproxy.SanitizeUTF8(query))
	if query == "" {
		return errors.New("alice query cannot be empty")
	}
	fmt.Fprintf(c.Out, "Sending query to Alice: %q...\n", query)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	resp, err := c.Alice.Ask(ctx, query)
	if err != nil {
		return fmt.Errorf("alice error: %w", err)
	}
	fmt.Fprintf(c.Out, "Alice: %s\n", resp)
	// Ожидаем окончания воспроизведения аудио и запуска музыки
	time.Sleep(2 * time.Second)
	if c.Media != nil {
		for i := 0; i < 50; i++ {
			st, _ := c.Media.GetState()
			if st == media.StatePlaying {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		for {
			st, _ := c.Media.GetState()
			if st == media.StatePlaying {
				time.Sleep(500 * time.Millisecond)
			} else {
				break
			}
		}
	}
	return nil
}

func (c *CLI) playTrack(trackID string) error {
	token := c.MusicToken
	if token == "" {
		token = os.Getenv("YANDEX_MUSIC_TOKEN")
	}
	if token == "" {
		return errors.New("music token is required; configure account_storage.dat or set YANDEX_MUSIC_TOKEN")
	}
	ymClient := yandexmusic.NewClient(token)
	fmt.Fprintf(c.Out, "Resolving track %s with Yandex Music API...\n", trackID)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	directURL, err := ymClient.ResolveTrackURL(ctx, trackID)
	if err != nil {
		return fmt.Errorf("resolve track url: %w", err)
	}
	fmt.Fprintln(c.Out, "Starting MP3 decoding and ALSA playback...")

	if c.interactive && c.Media != nil {
		return c.Media.PlayURL(context.Background(), directURL, media.TrackMetadata{Type: "track"})
	}
	if c.AudioStream != nil {
		return yandexmusic.PlayMP3StreamWithPlayer(context.Background(), directURL, func(pCtx context.Context, r io.Reader, rate int) error {
			return c.AudioStream.PlayReaderStream(pCtx, r, fmt.Sprintf("audio/x-pcm;rate=%d;channels=2", rate))
		})
	}
	return yandexmusic.PlayMP3Stream(context.Background(), directURL)
}

func (c *CLI) showStation(args []string) error {
	if len(args) > 0 && args[0] == "list" {
		fmt.Fprintln(c.Out, "Registered Station Profiles (YASS):")
		for _, name := range yassdevice.ModelIDs() {
			fmt.Fprintf(c.Out, "  - %s\n", name)
		}
		return nil
	}

	if c.Station == nil {
		fmt.Fprintln(c.Out, "Station hardware profile: none (generic / unattached)")
		fmt.Fprintln(c.Out, "Use 'station list' to view supported profiles.")
		return nil
	}

	info := c.Station.System().Info()
	fmt.Fprintln(c.Out, "============================================================")
	fmt.Fprintln(c.Out, "             Station Hardware Platform Profile              ")
	fmt.Fprintln(c.Out, "============================================================")
	fmt.Fprintf(c.Out, "  ID:          %s\n", c.Station.ID())
	fmt.Fprintf(c.Out, "  Name:        %s\n", c.Station.Name())
	fmt.Fprintf(c.Out, "  Platform:    %s\n", c.Station.Platform())
	fmt.Fprintf(c.Out, "  Model:       %s\n", info.Model)
	if len(info.Features) > 0 {
		fmt.Fprintf(c.Out, "  Features:    %s\n", strings.Join(info.Features, ", "))
	}
	fmt.Fprintln(c.Out, "------------------------------------------------------------")
	return nil
}

// gainDisplay форматирует указатель mic gain: nil — «не управлялся».
func gainDisplay(g *int) string {
	if g == nil {
		return "not set"
	}
	return fmt.Sprintf("%d", *g)
}

func (c *CLI) showSpotter() error {
	cfg := c.SpotterCfg
	if c.SpotterEngine != nil {
		cfg = c.SpotterEngine.Config()
	}
	fmt.Fprintln(c.Out, "============================================================")
	fmt.Fprintln(c.Out, "              OpenQuasar Neural Spotter Settings            ")
	fmt.Fprintln(c.Out, "============================================================")
	fmt.Fprintf(c.Out, "  Enabled:        %v\n", cfg.Enabled)
	fmt.Fprintf(c.Out, "  Keyword:        %q\n", cfg.Keyword)
	fmt.Fprintf(c.Out, "  Sensitivity:    %s (low | medium | high)\n", cfg.Sensitivity)
	fmt.Fprintf(c.Out, "  Threshold:      %.2f\n", cfg.Threshold)
	fmt.Fprintf(c.Out, "  Min Amplitude:  %d (speech gate)\n", cfg.MinAmplitude)
	fmt.Fprintf(c.Out, "  Mic PDM Gain:   %s / 48 (ALSA digital boost)\n", gainDisplay(cfg.MicGain))
	fmt.Fprintf(c.Out, "  Cooldown:       %v\n", cfg.Cooldown)
	fmt.Fprintf(c.Out, "  Debug Logging:  %v\n", cfg.Debug)
	fmt.Fprintf(c.Out, "  Backend:        pure-Go (clean-room PhoneticSpotter)\n")
	fmt.Fprintln(c.Out, "------------------------------------------------------------")
	fmt.Fprintln(c.Out, "Config commands:")
	fmt.Fprintln(c.Out, "  spotter keyword <alisa|yandex>     - сменить ключевое слово")
	fmt.Fprintln(c.Out, "  spotter sensitivity <low|med|high> - уровень чувствительности")
	fmt.Fprintln(c.Out, "  spotter threshold <0.1..1.0>       - порог срабатывания")
	fmt.Fprintln(c.Out, "  spotter gain <0..48>               - аппаратное усиление микрофонов")
	fmt.Fprintln(c.Out, "  spotter min-amp <100..2000>        - порог минимальной громкости речи")
	fmt.Fprintln(c.Out, "  spotter debug on/off               - подробные логи переходов фонем")
	fmt.Fprintln(c.Out, "  spotter save [path] / load [path]  - сохранить/загрузить конфиг")
	fmt.Fprintln(c.Out, "  spotter test [seconds]             - интерактивный тест микрофона")
	return nil
}

func (c *CLI) triggerWakeWord() error {
	fmt.Fprintf(c.Out, "[spotter] wake-word triggered (%q)!\n", c.SpotterCfg.Keyword)
	if c.AudioStream != nil {
		_ = c.AudioStream.PlayEarcon(context.Background(), "start")
	}
	if c.Alice != nil {
		err := c.askAlice("Привет")
		time.Sleep(500 * time.Millisecond)
		return err
	}
	return nil
}

func (c *CLI) testSpotterListening(seconds int) error {
	if seconds <= 0 {
		seconds = 5
	}
	if seconds > 60 {
		seconds = 60
	}
	sharedMode := c.SpotterEngine != nil && c.SpotterEngine.Running()
	if !sharedMode && (c.AudioStream == nil || !c.AudioStream.CaptureAvailable()) {
		return errors.New("audio capture is not available")
	}
	fmt.Fprintf(c.Out, "Listening to microphone for %d seconds (say %q)...\n", seconds, c.SpotterCfg.Keyword)
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(seconds)*time.Second)
	defer cancel()

	var readChunk func() ([]byte, bool)
	if sharedMode {
		// Reuse the running spotter stream rather than opening a competing capture handle.
		if c.SpotterEngine.MicMuted() {
			fmt.Fprintln(c.Out, "Warning: microphone is hardware-muted; waiting for unmute...")
		}
		streamCh, unsub := c.SpotterEngine.SubscribeAudio()
		defer unsub()
		readChunk = func() ([]byte, bool) {
			select {
			case <-ctx.Done():
				return nil, false
			case frame, ok := <-streamCh:
				return frame, ok
			}
		}
	} else {
		stream, err := c.AudioStream.StartCapture(ctx, 16000, 1)
		if err != nil {
			return fmt.Errorf("start capture (is background openquasar daemon running? stop with 'killall openquasar-client'): %w", err)
		}
		defer stream.Close()

		buf := make([]byte, 320)
		// Пропускаем первые 200 мс для стабилизации PDM-микрофонов
		for i := 0; i < 20; i++ {
			if _, err := io.ReadFull(stream, buf); err != nil {
				return fmt.Errorf("microphone capture failed (device busy or no stream): %w", err)
			}
		}
		readChunk = func() ([]byte, bool) {
			if _, err := io.ReadFull(stream, buf); err != nil {
				return nil, false
			}
			return buf, true
		}
	}

	cfg := c.SpotterCfg
	cfg.Enabled = true
	engine := spotter.NewEngine(cfg, c.AudioStream, c.Log)
	engine.SetSuppressed(false)

	var maxScore float32 = 0
	var maxAmp int16 = 0
	triggered := false
	nChunks := 0
	startTime := time.Now()

	for {
		chunk, ok := readChunk()
		if !ok {
			break
		}
		nChunks++
		var chunkAmp int16 = 0
		for i := 0; i < len(chunk)/2; i++ {
			s := int16(binary.LittleEndian.Uint16(chunk[i*2:]))
			if s < 0 {
				s = -s
			}
			if s > maxAmp {
				maxAmp = s
			}
			if s > chunkAmp {
				chunkAmp = s
			}
		}

		det, score := engine.ProcessChunk(chunk)
		if score > maxScore {
			maxScore = score
		}
		if det && !triggered {
			triggered = true
			fmt.Fprintf(c.Out, "\n>>> WAKE-WORD DETECTED (%q, score=%.3f)! <<<\n", c.SpotterCfg.Keyword, score)

			if !sharedMode {
				// Немедленно воспроизводим звуковой сигнал активации через динамик колонки
				if c.AudioStream != nil {
					chimeCtx, chimeCancel := context.WithTimeout(context.Background(), 2*time.Second)
					_ = c.AudioStream.PlayEarcon(chimeCtx, "start")
					chimeCancel()
				}

				// Вызываем Алису для озвучивания ответа
				if c.Alice != nil {
					go func() {
						askCtx, askCancel := context.WithTimeout(context.Background(), 15*time.Second)
						defer askCancel()
						ans, err := c.Alice.Ask(askCtx, "Привет")
						if err == nil {
							fmt.Fprintf(c.Out, "\nAlice: %s\n> ", ans)
						}
					}()
				}
			}
		}

		if nChunks%10 == 0 {
			stateStr := engine.PhoneticState()
			meter := renderMeter(chunkAmp, 2500)
			fmt.Fprintf(c.Out, "\r[%4.1fs] amp: %5d [%-10s] | phase: %-12s | score: %.2f",
				time.Since(startTime).Seconds(), chunkAmp, meter, stateStr, score)
		}
	}

	elapsed := time.Since(startTime)
	if !sharedMode && nChunks < 100 && elapsed < time.Duration(seconds-2)*time.Second {
		return fmt.Errorf("capture stopped prematurely after %v (%d chunks, ALSA device may be busy)", elapsed, nChunks)
	}

	fmt.Fprintf(c.Out, "\nTest finished (%v, %d chunks): max amplitude=%d/32767, max score=%.3f (threshold=%.2f), triggered=%v\n",
		elapsed.Round(100*time.Millisecond), nChunks, maxAmp, maxScore, c.SpotterCfg.Threshold, triggered)
	return nil
}

func renderMeter(val int16, max int16) string {
	bars := 10
	filled := int(float32(val) / float32(max) * float32(bars))
	if filled > bars {
		filled = bars
	}
	if filled < 0 {
		filled = 0
	}
	return strings.Repeat("#", filled) + strings.Repeat("-", bars-filled)
}

func (c *CLI) showSpotifyStatus() error {
	if c.PlaybackAddon == nil {
		fmt.Fprintln(c.Out, "Playback addon (Spotify) is not enabled (use -spotify flag or configure spotify in client.yaml)")
		return nil
	}
	st := c.PlaybackAddon.State()
	fmt.Fprintln(c.Out, "============================================================")
	fmt.Fprintf(c.Out, "              %s Addon Status                \n", c.PlaybackAddon.ID())
	fmt.Fprintln(c.Out, "============================================================")
	fmt.Fprintf(c.Out, "  Connected:      %v\n", st.Connected)
	fmt.Fprintf(c.Out, "  Logged in:      %v\n", st.LoggedIn)
	fmt.Fprintf(c.Out, "  Status:         %s\n", st.Status)
	fmt.Fprintf(c.Out, "  Volume:         %d%%\n", st.Volume)
	fmt.Fprintf(c.Out, "  Title:          %s\n", st.Title)
	fmt.Fprintf(c.Out, "  Artist:         %s\n", st.Artist)
	fmt.Fprintf(c.Out, "  Album:          %s\n", st.Album)
	fmt.Fprintf(c.Out, "  URI:            %s\n", st.URI)
	fmt.Fprintf(c.Out, "  Duration:       %d s\n", st.DurationS)
	fmt.Fprintln(c.Out, "------------------------------------------------------------")
	fmt.Fprintln(c.Out, "Commands:")
	fmt.Fprintln(c.Out, "  spotify play <query|uri> - запустить трек по названию или URI")
	fmt.Fprintln(c.Out, "  spotify pause            - поставить на паузу")
	fmt.Fprintln(c.Out, "  spotify next / prev      - переключить трек вперед/назад")
	fmt.Fprintln(c.Out, "  spotify vol <0..100>     - установить громкость")
	return nil
}

func (c *CLI) handleSpotifyCommand(cmd string, args []string) error {
	if c.PlaybackAddon == nil {
		return errors.New("spotify addon is not enabled")
	}
	addon := c.PlaybackAddon
	switch cmd {
	case "status":
		return c.showSpotifyStatus()
	case "play":
		if len(args) == 0 {
			return addon.Play()
		}
		q := strings.Join(args, " ")
		fmt.Fprintf(c.Out, "Resolving and playing %q via %s...\n", q, addon.ID())
		return addon.PlayQuery(context.Background(), q)
	case "pause":
		return addon.Pause()
	case "next":
		return addon.Next()
	case "prev":
		return addon.Prev()
	case "vol", "volume":
		if len(args) < 1 {
			return errors.New("usage: spotify vol <0..100>")
		}
		v, err := strconv.Atoi(args[0])
		if err != nil || v < 0 || v > 100 {
			return fmt.Errorf("volume must be 0..100, got %q", args[0])
		}
		return addon.SetVolume(v)
	default:
		return fmt.Errorf("unknown spotify subcommand %q (try: status, play, pause, next, prev, vol)", cmd)
	}
}
