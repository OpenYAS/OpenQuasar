// openquasar-client — Quasar Client: подключается к Quasar Server и/или
// синхронизируется напрямую с облачными сервисами Яндекса, обслуживает
// локальный Glagol API (1961), выполняет команды и анонсирует устройство по mDNS.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"openquasar/client/internal/app"
	"openquasar/client/pkg/clientconf"
	"openquasar/client/pkg/identity"
	"openquasar/client/pkg/session"
	"openquasar/client/pkg/spotter/scoring"
	"openquasar/compatibility/quasarcfg"
	"openquasar/compatibility/uniproxy"
)

var buildVersion = "dev"

// memfdTestHook задается на Linux (memfdtest.go); на прочих платформах nil.
var memfdTestHook func(args []string)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "ai-text" {
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		err := runAIText(ctx, os.Args[2:], os.Stdin, os.Stdout, os.Stderr)
		cancel()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "memfdtest" && memfdTestHook != nil {
		memfdTestHook(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "spotify-login" {
		runSpotifyLogin(os.Args[2:])
		return
	}
	if dispatchExecutable(os.Args) {
		return
	}
	runDaemon(os.Args[1:])
}

func runDaemon(args []string) {
	fs := flag.NewFlagSet("openquasar-client", flag.ExitOnError)
	cfgPath := fs.String("config", "", "путь к YAML-конфигурации клиента")
	settingsWireWrite := fs.Bool("settings-wire-write", false, "разрешить изменение настроек через Wire с WSS или локального IP")
	settingsPath := fs.String("settings", "", "путь к JSON изменяемых настроек клиента")
	serverURL := fs.String("server", "", "URL OpenQuasar сервера (явное пустое значение отключает Wire)")
	deviceID := fs.String("id", "", "device id (переопределяет config и автоопределение)")
	token := fs.String("token", "", "токен устройства (переопределяет config и автоопределение)")
	mode := fs.String("mode", "", "mock | native | quasar (переопределяет config)")
	chaos := fs.Bool("chaos", false, "mock: включить хаос-обрывы соединения")
	events := fs.Float64("events", 0, "mock: отправлять событие каждые N секунд")
	glagolAddr := fs.String("glagol", "", "адрес локального Glagol API (напр. 0.0.0.0:1961), пусто — выключен")
	glagolTLS := fs.Bool("glagol-tls", true, "Glagol TLS (по умолчанию true, как в оригинале)")
	glagolPermissive := fs.Bool("glagol-permissive", false, "небезопасный тестовый режим Glagol, разрешён только на loopback")
	quasarCfgPath := fs.String("quasar-cfg", "", "путь к оригинальному quasar.cfg (напр. /system/vendor/quasar/quasar.cfg)")
	cliMode := fs.Bool("cli", false, "запустить интерактивную консоль управления клиентом")
	showVersion := fs.Bool("version", false, "печатать версию и выходить")

	// Флаги прямого взаимодействия с облаком Яндекса
	cloudEnabled := fs.Bool("cloud", false, "включить прямую синхронизацию с облачными сервисами Яндекса")
	cloudBackend := fs.String("cloud-backend", "", "URL облачного бэкенда (напр. https://quasar.yandex.net)")
	cloudScbh := fs.String("cloud-scbh", "", "URL сетевой проверки (напр. http://scbh.yandex.net)")
	cloudMetrics := fs.String("cloud-metrics", "", "URL отправки телеметрии (напр. https://clck.yandex.net)")
	cloudMode := fs.String("cloud-mode", "", "режим прямого облачного клиента: upstream | local")
	cloudToken := fs.String("cloud-token", "", "OAuth Яндекса; не токен регистрации OpenQuasar")
	cloudCache := fs.String("cloud-cache", "", "явный путь к кэшу настроек облака")
	otaScript := fs.String("ota-script", "", "явный путь к локальному OTA executor")
	asioEnabled := fs.Bool("asio", false, "включить экспериментальные локальные ASIO listeners")
	multiroomEnabled := fs.Bool("multiroom", false, "включить экспериментальный multiroom listener")
	autoUpdate := fs.Bool("auto-update", false, "автоматически применять OTA-обновления")

	// Флаги голосового ассистента UniProxy (aliced)
	uniproxyEnabled := fs.Bool("uniproxy", false, "явно включить голосовой клиент UniProxy (aliced)")
	uniproxyToken := fs.String("uniproxy-token", "", "OAuth голосового клиента Яндекса")
	uniproxyURL := fs.String("uniproxy-url", "", "URL UniProxy (по умолчанию из quasar.cfg или wss://uniproxy.alice.yandex.net/uni.ws)")

	// Флаги нейросетевого споттера (wake-word)
	spotterEnabled := fs.Bool("spotter", false, "явно включить экспериментальный споттер ключевых слов")
	spotterKeyword := fs.String("spotter-keyword", "", "ключевое слово активации: alisa | yandex")
	spotterThreshold := fs.Float64("spotter-threshold", 0, "порог срабатывания детекции (0.0..1.0)")
	spotterSensitivity := fs.String("spotter-sensitivity", "", "чувствительность: low | medium | high")
	spotterGain := fs.Int("spotter-gain", 0, "аппаратное усиление микрофонов PDM Gain (0..48)")
	spotterDebug := fs.Bool("spotter-debug", false, "подробное логирование фонем в консоль")
	spotterBackend := fs.String("spotter-backend", "", "бэкенд споттера: builtin")
	stationOverride := fs.String("station", "", "принудительный профиль станции: station-lite | station-lite-2 | station-mini | station-mini-2 | station-mini-3 | station-mini-3-pro | station-midi | station-max | station-3 | generic")
	sdkGateway := fs.String("sdk-gateway", "", "адрес локального HTTP/SSE шлюза SDK (напр. 127.0.0.1:9850), пусто — выключен")

	// Флаги Spotify Soloist
	spotifyEnabled := fs.Bool("spotify", false, "включить поддержку Spotify Soloist")
	spotifyBin := fs.String("spotify-bin", "", "путь к бинарнику soloist")
	spotifyLoader := fs.String("spotify-loader", "", "bundled динамический загрузчик (для сборок со своим glibc)")
	spotifyLibs := fs.String("spotify-libs", "", "каталог bundled-библиотек (lib64)")
	spotifyName := fs.String("spotify-name", "", "имя устройства в Spotify Connect")
	spotifyKey := fs.String("spotify-key", "", "API-ключ Spotify Soloist (SOLOIST_API_KEY)")
	spotifyClientID := fs.String("spotify-client-id", "", "Spotify Developer Client ID для поиска")
	spotifyClientSecret := fs.String("spotify-client-secret", "", "Spotify Developer Client Secret для поиска")
	spotifyWS := fs.Int("spotify-ws", 9090, "локальный WebSocket порт Soloist (default: 9090)")
	spotifyAuto := fs.Bool("spotify-auto", true, "автоматически запускать процесс soloist (default: true)")
	musicProvider := fs.String("music-provider", "", "основной музыкальный сервис: yandex | spotify")
	logFile := fs.String("log-file", "", "путь к файлу журнала с ротацией (пусто — вывод в stderr)")
	logMaxBytes := fs.Int64("log-max-bytes", 524288, "максимальный размер файла журнала до ротации в байтах (0 — без лимита)")

	_ = fs.Parse(args)
	if *showVersion {
		fmt.Println(buildVersion)
		return
	}

	lg := log.New(os.Stderr, "[client] ", log.LstdFlags|log.Lmicroseconds)
	if *logFile != "" {
		bw, err := openBoundedLogFile(*logFile, *logMaxBytes)
		if err != nil {
			lg.Fatalf("open log file %s: %v", *logFile, err)
		}
		defer bw.Close()
		lg.SetOutput(bw)
		log.SetOutput(bw)
	}

	cfg, err := clientconf.Load(*cfgPath)
	if err != nil {
		lg.Fatalf("config: %v", err)
	}

	// 1. Автоматическое определение идентичности устройства
	id, err := identity.Resolve(*quasarCfgPath)
	if err == nil {
		if cfg.DeviceID == "" {
			cfg.DeviceID = id.DeviceID
		}
		applyDiscoveredCredentials(cfg, id, lg)
		if cfg.Device.Platform == "" {
			cfg.Device.Platform = id.Platform
		}
		if cfg.Device.Model == "" || cfg.Device.Model == "openquasar-reference" {
			cfg.Device.Model = id.Model
		}
		if cfg.Device.Firmware == "" {
			cfg.Device.Firmware = id.Version
		}
		if cfg.Device.Name == "" && id.Name != "" {
			cfg.Device.Name = id.Name
		}
		lg.Printf("auto-discovered identity: device_id=%s, model=%s, platform=%s",
			cfg.DeviceID, cfg.Device.Model, cfg.Device.Platform)
	}

	// 2. Применение параметров облака
	explicit := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
	if explicit["cloud"] {
		cfg.Cloud.Enabled = *cloudEnabled
	}
	if explicit["server"] {
		cfg.ServerURL = *serverURL
	}
	if explicit["uniproxy"] {
		cfg.Voice.Enabled = *uniproxyEnabled
	}
	if *uniproxyURL != "" {
		cfg.Voice.URL = *uniproxyURL
	}
	if *uniproxyToken != "" {
		cfg.Voice.Token = *uniproxyToken
	}
	if *cloudToken != "" {
		cfg.Cloud.Token = *cloudToken
	}
	if *cloudCache != "" {
		cfg.Cloud.UserConfigCachePath = *cloudCache
	}
	if *otaScript != "" {
		cfg.Cloud.OTAScriptPath = *otaScript
	}
	if explicit["spotter"] {
		cfg.Spotter.Enabled = *spotterEnabled
	}
	if *spotterKeyword != "" {
		cfg.Spotter.Keyword = *spotterKeyword
	}
	if *spotterSensitivity != "" {
		cfg.Spotter.Sensitivity = *spotterSensitivity
		_, defThreshold, defMinAmp := scoring.SensitivityPreset(*spotterSensitivity)
		if !explicit["spotter-threshold"] {
			cfg.Spotter.Threshold = defThreshold
		}
		cfg.Spotter.MinAmplitude = defMinAmp
	}
	if explicit["spotter-threshold"] {
		cfg.Spotter.Threshold = *spotterThreshold
	}
	// Аппаратный mic gain: применяется только ЯВНО переданный --spotter-gain
	// (fs.Visit отличает переданный флаг от дефолта 0); без флага остаётся
	// YAML/nil — железо не трогается.
	if g := spotterGainFromCLI(fs, spotterGain); g != nil {
		cfg.Spotter.MicGain = g
	}
	if explicit["spotter-debug"] {
		cfg.Spotter.Debug = *spotterDebug
	}
	if *spotterBackend != "" {
		cfg.Spotter.Backend = *spotterBackend
	}
	if *cloudBackend != "" {
		cfg.Cloud.BackendURL = *cloudBackend
	}
	if *cloudScbh != "" {
		cfg.Cloud.ScbhURL = *cloudScbh
	}
	if *cloudMetrics != "" {
		cfg.Cloud.MetricsURL = *cloudMetrics
	}
	if *cloudMode != "" {
		cfg.Cloud.Mode = *cloudMode
	}
	if explicit["auto-update"] {
		cfg.Cloud.AutoUpdate = *autoUpdate
	}

	// Параметры Spotify Soloist
	if explicit["spotify"] {
		cfg.Spotify.Enabled = *spotifyEnabled
	}
	if *spotifyBin != "" {
		cfg.Spotify.BinaryPath = *spotifyBin
	}
	if *spotifyLoader != "" {
		cfg.Spotify.LoaderPath = *spotifyLoader
	}
	if *spotifyLibs != "" {
		cfg.Spotify.LibDir = *spotifyLibs
	}
	if *spotifyName != "" {
		cfg.Spotify.DeviceName = *spotifyName
	}
	if *spotifyKey != "" {
		cfg.Spotify.APIKey = *spotifyKey
	}
	if *spotifyClientID != "" {
		cfg.Spotify.ClientID = *spotifyClientID
	}
	if *spotifyClientSecret != "" {
		cfg.Spotify.ClientSecret = *spotifyClientSecret
	}
	if explicit["spotify-ws"] {
		cfg.Spotify.WSPort = *spotifyWS
	}
	if explicit["spotify-auto"] {
		cfg.Spotify.AutoStart = *spotifyAuto
	}
	if *musicProvider != "" {
		cfg.Media.DefaultProvider = *musicProvider
	}

	// 3. Применение параметров командной строки и валидация
	override(cfg, serverURL, deviceID, token, mode, chaos, events)

	// Загрузка quasar.cfg при наличии
	var qcfg *quasarcfg.QuasarConfig
	qPath := *quasarCfgPath
	if qPath == "" {
		qPath = identity.DefaultQuasarCfgPath
	}
	if _, statErr := os.Stat(qPath); statErr == nil {
		if loaded, err := quasarcfg.Load(qPath); err == nil {
			qcfg = loaded
			lg.Printf("loaded original quasar.cfg from %s (backend: %s, glagolPort: %d)",
				qPath, qcfg.Common.BackendUrl, qcfg.Glagold.ExternalPort)
			if cfg.Cloud.BackendURL == "" && qcfg.Common.BackendUrl != "" {
				cfg.Cloud.BackendURL = qcfg.Common.BackendUrl
			}
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if cfg.Mode == "mock" && (*asioEnabled || *multiroomEnabled || cfg.Voice.Enabled || cfg.Spotter.Enabled) {
		lg.Fatal("mock mode does not enable hardware listeners, voice or microphone capture; use native/quasar explicitly")
	}
	effectiveGlagolAddr := *glagolAddr
	if effectiveGlagolAddr == "" && cfg.SmartHome.Provider == "glagol" && cfg.SmartHome.GlagolAddr != "" {
		effectiveGlagolAddr = cfg.SmartHome.GlagolAddr
	}
	effectivePermissive := *glagolPermissive || cfg.SmartHome.GlagolPermissive
	if err := validateGlagolListener(effectiveGlagolAddr, effectivePermissive); err != nil {
		lg.Fatalf("glagol config security check failed: %v", err)
	}

	glagolCert := ""
	glagolKey := ""
	if id != nil {
		glagolCert = id.GlagolCert
		glagolKey = id.GlagolKey
	}

	// 4. Сборка клиентского Runtime через общий строитель
	if explicit["settings-wire-write"] {
		cfg.SettingsWireWrite = *settingsWireWrite
	}
	if *settingsPath == "" {
		if *cfgPath != "" {
			*settingsPath = *cfgPath + ".settings.json"
		} else if dir, err := os.UserConfigDir(); err == nil {
			*settingsPath = filepath.Join(dir, "openquasar", "client-settings.json")
		}
	}
	rt, err := app.Build(ctx, app.Options{
		SettingsPath:     *settingsPath,
		Config:           cfg,
		QuasarConfig:     qcfg,
		QuasarCfgPath:    qPath,
		StationOverride:  *stationOverride,
		Logger:           lg,
		BuildVersion:     buildVersion,
		GlagolAddr:       *glagolAddr,
		GlagolTLS:        *glagolTLS,
		GlagolPermissive: *glagolPermissive,
		GlagolCertPEM:    glagolCert,
		GlagolKeyPEM:     glagolKey,
		SDKGatewayAddr:   *sdkGateway,
		ASIOEnabled:      *asioEnabled,
		MultiroomEnabled: *multiroomEnabled,
		CLIMode:          false,
	})
	if err != nil {
		lg.Fatalf("app build: %v", err)
	}
	defer rt.Close()

	// 5. Запуск сессии к OpenQuasar Server (если URL задан)
	var wireDone chan struct{}
	if cfg.ServerURL != "" {
		s := session.New(cfg, rt.WireHandler(cfg.ServerURL, cfg.SettingsWireWrite), lg)
		wireDone = make(chan struct{})
		go func() {
			defer close(wireDone)
			if err := s.Run(ctx); err != nil {
				lg.Printf("session: Wire stopped, local services remain available: %v", err)
			}
		}()
		defer func() {
			stop()
			<-wireDone
		}()
	}

	// 6. Интерактивная консоль (при флаге -cli)
	if *cliMode {
		lg.Printf("openquasar-client %s (%s/%s) mode=%s [interactive console]",
			buildVersion, runtime.GOOS, runtime.GOARCH, cfg.Mode)
		_ = rt.CLI.RunInteractive(ctx)
		return
	}

	// 7. Основной жизненный цикл
	connection := "standalone"
	if wireDone != nil {
		connection = "managed"
	}
	lg.Printf("openquasar-client %s (%s/%s) mode=%s connection=%s device=%s",
		buildVersion, runtime.GOOS, runtime.GOARCH, cfg.Mode, connection, cfg.DeviceID)
	<-ctx.Done()
}

// spotterGainFromCLI возвращает указатель на значение флага --spotter-gain,
// если флаг был передан ЯВНО (fs.Visit видит только реальные флаги), и nil,
// когда флага нет: тогда mic_gain остаётся из YAML/nil и аппаратный gain не
// меняется. Standard flag.Int держит указатель не-nil даже с дефолтом 0,
// поэтому явность проверяется именно через Visit.
func spotterGainFromCLI(fs *flag.FlagSet, spotterGain *int) *int {
	var explicitGain *int
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "spotter-gain" {
			explicitGain = spotterGain
		}
	})
	return explicitGain
}

func handleCLICommand(args []string) {
	lg := log.New(os.Stderr, "[client-cli] ", log.LstdFlags)
	var qcfg *quasarcfg.QuasarConfig
	qPath := identity.DefaultQuasarCfgPath
	if _, err := os.Stat(qPath); err == nil {
		qcfg, _ = quasarcfg.Load(qPath)
	}

	id, _ := identity.Resolve(qPath)
	uURL := uniproxy.DefaultUniProxyURL
	if qcfg != nil && qcfg.Aliced.UniProxyUrl != "" {
		uURL = qcfg.Aliced.UniProxyUrl
	}
	devID := "station-cli"
	platName := "unknown"
	model := "unsupported"
	firmware := quasarcfg.FallbackFirmwareVersion
	if id != nil {
		if id.DeviceID != "" {
			devID = id.DeviceID
		}
		if id.Platform != "" {
			platName = id.Platform
		}
		if id.Model != "" {
			model = id.Model
		}
		if id.Version != "" {
			firmware = id.Version
		}
	}

	cfg, err := clientconf.Load("/tmp/openquasar/client.yaml")
	if err != nil || cfg == nil {
		cfg = clientconf.Default()
	}
	cfg.DeviceID = devID
	cfg.Mode = "native"
	cfg.Device.Platform = platName
	cfg.Device.Model = model
	cfg.Device.Firmware = firmware

	cfg.Voice.Enabled = true
	cfg.Voice.URL = uURL
	applyDiscoveredCredentials(cfg, id, lg)

	enableSpotter := len(args) == 0
	if len(args) > 0 {
		sub := strings.ToLower(args[0])
		if sub == "spotter" || sub == "listen" || sub == "live" {
			enableSpotter = true
		}
	}
	cfg.Spotter.Enabled = enableSpotter
	cfg.Spotter.Keyword = "alisa"
	cfg.Spotter.Sensitivity, cfg.Spotter.Threshold, cfg.Spotter.MinAmplitude = scoring.SensitivityPreset("medium")

	cliCtx, cliCancel := context.WithCancel(context.Background())
	defer cliCancel()

	rt, err := app.Build(cliCtx, app.Options{
		Config:        cfg,
		QuasarConfig:  qcfg,
		QuasarCfgPath: qPath,
		Logger:        lg,
		BuildVersion:  buildVersion,
		CLIMode:       true,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "cli build error:", err)
		os.Exit(1)
	}
	defer rt.Close()

	waitForServices(rt)

	if len(args) == 0 {
		if err := rt.CLI.RunInteractive(cliCtx); err != nil {
			fmt.Fprintln(os.Stderr, "cli error:", err)
			os.Exit(1)
		}
		return
	}
	if err := rt.CLI.RunCommand(args); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// waitForServices дожидается подключения внешних сервисов перед выполнением
// команды: голосовые запросы идут через UniProxy, плеерные — через Soloist.
func waitForServices(rt *app.Runtime) {
	if rt.UniProxyClient != nil {
		for i := 0; i < 40; i++ {
			if rt.UniProxyClient.IsConnected() {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	if rt.SpotifyMgr != nil && rt.SpotifyMgr.Client() != nil {
		for i := 0; i < 30; i++ {
			if rt.SpotifyMgr.Client().IsConnected() {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
}

func override(cfg *clientconf.Config, serverURL, deviceID, token, mode *string, chaos *bool, events *float64) {
	if *serverURL != "" {
		cfg.ServerURL = *serverURL
	}
	if *deviceID != "" {
		cfg.DeviceID = *deviceID
	}
	if *token != "" {
		cfg.Token = *token
	}
	if *mode != "" {
		cfg.Mode = *mode
	}
	if *chaos {
		cfg.Mock.Chaos = true
	}
	if *events > 0 {
		cfg.Mock.PeriodicEventSec = *events
	}
	if err := cfg.Validate(); err != nil {
		log.Fatalf("config: %v", err)
	}
}
