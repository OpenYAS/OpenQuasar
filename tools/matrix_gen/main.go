package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
)

type EvidenceType string

const (
	Observed EvidenceType = "Observed"
	Inferred EvidenceType = "Inferred"
	Unknown  EvidenceType = "Unknown"
)

type MatrixItem struct {
	Level       int          `json:"level"`
	Name        string       `json:"name"`
	Description string       `json:"description"`
	Expected    string       `json:"expected"`
	Evidence    EvidenceType `json:"evidence"`
	EvidenceID  string       `json:"evidence_id"`
	Fixture     string       `json:"fixture"`
	Test        string       `json:"test"`
	Status      string       `json:"status"`
}

var matrix = []MatrixItem{
	// --- Уровень 1: Device-facing HTTP/RPC API ---
	{
		Level:       1,
		Name:        "`GET /generate_204` (`scbh.yandex.net`)",
		Description: "Проверка связности сети и синхронизация времени",
		Expected:    "HTTP 204 No Content",
		Evidence:    Observed,
		EvidenceID:  "EV-0021",
		Fixture:     "protocol/fixtures/compat/http/generate_204.json",
		Test:        "`TestClientGenerate204`, `TestLiveGenerate204AgainstYandex`, `TestProxyLocalAndHybridModes`",
		Status:      "Совместимо (клиент и прокси)",
	},
	{
		Level:       1,
		Name:        "`GET /ping` (`quasar.yandex.net`)",
		Description: "Проверка доступности бэкенда",
		Expected:    "HTTP 200 OK `rs_weight=1\\n`",
		Evidence:    Observed,
		EvidenceID:  "EV-0022",
		Fixture:     "protocol/fixtures/compat/http/ping.txt",
		Test:        "`TestClientPing`, `TestLivePingAgainstYandex`, `TestProxyLocalAndHybridModes`",
		Status:      "Совместимо (клиент и прокси)",
	},
	{
		Level:       1,
		Name:        "`GET /check_updates` (`quasar.yandex.net`)",
		Description: "Запрос обновлений прошивки от `updatesd`",
		Expected:    "HTTP 200 OK `{\"hasUpdate\":false}`",
		Evidence:    Observed,
		EvidenceID:  "EV-0023",
		Fixture:     "protocol/fixtures/compat/http/check_updates_response.json",
		Test:        "`TestClientCheckUpdates`, `TestLiveCheckUpdatesAgainstYandex`, `TestProxyLocalAndHybridModes`",
		Status:      "Совместимо (клиент и прокси)",
	},
	{
		Level:       1,
		Name:        "`POST /quasar_metrics/write/batch` (`clck.yandex.net`)",
		Description: "Сброс телеметрии `clickdaemon` / `fluent-bitd`",
		Expected:    "HTTP 200 OK `\\nOK`",
		Evidence:    Observed,
		EvidenceID:  "EV-0024",
		Fixture:     "protocol/fixtures/compat/http/metrics_batch_response.txt",
		Test:        "`TestClientSendMetrics`, `TestProxyLocalAndHybridModes`",
		Status:      "Совместимо (клиент и прокси)",
	},
	{
		Level:       1,
		Name:        "`GET /get_sync_info` (`quasar.yandex.net`)",
		Description: "Синхронизация системного конфига (`sync_endpoint.cpp`)",
		Expected:    "HTTP 200 `{\"status\":\"ok\",...}` (403/429 без авторизации)",
		Evidence:    Observed,
		EvidenceID:  "EV-0025",
		Fixture:     "protocol/fixtures/compat/http/sync_info_observed.json",
		Test:        "`TestClientGetSyncInfo`, `TestLiveGetSyncInfoWithAccountStorage`, `TestProxyLocalAndHybridModes`",
		Status:      "Совместимо (клиент и прокси)",
	},
	{
		Level:       1,
		Name:        "`POST /allow_update` / `/confirm_update`",
		Description: "Подтверждение этапов применения OTA",
		Expected:    "HTTP 200 JSON",
		Evidence:    Inferred,
		EvidenceID:  "RVA 0x13e03ee, 0x13e056a",
		Fixture:     "",
		Test:        "`TestProxyLocalAndHybridModes`",
		Status:      "В планах",
	},
	{
		Level:       1,
		Name:        "`POST /auth/token` (authd)",
		Description: "Обмен токена авторизации (Passport)",
		Expected:    "JSON токен сессии",
		Evidence:    Inferred,
		EvidenceID:  "quasar.cfg codeUrl, passportUrl",
		Fixture:     "",
		Test:        "—",
		Status:      "В планах",
	},
	{
		Level:       1,
		Name:        "`WSS /uniProxyUrl` (aliced)",
		Description: "Голосовой WebSocket Uniproxy",
		Expected:    "Protobuf / Бинарный",
		Evidence:    Inferred,
		EvidenceID:  "quasar.cfg aliced.uniProxyUrl",
		Fixture:     "",
		Test:        "—",
		Status:      "В планах",
	},
	{
		Level:       1,
		Name:        "`TCP/TLS /arpc_server_url`",
		Description: "ARPC клиент (порт 443)",
		Expected:    "Двусторонний RPC",
		Evidence:    Inferred,
		EvidenceID:  "quasar.cfg arpc_client.server_url",
		Fixture:     "",
		Test:        "—",
		Status:      "В планах",
	},

	// --- Уровень 2: Локальный Glagol API ---
	{
		Level:       2,
		Name:        "mDNS объявление `_yandexio._tcp`",
		Description: "Анонс сервиса в локальной сети (порт 1961, TXT записи)",
		Expected:    "mDNS PTR+TXT packet",
		Evidence:    Observed,
		EvidenceID:  "quasar.cfg, mdns.go",
		Fixture:     "protocol/fixtures/compat/README.md",
		Test:        "`TestMDNSServiceInfoAndPacket`",
		Status:      "Совместимо (сервер)",
	},
	{
		Level:       2,
		Name:        "WSS TLS Handshake (порт 1961)",
		Description: "Подключение по TLS с self-signed сертификатом",
		Expected:    "HTTP 101 Switching Protocols",
		Evidence:    Observed,
		EvidenceID:  "EV-0016",
		Fixture:     "protocol/fixtures/compat/README.md",
		Test:        "`TestUntrustedTLSRejected`, `TestWrongTLSHostnameRejected`",
		Status:      "Совместимо (клиент)",
	},
	{
		Level:       2,
		Name:        "Аутентификация Glagol (токен)",
		Description: "Отклонение невалидного токена кодом `4000: Invalid token`",
		Expected:    "WS Close 4000",
		Evidence:    Observed,
		EvidenceID:  "EV-0016",
		Fixture:     "protocol/fixtures/compat/glagol/rejection_4000.json",
		Test:        "`TestRejectedTokenNeverConnected`, `TestGlagolServerTokenRejection`, `TestLiveGlagolConnection`",
		Status:      "Совместимо (клиент и сервер)",
	},
	{
		Level:       2,
		Name:        "Команда `softwareVersion`",
		Description: "Запрос версии ПО прошивки через Glagol (read-only)",
		Expected:    "JSON с softwareVersion и status ok",
		Evidence:    Observed,
		EvidenceID:  "EV-0019",
		Fixture:     "protocol/fixtures/compat/glagol/software_version_cmd.json",
		Test:        "`TestGlagolServerLifecycleAndCommands`, `TestClientReadOnlyOperations`",
		Status:      "Совместимо (клиент и сервер)",
	},
	{
		Level:       2,
		Name:        "Команда `setVolume`",
		Description: "Установка громкости (0.0 .. 1.0)",
		Expected:    "JSON с status ok",
		Evidence:    Observed,
		EvidenceID:  "EV-0019",
		Fixture:     "protocol/fixtures/compat/glagol/set_volume_cmd.json",
		Test:        "`TestGlagolServerLifecycleAndCommands`",
		Status:      "Совместимо (сервер)",
	},
	{
		Level:       2,
		Name:        "Команда `play` / `pause` / `stop`",
		Description: "Управление воспроизведением",
		Expected:    "JSON с status ok",
		Evidence:    Observed,
		EvidenceID:  "EV-0019",
		Fixture:     "protocol/fixtures/compat/glagol/state_broadcast.json",
		Test:        "`TestGlagolServerLifecycleAndCommands`",
		Status:      "Совместимо (сервер)",
	},
	{
		Level:       2,
		Name:        "Рассылка состояния (State Broadcast)",
		Description: "Уведомление клиентов об изменении состояния",
		Expected:    "JSON state broadcast",
		Evidence:    Observed,
		EvidenceID:  "EV-0019",
		Fixture:     "protocol/fixtures/compat/glagol/state_broadcast.json",
		Test:        "`TestGlagolServerStateBroadcast`",
		Status:      "Совместимо (сервер)",
	},
	{
		Level:       2,
		Name:        "GlagoldState.Connection",
		Description: "Protobuf состояние (поле 1, enum 0..3)",
		Expected:    "Protobuf state message",
		Evidence:    Inferred,
		EvidenceID:  "EV-0017",
		Fixture:     "",
		Test:        "`pkg/wire`",
		Status:      "Частично",
	},

	// --- Уровень 3: Локальный IPC между процессами Quasar ---
	{
		Level:       3,
		Name:        "Framing кодек (порт 9899 glagold)",
		Description: "4-байтный LE заголовок длины (`0xa99dee` limit 10MiB)",
		Expected:    "uint32_le prefix + payload; EOF on >10MiB",
		Evidence:    Observed,
		EvidenceID:  "EV-0005, EV-0017",
		Fixture:     "protocol/fixtures/compat/ipc/glagold_frame.json",
		Test:        "`TestRoundTrip`, `TestTwoFramesOneBuffer`, `TestLimitMatchesOriginal`, `TestFramingGoldenVectorsWithRustClient`, `FuzzAsioFraming`, `TestServerRejectsOversized`",
		Status:      "Совместимо (клиент и сервер)",
	},
	{
		Level:       3,
		Name:        "QuasarMessage Envelope",
		Description: "Поля 1, 182, 236, 237, 252 (IP nested), 253 (state_code) + Unknown Fields",
		Expected:    "Protobuf envelope с сохранением неизвестных полей",
		Evidence:    Observed,
		EvidenceID:  "EV-0006, EV-0017",
		Fixture:     "protocol/fixtures/compat/ipc/glagold_frame.json",
		Test:        "`TestQuasarMessageRoundTrip`, `TestObservedGlagoldFrameDecode`, `FuzzQuasarMessageUnmarshal`",
		Status:      "Совместимо",
	},
	{
		Level:       3,
		Name:        "Поэтапная замена сервиса (`telemetry`)",
		Description: "Независимый сервис openquasar-telemetry под супервизором quasar_launcher2",
		Expected:    "Сбор метрик системы и сброс в /quasar_metrics/write/batch",
		Evidence:    Observed,
		EvidenceID:  "EV-0026",
		Fixture:     "protocol/fixtures/compat/http/metrics_batch_response.txt",
		Test:        "Живой запуск в StationEmu (PID 14753, respawns=1)",
		Status:      "Совместимо",
	},
	{
		Level:       3,
		Name:        "Поле 185 (DiscoveryRequest)",
		Description: "Ручной запрос байтов `\\xca\\x0b\\x02\\x42\\x00`",
		Expected:    "Блокируется без доказательства EV",
		Evidence:    Unknown,
		EvidenceID:  "—",
		Fixture:     "",
		Test:        "`TestQuasarDiagQueryDisabled`",
		Status:      "Не поддерживается (clean-room)",
	},
	{
		Level:       3,
		Name:        "aliced (порт 9875)",
		Description: "ASIO IPC к голосовому демону",
		Expected:    "ASIO TCP listener",
		Evidence:    Inferred,
		EvidenceID:  "quasar.cfg Aliced.Port 9875",
		Fixture:     "",
		Test:        "—",
		Status:      "Inferred",
	},
	{
		Level:       3,
		Name:        "wifid (порт 9877)",
		Description: "ASIO IPC к сетевому демону",
		Expected:    "ASIO TCP listener",
		Evidence:    Inferred,
		EvidenceID:  "quasar.cfg Wifid.Port 9877",
		Fixture:     "",
		Test:        "—",
		Status:      "Inferred",
	},
	{
		Level:       3,
		Name:        "authd (порт 9878)",
		Description: "ASIO IPC к демону аутентификации",
		Expected:    "ASIO TCP listener",
		Evidence:    Inferred,
		EvidenceID:  "quasar.cfg Authd.Port 9878",
		Fixture:     "",
		Test:        "—",
		Status:      "Inferred",
	},
	{
		Level:       3,
		Name:        "audioclient (порт 9906)",
		Description: "ASIO IPC к аудиоплееру",
		Expected:    "ASIO TCP listener",
		Evidence:    Inferred,
		EvidenceID:  "quasar.cfg AudioClient.Port 9906",
		Fixture:     "",
		Test:        "—",
		Status:      "Inferred",
	},
	{
		Level:       3,
		Name:        "iohub (порты 9903, 9910)",
		Description: "ASIO IPC к демону ввода-вывода / кнопок",
		Expected:    "ASIO TCP listener",
		Evidence:    Observed,
		EvidenceID:  "EV-0015",
		Fixture:     "",
		Test:        "`TestServerClientCommunication`",
		Status:      "Частично",
	},
}

func main() {
	checkOnly := flag.Bool("check", false, "проверить соответствие существующего файла matrix.md")
	flag.Parse()

	// 1. Проверяем валидность фикстур для каждого совместимого пункта
	for _, item := range matrix {
		if strings.HasPrefix(item.Status, "Совместимо") {
			if item.Fixture == "" {
				log.Fatalf("ОШИБКА: пункт %q помечен как Совместимо, но не имеет фикстуры!", item.Name)
			}
			if _, err := os.Stat(item.Fixture); err != nil {
				log.Fatalf("ОШИБКА: фикстура %q для пункта %q не найдена на диске: %v", item.Fixture, item.Name, err)
			}
			// Если фикстура JSON — проверяем валидность структуры
			if strings.HasSuffix(item.Fixture, ".json") {
				b, err := os.ReadFile(item.Fixture)
				if err != nil || !json.Valid(b) {
					log.Fatalf("ОШИБКА: фикстура %q повреждена или не является валидным JSON", item.Fixture)
				}
			}
		}
	}

	// 2. Генерируем Markdown документ матрицы
	var buf bytes.Buffer
	buf.WriteString("# OpenQuasar Compatibility Matrix\n\n")
	buf.WriteString("> Исторический срез. Таблица совместимости зафиксирована по результатам стенда EV-0005..0025; актуальные статусы реализации собраны в [текущей матрице](../compatibility/CURRENT_STATUS.md).\n\n")
	buf.WriteString("Совместимость измеряется исключительно на основе воспроизводимых тестов и фикстур с работающего оригинального устройства/стенда.\n\n")
	buf.WriteString("## Классификация доказательств (Evidence)\n")
	buf.WriteString("- **Observed**: снято непосредственно с работающего оригинала в стенде StationEmu/дампа, зафиксировано в фикстуре (`protocol/fixtures/compat/`) с идентификатором EV-xxxx.\n")
	buf.WriteString("- **Inferred**: выведено логически из анализа бинарников (`ANALYSIS/literal_refs.json`, RVA) и конфигураций (`quasar.cfg`, `launch.json`), подтверждено тестом на согласованность.\n")
	buf.WriteString("- **Unknown**: поведение оригинала неизвестно / не подтверждено фикстурой. Догадки запрещены, поля не изобретаются.\n\n")
	buf.WriteString("> **Правило подсчёта**: процент полноты совместимости рассчитывается **строго по Observed**.\n\n")
	buf.WriteString("---\n\n")

	type levelStats struct {
		total    int
		observed int
		inferred int
		unknown  int
	}
	stats := make(map[int]*levelStats)
	for i := 1; i <= 3; i++ {
		stats[i] = &levelStats{}
	}

	for _, item := range matrix {
		st := stats[item.Level]
		st.total++
		switch item.Evidence {
		case Observed:
			st.observed++
		case Inferred:
			st.inferred++
		case Unknown:
			st.unknown++
		}
	}

	// Уровень 1
	buf.WriteString("## Уровень 1: Device-facing HTTP/RPC API (Облачные эндпоинты прошивки)\n\n")
	buf.WriteString("Реализация: пакет `openquasar/compatibility/cloud` (`OriginalYandex`, `Client`, `Proxy`).\n\n")
	buf.WriteString("| Эндпоинт / Метод | Описание | Ожидаемый ответ | Evidence | Фикстура | Тест OpenQuasar | Статус |\n")
	buf.WriteString("|---|---|---|---|---|---|---|\n")
	for _, it := range matrix {
		if it.Level == 1 {
			evStr := string(it.Evidence)
			if it.EvidenceID != "" && it.EvidenceID != "—" {
				evStr = fmt.Sprintf("**%s** (%s)", it.Evidence, it.EvidenceID)
			}
			fixStr := it.Fixture
			if fixStr == "" {
				fixStr = "—"
			} else {
				fixStr = fmt.Sprintf("`%s`", fixStr)
			}
			buf.WriteString(fmt.Sprintf("| %s | %s | %s | %s | %s | %s | %s |\n",
				it.Name, it.Description, it.Expected, evStr, fixStr, it.Test, it.Status))
		}
	}
	st1 := stats[1]
	pct1 := float64(st1.observed) / float64(st1.total) * 100.0
	buf.WriteString(fmt.Sprintf("\n*Уровень 1: Observed %d / Inferred %d / Unknown %d (Полнота: %.1f%%)*\n\n---\n\n",
		st1.observed, st1.inferred, st1.unknown, pct1))

	// Уровень 2
	buf.WriteString("## Уровень 2: Локальный Glagol API (WSS на порту 1961 и mDNS)\n\n")
	buf.WriteString("Реализация: пакет `openquasar/compatibility/glagol` (`Client`, `Server`, `Advertiser`, `Backend`).\n\n")
	buf.WriteString("| Компонент / Операция | Описание | Evidence | Фикстура | Тест OpenQuasar | Статус |\n")
	buf.WriteString("|---|---|---|---|---|---|\n")
	for _, it := range matrix {
		if it.Level == 2 {
			evStr := string(it.Evidence)
			if it.EvidenceID != "" && it.EvidenceID != "—" {
				evStr = fmt.Sprintf("**%s** (%s)", it.Evidence, it.EvidenceID)
			}
			fixStr := it.Fixture
			if fixStr == "" {
				fixStr = "—"
			} else {
				fixStr = fmt.Sprintf("`%s`", fixStr)
			}
			buf.WriteString(fmt.Sprintf("| %s | %s | %s | %s | %s | %s |\n",
				it.Name, it.Description, evStr, fixStr, it.Test, it.Status))
		}
	}
	st2 := stats[2]
	pct2 := float64(st2.observed) / float64(st2.total) * 100.0
	buf.WriteString(fmt.Sprintf("\n*Уровень 2: Observed %d / Inferred %d / Unknown %d (Полнота: %.1f%%)*\n\n---\n\n",
		st2.observed, st2.inferred, st2.unknown, pct2))

	// Уровень 3
	buf.WriteString("## Уровень 3: Локальный IPC между процессами Quasar (ASIO 9875..9922)\n\n")
	buf.WriteString("Реализация: пакет `openquasar/compatibility/ipc/asio` (`Tokenizer`, `Frame`, `Client`, `Server`, `QuasarMessage`).\n\n")
	buf.WriteString("| Сервис / Порт | Назначение / Framing | Evidence | Фикстура | Тест OpenQuasar | Статус |\n")
	buf.WriteString("|---|---|---|---|---|---|\n")
	for _, it := range matrix {
		if it.Level == 3 {
			evStr := string(it.Evidence)
			if it.EvidenceID != "" && it.EvidenceID != "—" {
				evStr = fmt.Sprintf("**%s** (%s)", it.Evidence, it.EvidenceID)
			}
			fixStr := it.Fixture
			if fixStr == "" {
				fixStr = "—"
			} else {
				fixStr = fmt.Sprintf("`%s`", fixStr)
			}
			buf.WriteString(fmt.Sprintf("| %s | %s | %s | %s | %s | %s |\n",
				it.Name, it.Description, evStr, fixStr, it.Test, it.Status))
		}
	}
	st3 := stats[3]
	pct3 := float64(st3.observed) / float64(st3.total) * 100.0
	buf.WriteString(fmt.Sprintf("\n*Уровень 3: Observed %d / Inferred %d / Unknown %d (Полнота: %.1f%%)*\n\n---\n\n",
		st3.observed, st3.inferred, st3.unknown, pct3))

	// Итоговая статистика
	totObs := st1.observed + st2.observed + st3.observed
	totInf := st1.inferred + st2.inferred + st3.inferred
	totUnk := st1.unknown + st2.unknown + st3.unknown
	totAll := st1.total + st2.total + st3.total
	totPct := float64(totObs) / float64(totAll) * 100.0

	buf.WriteString("## Сводная статистика покрытия\n\n")
	buf.WriteString("| Уровень | Всего элементов | Observed | Inferred | Unknown | Полнота (Observed %) |\n")
	buf.WriteString("|---|---|---|---|---|---|\n")
	buf.WriteString(fmt.Sprintf("| 1. Device-facing HTTP/RPC | %d | %d | %d | %d | %.1f%% |\n", st1.total, st1.observed, st1.inferred, st1.unknown, pct1))
	buf.WriteString(fmt.Sprintf("| 2. Локальный Glagol API | %d | %d | %d | %d | %.1f%% |\n", st2.total, st2.observed, st2.inferred, st2.unknown, pct2))
	buf.WriteString(fmt.Sprintf("| 3. Локальный IPC Quasar | %d | %d | %d | %d | %.1f%% |\n", st3.total, st3.observed, st3.inferred, st3.unknown, pct3))
	buf.WriteString(fmt.Sprintf("| **ИТОГО** | **%d** | **%d** | **%d** | **%d** | **%.1f%%** |\n", totAll, totObs, totInf, totUnk, totPct))

	targetPath := filepath.Join("docs", "compat", "matrix.md")

	if *checkOnly {
		existing, err := os.ReadFile(targetPath)
		if err != nil {
			log.Fatalf("check failed: read %s: %v", targetPath, err)
		}
		if !bytes.Equal(bytes.ReplaceAll(existing, []byte("\r\n"), []byte("\n")), buf.Bytes()) {
			log.Fatalf("check failed: %s is out of date. Run 'go run ./tools/matrix_gen' to regenerate.", targetPath)
		}
		fmt.Printf("===> Matrix check PASSED: %s is up to date (Observed: %.1f%%)\n", targetPath, totPct)
		return
	}

	if err := os.WriteFile(targetPath, buf.Bytes(), 0644); err != nil {
		log.Fatalf("write %s: %v", targetPath, err)
	}
	fmt.Printf("===> Successfully generated %s (Total: %d, Observed: %d (%.1f%%))\n",
		targetPath, totAll, totObs, totPct)
}
