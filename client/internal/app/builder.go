package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/hal"
	"openquasar/client/adapters"
	"openquasar/client/hardware"
	"openquasar/client/internal/control"
	"openquasar/client/internal/settings"
	"openquasar/client/pkg/alarms"
	"openquasar/client/pkg/alice"
	"openquasar/client/pkg/asiod"
	"openquasar/client/pkg/asr"
	"openquasar/client/pkg/bluetooth"
	"openquasar/client/pkg/clientcli"
	"openquasar/client/pkg/cloudsync"
	"openquasar/client/pkg/device"
	"openquasar/client/pkg/glagolbridge"
	"openquasar/client/pkg/media"
	"openquasar/client/pkg/mock"
	"openquasar/client/pkg/multiroom"
	"openquasar/client/pkg/native"
	"openquasar/client/pkg/paths"
	"openquasar/client/pkg/skills"
	"openquasar/client/pkg/smarthome"
	"openquasar/client/pkg/spotify"
	"openquasar/client/pkg/spotter"
	"openquasar/client/pkg/wakeword"
	"openquasar/client/pkg/wifi"
	"openquasar/compatibility/glagol"
	"openquasar/compatibility/speechkit"
	"openquasar/compatibility/uniproxy"
	"openquasar/sdk/ipc"
	"openquasar/sdk/plugin"
)

// Build собирает клиентский Runtime, инициализирует подсистемы и связывает их между собой.
// Аппаратное устройство открывается через YASS (client/hardware); OpenQuasar не содержит
// собственных драйверов станций.
func Build(ctx context.Context, opts Options) (*Runtime, error) {
	if opts.Config == nil {
		return nil, errors.New("app: client config is required")
	}
	lg := opts.Logger
	if lg == nil {
		lg = log.Default()
	}

	cfg := opts.Config
	srv, err := settings.Open(opts.SettingsPath)
	if err != nil {
		return nil, fmt.Errorf("open client settings: %w", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	built := false
	defer func() {
		if !built {
			cancel()
		}
	}()
	rt := &Runtime{opts: opts, lg: lg, cancel: cancel}

	// 1. Открытие аппаратного устройства через YASS: детекция модели
	// (device-tree → sysfs → ALSA → generic) или явный override; режим mock
	// использует встроенный mock-HAL YASS.
	timersPath := cfg.TimersPath
	if timersPath == "" {
		timersPath = "/data/openquasar/timers.json"
	}
	muteStatePath := cfg.LiteMuteStatePath
	if muteStatePath == "" && cfg.Mode != "mock" {
		muteStatePath = filepath.Join(filepath.Dir(timersPath), "speaker_mute.json")
	}
	hwOpts := hardware.Options{
		Model:               opts.StationOverride,
		LiteVolumeStatePath: cfg.LiteVolumeStatePath,
		LiteMuteStatePath:   muteStatePath,
		Logger:              lg,
	}
	if cfg.Mode == "mock" {
		hwOpts.Mock = true
	}
	dev, err := hardware.Open(hwOpts)
	if err != nil {
		return nil, fmt.Errorf("hardware open: %w", err)
	}
	rt.Device = dev

	info := dev.HAL().System().Info()
	if opts.StationOverride != "" || cfg.Mode != "mock" {
		if opts.StationOverride != "" || cfg.Device.Platform == "" || cfg.Device.Platform == "unknown" {
			if p := dev.HAL().Platform(); p != "" {
				cfg.Device.Platform = p
			}
		}
		if opts.StationOverride != "" || cfg.Device.Model == "" || cfg.Device.Model == "unsupported" || cfg.Device.Model == "openquasar-reference" {
			if m := dev.Model(); m != "" {
				cfg.Device.Model = m
			}
		}
		if cfg.Device.Name == "" || (opts.StationOverride != "" && cfg.Device.Name == "OpenQuasar Reference Device") {
			if n := dev.HAL().Name(); n != "" {
				cfg.Device.Name = n
			}
		}
	}
	lg.Printf("[app] active hardware station: %s (%s, platform: %s, features: %d)",
		dev.HAL().Name(), dev.Model(), dev.HAL().Platform(), len(info.Features))

	// 2. Единый владелец ввода — fan-out хаб YASS
	inputHub := dev.InputHub()
	rt.InputHub = inputHub

	// 3. Базовые аппаратные адаптеры над YASS HAL
	rawHAL := dev.HAL()
	micCaptureBlocked := func() bool {
		muted, known := inputHub.MicMuteState()
		if muted || known {
			return muted
		}
		if input, ok := rawHAL.Input().(hal.InputInfoController); ok && !dev.Capabilities().Has(capability.FeatureInputMicSw) {
			state := input.InputState()
			return state.MicMuted || state.MicSwitchAvailable || !state.MicSwitchConfirmedAbsent
		}
		return true
	}
	limited := settings.LimitAudio(rawHAL.Audio())
	maximum, err := srv.Bind(settings.Binding{
		Schema:  plugin.IntSetting("audio.maximum_volume", "Maximum volume for Client-controlled mixer writes", 100, 0, 100),
		Initial: 100, Apply: func(next, _ json.RawMessage) (func() error, error) {
			return limited.ApplyLimit(settings.Decode[int](next))
		},
	})
	if err == nil {
		_, err = limited.ApplyLimit(settings.Decode[int](maximum))
	}
	if err != nil {
		_ = rt.Close()
		return nil, fmt.Errorf("maximum volume: %w", err)
	}
	priorityLED := hardware.WithFilePatterns(rawHAL.LED())
	stationHAL := limitedStation{StationHAL: rawHAL, audio: limited, led: priorityLED}
	audioAdapter := hardware.NewAudioAdapter(stationHAL.Audio())
	streamAdapter := hardware.NewStreamAdapter(rawHAL.Audio())
	ledAdapter := hardware.NewLEDAdapter(stationHAL.LED())

	rt.HAL = rawHAL
	rt.AudioAdapter = audioAdapter
	rt.StreamAdapter = streamAdapter
	rt.LEDAdapter = ledAdapter

	// 4. Таймеры и медиаплеер
	timerMgr := alarms.NewTimerManager(audioAdapter, streamAdapter, stationHAL.LED(), lg)
	mediaPlayer := media.NewMediaPlayer(audioAdapter, streamAdapter, stationHAL.LED(), lg)
	rt.TimerMgr = timerMgr
	rt.MediaPlayer = mediaPlayer

	// Объединяем управление громкостью железа и медиаплеером
	audioAdapter = hardware.NewAudioAdapter(stationHAL.Audio(), mediaControls{player: mediaPlayer})
	rt.AudioAdapter = audioAdapter

	// Персистентность таймеров/будильников на flash — паритет с оригинальным
	// Quasar: будильники переживают перезагрузку устройства.
	if err := timerMgr.SetPersistPath(timersPath); err != nil {
		lg.Printf("[app] warning: timer persistence: %v", err)
	} else {
		lg.Printf("[app] timer persistence enabled: %s", timersPath)
	}

	// 5. Вспомогательные менеджеры (Bluetooth / WiFi)
	rt.BluetoothMgr = bluetooth.NewManager("", audioAdapter, stationHAL.LED(), lg)
	rt.BluetoothMgr.SetSharedHardwareAudio(resolveBluetoothSharedAudioRouting(rawHAL, cfg.Device.Model, cfg.Device.Platform, lg))
	rt.WiFiMgr = wifi.NewManager("wlan0", cfg.Cloud.ScbhURL, lg)

	// 6. Multiroom & ASIO (если не в режиме чистого CLI)
	if !opts.CLIMode {
		if opts.MultiroomEnabled {
			rt.MultiroomMgr = multiroom.NewManager(paths.MultiroomPort, mediaPlayer, lg)
			if err := rt.MultiroomMgr.AttachMediaPlayer(mediaPlayer, streamAdapter, nil); err != nil {
				lg.Printf("[app] multiroom media bridge warning: %v", err)
			}
			if err := rt.MultiroomMgr.Start(ctx); err != nil {
				_ = rt.Close()
				return nil, fmt.Errorf("multiroom start: %w", err)
			}
		}

		if opts.ASIOEnabled {
			rt.ASIOMux = asiod.NewMultiplexer(asiod.DefaultPortsConfig(), rt.WiFiMgr, mediaPlayer, cfg.Cloud.Token, cfg.Device.Firmware, lg)
			if err := rt.ASIOMux.Start(ctx); err != nil {
				_ = rt.Close()
				return nil, fmt.Errorf("asio start: %w", err)
			}
		}
	}

	// 7. Менеджер бизнес-плагинов (команды Wire v1, директивы, wake-word)
	pluginMgr := plugin.NewManager(stationHAL, lg)
	rt.PluginMgr = pluginMgr
	srv.BindPlugins(pluginMgr)
	rt.settings = srv

	// 9. Обработчик команд устройства (Mock или Native)
	displaySync := control.NewDisplaySync(control.DisplaySyncConfig{
		Display: stationHAL.Display(),
		Logger:  lg,
	})
	var spotterRef atomic.Pointer[spotter.Engine]
	var aliceCoordRef atomic.Pointer[alice.Coordinator]
	var multiroomRef atomic.Pointer[multiroom.Manager]
	multiroomRef.Store(rt.MultiroomMgr)
	var spotifyAddon adapters.PlaybackAddon
	var h device.Handler
	var nativeDevice *native.Device
	var mrCtrl native.MultiroomController
	if rt.MultiroomMgr != nil {
		mrCtrl = &nativeMultiroomController{mgr: rt.MultiroomMgr, stream: streamAdapter}
	}
	if cfg.Mode == "mock" {
		h = mock.New(cfg, lg)
	} else {
		nativeDevice = native.New(native.Deps{
			Audio:     audioAdapter,
			Stream:    streamAdapter,
			Info:      adapters.QuasarInfoAdapter{Cfg: opts.QuasarConfig, CfgPath: opts.QuasarCfgPath, Platform: cfg.Device.Platform},
			LED:       ledAdapter,
			Input:     hardware.NewInputAdapter(inputHub),
			Display:   displaySync,
			Timers:    timerMgr,
			Multiroom: mrCtrl,
			Sys:       hardware.NewSystemState(stationHAL.System()),
			ExtraState: func() map[string]string {
				out := map[string]string{}
				if sp := spotterRef.Load(); sp != nil && sp.Running() {
					out["aec_active"] = strconv.FormatBool(sp.AECActive())
				}
				if cfg.Voice.Enabled {
					vp := cfg.Voice.Provider
					if vp == "" {
						vp = "alice"
					}
					out["voice_provider"] = vp
				}
				if coord := aliceCoordRef.Load(); coord != nil {
					if ap := coord.ASRProvider(); ap != "" {
						out["asr_provider"] = ap
						out["asr_status"] = voiceProviderStatus(ap)
					}
					if tp := coord.TTSProvider(); tp != "" {
						out["tts_provider"] = tp
						out["tts_status"] = voiceProviderStatus(tp)
					}
					if pol := coord.AssistantPolicy(); pol.Mode != "" {
						out["assistant_mode"] = string(pol.Mode)
					}
					if turn, ok := coord.LastVoiceTurn(); ok {
						exportVoiceTurnExtra(out, turn)
					}
				}
				if mr := multiroomRef.Load(); mr != nil {
					diag := mr.Diagnostics()
					out["multiroom_role"] = string(diag.Role)
					out["multiroom_experimental"] = strconv.FormatBool(diag.Experimental)
					out["multiroom_experimental_pcm"] = strconv.FormatBool(diag.ExperimentalPCM)
					out["multiroom_pcm_bridge"] = strconv.FormatBool(diag.PCMBridgeAttached)
					out["multiroom_payload_encrypted"] = strconv.FormatBool(diag.PayloadEncrypted)
					out["multiroom_hw_verified"] = strconv.FormatBool(diag.PhysicalHWVerified)
					out["multiroom_peers"] = strconv.Itoa(diag.PeerCount)
					out["multiroom_pcm_peers"] = strconv.Itoa(diag.PCMPeerCount)
					out["multiroom_output_delay_ms"] = strconv.FormatFloat(diag.OutputDelayMs, 'f', 2, 64)
					if diag.SessionID != "" {
						out["multiroom_session_id"] = diag.SessionID
					}
					if diag.ClockSync.SampleCount > 0 {
						out["multiroom_sync_converged"] = strconv.FormatBool(diag.ClockSync.Converged)
						out["multiroom_sync_offset_us"] = strconv.FormatFloat(float64(diag.ClockSync.EstimatedOffsetNs)/1000.0, 'f', 1, 64)
					}
					if diag.PCMFramesSent > 0 {
						out["multiroom_pcm_frames_sent"] = strconv.FormatUint(diag.PCMFramesSent, 10)
					}
				}
				if len(out) == 0 {
					return nil
				}
				return out
			},
			TrackState: func() map[string]string {
				if st, meta := mediaPlayer.GetState(); st == media.StatePlaying {
					track := map[string]string{"provider": "media"}
					if meta.Title != "" {
						track["title"] = meta.Title
					}
					if meta.Artist != "" {
						track["artist"] = meta.Artist
					}
					if meta.Album != "" {
						track["album"] = meta.Album
					}
					if meta.URL != "" {
						track["url"] = meta.URL
					}
					return track
				}
				if spotifyAddon != nil {
					if st := spotifyAddon.State(); st.Status == "playing" {
						track := map[string]string{"provider": "spotify"}
						if st.Title != "" {
							track["title"] = st.Title
						}
						if st.Artist != "" {
							track["artist"] = st.Artist
						}
						if st.Album != "" {
							track["album"] = st.Album
						}
						if st.URI != "" {
							track["url"] = st.URI
						}
						return track
					}
				}
				return nil
			},
			Router:   pluginMgr,
			Features: info.Features,
			Log:      lg,
		})
		mediaPlayer.SetOnStateChange(func(media.PlayerState, media.TrackMetadata) {
			nativeDevice.NotifyStateChanged()
		})
		timerMgr.SetOnChange(func() {
			if nativeDevice != nil {
				nativeDevice.NotifyStateChanged()
			}
		})
		h = nativeDevice
	}
	rt.Handler = h

	// 10. Прямая синхронизация с облаком Яндекса (cloudsync)
	if !opts.CLIMode && cfg.Cloud.Enabled {
		rt.CloudClient = NewCloudProvider(cfg)
		cloudSyncCfg := cloudsync.Config{
			DeviceID:             cfg.DeviceID,
			Platform:             cfg.Device.Platform,
			Version:              cfg.Device.Firmware,
			Token:                cfg.Cloud.Token,
			UserConfigCachePath:  cfg.Cloud.UserConfigCachePath,
			OTAScriptPath:        cfg.Cloud.OTAScriptPath,
			AutoUpdate:           cfg.Cloud.AutoUpdate,
			ConnectivityInterval: cfg.Cloud.ConnectivityInterval,
			SyncInterval:         cfg.Cloud.SyncInterval,
			MetricsInterval:      cfg.Cloud.MetricsInterval,
			OTAInterval:          cfg.Cloud.OTAInterval,
		}
		rt.CloudMgr = cloudsync.New(cloudSyncCfg, rt.CloudClient, lg)
		rt.CloudMgr.Start(ctx)
		lg.Printf("[app] Yandex Cloud sync manager started (backend: %s)", cfg.Cloud.BackendURL)
	}

	// 10.5. Дополнение Spotify Soloist (Spotify Connect приемник).
	// Подключается как adapters.PlaybackAddon: ядро клиента не знает о пакете
	// spotify, вся интеграция — через интерфейс и plugin.Manager.
	//
	// В CLI-режиме процессы не дублируются: CLI-сборка не запускает свой
	// Soloist, а подключается по WebSocket к экземпляру фонового демона
	// (AutoStart=false). Иначе каждый cli-вызов порождает конкурирующий
	// процесс с тем же data-каталогом и портом.
	{
		spotifyCfg := spotify.Config{
			Enabled:          true,
			RuntimeDir:       cfg.Spotify.RuntimeDir,
			BinaryPath:       cfg.Spotify.BinaryPath,
			LoaderPath:       cfg.Spotify.LoaderPath,
			LibDir:           cfg.Spotify.LibDir,
			DeviceName:       cfg.Spotify.DeviceName,
			APIKey:           cfg.Spotify.APIKey,
			ClientID:         cfg.Spotify.ClientID,
			ClientSecret:     cfg.Spotify.ClientSecret,
			SearchProxy:      cfg.Spotify.SearchProxy,
			ExtractDir:       cfg.Spotify.ExtractDir,
			UserRefreshToken: cfg.Spotify.UserRefreshToken,
			DataDir:          cfg.Spotify.DataDir,
			CacheDir:         cfg.Spotify.CacheDir,
			WSPort:           cfg.Spotify.WSPort,
			CacheLimitMB:     cfg.Spotify.CacheLimitMB,
			InitialVol:       cfg.Spotify.InitialVol,
			AutoStart:        cfg.Spotify.AutoStart && !opts.CLIMode,
			EnableZram:       cfg.Spotify.EnableZram,
		}
		spotifyMgr := spotify.NewManager(spotifyCfg, lg)
		adapter := spotify.NewAdapter(spotifyMgr.Client(), spotifyMgr.Resolver(), lg)
		adapter.SetMediaPlayer(mediaPlayer)
		// Громкость Spotify применяется через ALSA-микшер станции (см. Adapter).
		adapter.SetVolumeControl(
			func(v int) error {
				err := stationHAL.Audio().SetVolume(v)
				if nativeDevice != nil {
					nativeDevice.NotifyStateChanged()
				}
				return err
			},
			func() (int, error) { return stationHAL.Audio().Volume() },
		)
		adapter.SetSharedHardwareAudio(true)
		adapter.SetPCMProbe(func() (string, error) {
			if stationHAL.Audio() == nil {
				return "unknown", adapters.ErrUnavailable
			}
			return spotify.ProbeSystemPlaybackPCM()
		})
		spotifyAddon = adapter
		if nativeDevice != nil {
			nativeDevice.SetAddon(spotifyAddon)
		}

		rt.SpotifyMgr = spotifyMgr
		// Регистрация плагина Spotify (Wire-команды spotify.*)
		spotifyPlugin := spotify.NewPlugin(spotifyMgr, adapter)
		if err := pluginMgr.RegisterOptional(spotifyPlugin, cfg.Spotify.Enabled); err != nil {
			_ = rt.Close()
			return nil, err
		}
	}

	mediaPlayer.SetOnBeforePlay(func() {
		if spotifyAddon != nil && spotifyAddon.State().Status == "playing" {
			_ = spotifyAddon.Pause()
		}
	})
	timerMgr.SetOnRingFocus(func() func() {
		relMedia := mediaPlayer.Suspend()
		relSpotify := func() {}
		if spotifyAddon != nil {
			relSpotify = spotifyAddon.Suspend()
		}
		relBT := func() {}
		if rt.BluetoothMgr != nil {
			relBT = rt.BluetoothMgr.Suspend()
		}
		return func() {
			relBT()
			relSpotify()
			relMedia()
		}
	})

	mediaPlugin := media.NewPlugin(mediaPlayer, filepath.Join(filepath.Dir(timersPath), "radio_stations.json"))
	if err := pluginMgr.Register(mediaPlugin); err != nil {
		lg.Printf("[app] warning: media plugin registration failed: %v", err)
	}
	skillsPlugin := skills.NewPlugin(filepath.Join(filepath.Dir(timersPath), "skills_state.json"))
	if err := pluginMgr.Register(skillsPlugin); err != nil {
		lg.Printf("[app] warning: skills plugin registration failed: %v", err)
	}

	// 10.6. Плагин Bluetooth (BlueZ)
	if rt.BluetoothMgr != nil && cfg.Bluetooth.Enabled {
		if nativeDevice != nil || displaySync != nil || spotifyAddon != nil {
			rt.BluetoothMgr.SetOnVolumeChanged(func(vol int) {
				if spotifyAddon != nil {
					_ = spotifyAddon.SetVolume(vol)
				}
				if displaySync != nil {
					displaySync.ShowVolume(vol)
				}
				if nativeDevice != nil {
					nativeDevice.NotifyStateChanged()
				}
			})
		}
		if !opts.CLIMode {
			rt.BluetoothMgr.StartTransportMonitor()
		}
		btPlugin := bluetooth.NewPlugin(rt.BluetoothMgr)
		if err := pluginMgr.RegisterOptional(btPlugin, cfg.Bluetooth.Enabled); err != nil {
			lg.Printf("[app] warning: bluetooth plugin registration failed: %v", err)
		}
	}

	for _, extension := range opts.Plugins {
		if err := pluginMgr.Register(extension); err != nil {
			lg.Printf("[app] register optional plugin %q: %v", extension.ID(), err)
		}
	}
	if err := bindPluginSettings(srv, pluginMgr, cfg); err != nil {
		_ = rt.Close()
		return nil, err
	}
	if err := pluginMgr.Start(ctx); err != nil {
		_ = rt.Close()
		return nil, err
	}
	if !pluginMgr.IsRunning("spotify") {
		rt.SpotifyMgr = nil
		spotifyAddon = nil
	}
	rt.PlaybackAddon = spotifyAddon

	// 11. Голосовой ассистент (UniProxy Alice, OpenQuasar Local Assistant, или None)
	voiceProvider := "none"
	if cfg.Voice.Enabled {
		voiceProvider = cfg.Voice.Provider
		if voiceProvider == "" {
			voiceProvider = "alice"
		}
	}

	if voiceProvider != "none" {
		if voiceProvider == "local" && (cfg.SpeechKit.Enabled || strings.EqualFold(cfg.Voice.TTSProvider, "speechkit")) {
			_ = rt.Close()
			return nil, errors.New("app: voice.provider=local forbids cloud speechkit")
		}
		var uClient *uniproxy.Client
		if voiceProvider == "alice" {
			uURL := cfg.Voice.URL
			if uURL == "" && opts.QuasarConfig != nil && opts.QuasarConfig.Aliced.UniProxyUrl != "" {
				uURL = opts.QuasarConfig.Aliced.UniProxyUrl
			}
			if uURL == "" {
				uURL = uniproxy.DefaultUniProxyURL
			}
			voiceDeviceID := cfg.Voice.DeviceID
			if voiceDeviceID == "" {
				voiceDeviceID = cfg.DeviceID
			}

			uClient = uniproxy.NewClient(uniproxy.Config{
				URL:      uURL,
				Token:    cfg.Voice.Token,
				UID:      cfg.Voice.UID,
				DeviceID: voiceDeviceID,
				Platform: cfg.Device.Platform,
				Model:    cfg.Device.Model,
				Firmware: cfg.Device.Firmware,
				Logger:   lg,
			})
			rt.UniProxyClient = uClient
		}

		aliceCoord := alice.NewCoordinator(uClient, audioAdapter, streamAdapter, ledAdapter, lg)
		rt.AliceCoord = aliceCoord
		aliceCoordRef.Store(aliceCoord)
		if err := bindAssistantSettings(srv, aliceCoord, pluginMgr, cfg, lg); err != nil {
			_ = rt.Close()
			return nil, err
		}
		aliceCoord.SetTimerManager(timerMgr)
		aliceCoord.SetMediaPlayer(mediaPlayer)
		aliceCoord.SetMusicToken(cfg.Media.YandexMusicToken)
		aliceCoord.SetBluetoothManager(rt.BluetoothMgr)
		aliceCoord.SetBluetoothEnabled(cfg.Bluetooth.Enabled)
		aliceCoord.SetRadioStarter(mediaPlugin)
		aliceCoord.SetSkillHandler(skillsPlugin)
		if cfg.ServerURL != "" && cfg.DeviceID != "" && cfg.Token != "" {
			aliceCoord.SetSmartHomeHandler(smarthome.NewClient(cfg.ServerURL, cfg.DeviceID, cfg.Token))
		}
		aliceCoord.SetMicMuted(micCaptureBlocked())
		if spotifyAddon != nil {
			aliceCoord.SetPlaybackAddon(spotifyAddon)
			aliceCoord.SetMusicProvider(cfg.Media.DefaultProvider)
		}

		// Явная установка TTS провайдера (uniproxy | speechkit | openquasar-server | earcon | none)
		ttsMode := cfg.Voice.TTSProvider
		if uClient == nil && ttsMode == "uniproxy" {
			ttsMode = ""
		}
		if ttsMode == "" {
			if cfg.SpeechKit.Enabled {
				ttsMode = "speechkit"
			} else if uClient != nil {
				ttsMode = "uniproxy"
			} else if cfg.Voice.AIURL != "" {
				ttsMode = "openquasar-server"
			} else {
				ttsMode = "none"
			}
		}
		if ttsMode == "openquasar-server" && cfg.Voice.AIURL == "" {
			_ = rt.Close()
			return nil, errors.New("app: voice.tts_provider=openquasar-server requires voice.ai_url")
		}
		aliceCoord.SetTTSProvider(ttsMode)

		// Явная установка ASR провайдера (uniproxy | none | openquasar-server)
		asrMode := cfg.Voice.ASRProvider
		if uClient == nil && asrMode == "uniproxy" {
			asrMode = ""
		}
		if asrMode == "" {
			if uClient != nil {
				asrMode = "uniproxy"
			} else if cfg.Voice.ASRURL != "" {
				asrMode = "openquasar-server"
			} else {
				asrMode = "none"
			}
		}
		aliceCoord.SetASRProvider(asrMode)

		// Подключение серверного ASR-провайдера (официальный транспорт
		// OpenQuasar Server). Выбор asr_provider НЕ меняет Voice Provider:
		// облачная Алиса через UniProxy продолжает работать как раньше.
		// Credentials — существующая регистрация устройства (DeviceID + Token),
		// отдельного секрета для ASR нет.
		if asrMode == "openquasar-server" {
			if cfg.Voice.ASRURL == "" {
				_ = rt.Close()
				return nil, errors.New("app: voice.asr_provider=openquasar-server requires voice.asr_url")
			}
			aliceCoord.SetASRClient(asr.NewServerProvider(asr.Config{
				URL:      cfg.Voice.ASRURL,
				DeviceID: cfg.DeviceID,
				Token:    cfg.Token,
				Profile:  cfg.Voice.ASRProfile,
			}))
			lg.Print("[app] Server ASR Provider configured")
		}

		// Подключение официального SpeechKit TTS при соответствующей конфигурации
		if ttsMode == "speechkit" || cfg.SpeechKit.Enabled {
			skEndpoint := cfg.SpeechKit.Endpoint
			if skEndpoint == "" {
				skEndpoint = speechkit.DefaultEndpoint
			}
			skClient := speechkit.NewClient(speechkit.Config{
				APIKey:   cfg.SpeechKit.APIKey,
				IAMToken: cfg.SpeechKit.IAMToken,
				FolderID: cfg.SpeechKit.FolderID,
				Voice:    cfg.SpeechKit.Voice,
				Speed:    cfg.SpeechKit.Speed,
				Endpoint: skEndpoint,
			})
			aliceCoord.SetSpeechKit(skClient)
		}

		aliceCoord.SetOnDirectiveHook(func(d uniproxy.Directive) {
			name := d.Header.Name
			if name == "" {
				name = d.Name
			}
			pluginMgr.DispatchDirective(plugin.Directive{
				Namespace: d.Header.Namespace,
				Name:      name,
				MessageID: d.Header.MessageID,
				Payload:   d.Payload,
			})
		})
		aliceCoord.Start(ctx)
		if uClient != nil {
			lg.Printf("[app] Alice Voice Client (UniProxy/aliced) started (URL: %s)", cfg.Voice.URL)
		} else {
			lg.Printf("[app] Local OpenQuasar Voice Assistant started (offline mode, provider: %s)", voiceProvider)
		}
	}

	// 12. Нейросетевой споттер (wake-word)
	if cfg.Spotter.Enabled {
		spotterCfg := spotter.SpotterConfig{
			Enabled:      true,
			Keyword:      cfg.Spotter.Keyword,
			Threshold:    float32(cfg.Spotter.Threshold),
			SubThreshold: float32(cfg.Spotter.SubThreshold),
			Cooldown:     time.Duration(cfg.Spotter.CooldownSec * float64(time.Second)),
			Sensitivity:  cfg.Spotter.Sensitivity,
			MinAmplitude: int16(cfg.Spotter.MinAmplitude),
			Debug:        cfg.Spotter.Debug,
			Backend:      cfg.Spotter.Backend,
			ModelPath:    cfg.Spotter.ModelPath,
			DisableAEC:   cfg.Spotter.AEC != nil && !*cfg.Spotter.AEC,
		}
		spotterEngine := spotter.NewEngine(spotterCfg, streamAdapter, lg)
		spotterEngine.SetMicMuted(micCaptureBlocked())
		// Аппаратный mic gain — через адаптер YASS (optional capability).
		// Применяется ТОЛЬКО при явно заданном mic_gain (включая 0):
		// отсутствие поля не меняет аппаратный gain. Ошибка применения не
		// блокирует wakeword: захват PCM продолжается.
		spotterEngine.SetMicGainController(streamAdapter)
		if cfg.Spotter.MicGain != nil {
			if err := spotterEngine.SetMicGain(*cfg.Spotter.MicGain); err != nil {
				lg.Printf("[app] warning: mic gain %d not applied: %v (wakeword continues)",
					*cfg.Spotter.MicGain, err)
			}
		}
		spotterEngine.SetOnWakeWord(func(ev spotter.WakeWordEvent) {
			pluginMgr.DispatchWakeWord(ev.Keyword, ev.Confidence)
			if rt.AliceCoord != nil {
				rt.AliceCoord.OnWakeWord(ev)
			}
		})
		spotterEngine.SetOnAECStateChange(func(bool) {
			if nativeDevice != nil {
				nativeDevice.NotifyStateChanged()
			}
		})
		if rt.AliceCoord != nil {
			rt.AliceCoord.SetSpotter(spotterEngine)
		}
		if err := spotterEngine.Start(ctx); err != nil {
			_ = rt.Close()
			return nil, fmt.Errorf("spotter start: %w", err)
		}
		rt.SpotterEngine = spotterEngine
		spotterRef.Store(spotterEngine)
		lg.Printf("[app] Spotter capture started (keyword: %q, sensitivity: %s, threshold: %.2f)",
			spotterEngine.Config().Keyword, spotterEngine.Config().Sensitivity, spotterEngine.Config().Threshold)
	}

	// 12.5. Свои слова активации (DTW-шаблоны, web-панель записи на :8780)
	var wakewordSvc *wakeword.Service
	if cfg.Wakeword.Enabled {
		wwCfg := wakeword.Config{
			Enabled:  true,
			UIAddr:   cfg.Wakeword.UIAddr,
			StoreDir: cfg.Wakeword.StoreDir,
			OnHitURL: cfg.Wakeword.OnHitURL,
		}
		wakewordSvc = wakeword.NewService(wwCfg, nil, lg)
		rt.WakewordSvc = wakewordSvc
		wakewordSvc.OnHit(func(word string, score float32) {
			lg.Printf("[app] custom wake word %q (score=%.2f)", word, score)
			pluginMgr.DispatchWakeWord(word, score)
			if rt.AliceCoord != nil {
				rt.AliceCoord.OnWakeWord(spotter.WakeWordEvent{
					Keyword:    word,
					Confidence: score,
				})
			}
		})
		// Чанки захвата передаются в детектор параллельно с PhoneticSpotter;
		// запись дублей обучающих слов также использует общий аудиопоток spotter
		if rt.SpotterEngine != nil {
			rt.SpotterEngine.AttachWakeDetector(wakewordSvc)
			wakewordSvc.AttachAudioSource(rt.SpotterEngine.SubscribeAudio)
		}
		if err := wakewordSvc.Start(ctx); err != nil {
			lg.Printf("[app] warning: wakeword web panel: %v", err)
		} else {
			lg.Printf("[app] Custom Wake Words started (web panel: %s, store: %s)", wwCfg.UIAddr, wwCfg.StoreDir)
		}
	}

	// 13. Локальный обработчик сенсорных кнопок и переключателя микрофона
	btnCtrl := control.NewButtonController(control.Deps{
		Hub:               inputHub,
		Audio:             stationHAL.Audio(),
		Indicators:        stationHAL.LED(),
		Display:           stationHAL.Display(),
		DisplaySync:       displaySync,
		Timers:            timerMgr,
		Media:             mediaPlayer,
		Addon:             spotifyAddon,
		Alice:             rt.AliceCoord,
		Spotter:           rt.SpotterEngine,
		MicCaptureBlocked: micCaptureBlocked,
		Logger:            lg,
		OnVolumeChange: func(vol int) {
			if rt.BluetoothMgr != nil {
				rt.BluetoothMgr.NotifyUserVolumeChanged(vol)
			}
			if nativeDevice != nil {
				nativeDevice.NotifyStateChanged()
			}
		},
		OnMicMuteChange: func(bool) {
			if nativeDevice != nil {
				nativeDevice.NotifyStateChanged()
			}
		},
	})
	rt.ButtonCtrl = btnCtrl
	if err := rt.bindRuntimeSettings(srv, cfg); err != nil {
		rt.ButtonCtrl = nil
		_ = rt.Close()
		return nil, err
	}
	if err := btnCtrl.Start(ctx); err != nil {
		lg.Printf("[app] warning: button controller start: %v", err)
	}

	if !opts.CLIMode && opts.SDKGatewayAddr != "" {
		rt.SDKGateway = ipc.NewGateway(ipc.GatewayConfig{
			ListenAddr: opts.SDKGatewayAddr, Logger: lg, Hub: inputHub, Settings: srv,
		}, stationHAL, pluginMgr)
		if err := rt.SDKGateway.Start(); err != nil {
			lg.Printf("[app] warning: sdk gateway: %v", err)
		}
	}

	// 14. Glagol API Server и mDNS анонсирование
	glPort := paths.GlagolPort
	if opts.QuasarConfig != nil && opts.QuasarConfig.Glagold.ExternalPort > 0 {
		glPort = opts.QuasarConfig.Glagold.ExternalPort
	}

	glAddr := opts.GlagolAddr
	if glAddr == "" && cfg.SmartHome.Provider == "glagol" && cfg.SmartHome.GlagolAddr != "" {
		glAddr = cfg.SmartHome.GlagolAddr
	}

	if !opts.CLIMode && glAddr != "" {
		effectivePermissive := opts.GlagolPermissive || cfg.SmartHome.GlagolPermissive
		if err := glagol.ValidateListener(glAddr, effectivePermissive); err != nil {
			_ = rt.Close()
			return nil, fmt.Errorf("glagol security check failed: %w", err)
		}

		bridge := glagolbridge.New(rt.Handler, audioAdapter, opts.BuildVersion, lg)
		if rt.AliceCoord != nil {
			bridge.SetTextSender(rt.AliceCoord)
		}
		var verifier glagol.TokenVerifier
		if !effectivePermissive && rt.CloudClient != nil {
			verifier = glagol.NewCloudTokenVerifier(rt.CloudClient, 5*time.Minute)
		}

		var validTokens map[string]bool
		if len(cfg.SmartHome.AllowedTokens) > 0 {
			validTokens = make(map[string]bool)
			for _, tok := range cfg.SmartHome.AllowedTokens {
				if tok != "" {
					validTokens[tok] = true
				}
			}
		}

		glagolSrv := glagol.NewServer(glagol.ServerConfig{
			ListenAddr:     glAddr,
			UseTLS:         opts.GlagolTLS || cfg.SmartHome.GlagolTLS,
			PermissiveAuth: effectivePermissive,
			ValidTokens:    validTokens,
			Verifier:       verifier,
			DeviceID:       cfg.DeviceID,
			ServerVersion:  cfg.Device.Firmware,
			TLSCertPEM:     opts.GlagolCertPEM,
			TLSKeyPEM:      opts.GlagolKeyPEM,
		}, bridge, lg)

		if err := glagolSrv.Start(); err != nil {
			_ = rt.Close()
			return nil, fmt.Errorf("glagol server: %w", err)
		}
		rt.GlagolSrv = glagolSrv
		rt.Handler = &glagolBroadcastingHandler{Handler: rt.Handler, srv: glagolSrv}

		// Advertise only a listener reachable from the LAN.
		if glagol.ValidateListener(glAddr, true) != nil {
			// mDNS анонсирование (_yandexio._tcp на порту 1961)
			mdnsInfo := glagol.DefaultMDNSInfo(cfg.DeviceID, cfg.Device.Firmware)
			mdnsInfo.Platform = cfg.Device.Platform
			mdnsInfo.Model = cfg.Device.Model
			if glPort > 0 {
				mdnsInfo.Port = glPort
			}
			adv := glagol.NewAdvertiser(mdnsInfo)
			if err := adv.Start(ctx); err != nil {
				lg.Printf("[app] warning: mDNS advertiser: %v", err)
			} else {
				lg.Printf("[app] mDNS advertising started: _yandexio._tcp on port %d", mdnsInfo.Port)
				rt.MDNSAdv = adv
			}
		}
	}

	// 15. CLI интеграция
	ccli := clientcli.New(rt.Handler, audioAdapter, glPort, opts.QuasarConfig, lg)
	ccli.AudioStream = streamAdapter
	ccli.SetMedia(mediaPlayer)
	ccli.MusicToken = cfg.Media.YandexMusicToken
	ccli.SetStation(rawHAL)
	if spotifyAddon != nil {
		ccli.SetPlaybackAddon(spotifyAddon)
	}
	if rt.AliceCoord != nil {
		ccli.SetAlice(rt.AliceCoord)
	}
	if rt.SpotterEngine != nil {
		ccli.SetSpotterEngine(rt.SpotterEngine)
	}
	rt.CLI = ccli

	built = true
	return rt, nil
}

// resolveBluetoothSharedAudioRouting derives whether Bluetooth A2DP playback
// shares the station's primary speaker mixer from confirmed HAL audio metadata.
// When routing topology is unknown or unverified (e.g. generic/software mixer
// or models without confirmed hardware routing), it conservatively defaults to
// shared per-transport focus so global TTS/alarm speaker volume is never ducked.
func resolveBluetoothSharedAudioRouting(stationHAL hal.StationHAL, model, platformName string, lg *log.Logger) bool {
	if stationHAL != nil && stationHAL.Audio() != nil {
		if fc, ok := stationHAL.Audio().(hal.AudioFormatsController); ok {
			caps := fc.AudioFormats()
			if caps.MixerTopologyKnown {
				return caps.SharedOutputMixer
			}
		}
		if sc, ok := stationHAL.Audio().(hal.AudioStateController); ok {
			st := sc.AudioState()
			if st.MixerTopologyKnown {
				return st.SharedOutputMixer
			}
		}
	}
	if lg != nil {
		lg.Printf("[app] bluetooth audio routing topology unverified for %s (%s); defaulting conservatively to shared per-transport focus", model, platformName)
	}
	return true
}

func voiceProviderStatus(provider string) string {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "", "none":
		return "disabled"
	case "earcon":
		return "earcon"
	case "uniproxy":
		return "cloud_uniproxy"
	case "speechkit":
		return "cloud_speechkit"
	case "openquasar-server":
		return "local_gateway"
	default:
		return "configured"
	}
}

func exportVoiceTurnExtra(out map[string]string, m alice.VoiceTurnMetrics) {
	if m.Outcome != "" {
		out["voice_last_turn_outcome"] = m.Outcome
	}
	if m.VADReason != "" {
		out["voice_last_turn_vad_reason"] = m.VADReason
	}
	if m.RecordedAt != "" {
		out["voice_last_turn_recorded_at"] = m.RecordedAt
	}
	out["voice_last_turn_speech_bytes"] = strconv.Itoa(m.SpeechBytes)
	for _, item := range []struct {
		key string
		val *float64
	}{
		{"voice_last_turn_speech_ms", m.SpeechDurationMs},
		{"voice_last_turn_vad_tail_ms", m.VADTailMs},
		{"voice_last_turn_asr_wait_ms", m.ASRWaitMs},
		{"voice_last_turn_intent_ms", m.IntentMs},
		{"voice_last_turn_tts_ms", m.TTSMs},
		{"voice_last_turn_playback_delay_ms", m.PlaybackDelayMs},
		{"voice_last_turn_post_speech_ms", m.PostSpeechTotalMs},
		{"voice_last_turn_total_ms", m.WakewordToPlaybackMs},
	} {
		if item.val != nil {
			out[item.key] = strconv.FormatFloat(*item.val, 'f', 1, 64)
		}
	}
}
