package main

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"openquasar/client/pkg/identity"
	"openquasar/client/pkg/paths"
	"openquasar/compatibility/ipc/asio"
)

// dispatchExecutable проверяет argv[0] и направляет вызов в соответствующий обработчик.
// Возвращает true, если вызов был обработан как утилита/псевдоним оригинального бинарника.
func dispatchExecutable(args []string) bool {
	exeName := filepath.Base(args[0])
	exeName = strings.TrimSuffix(exeName, ".exe")

	switch exeName {
	case "maind":
		handleMaindCompat(args[1:])
		return true
	case "quasar_client":
		handleQuasarClientCompat(args[1:])
		return true
	case "led_util":
		handleLedUtilCompat(args[1:])
		return true
	case "nc", "netcat":
		handleNetcat(args[1:])
		return true
	}

	// Обработка явных подкоманд вида `openquasar-client maind ...` или `openquasar-client quasar_client ...`
	if len(args) > 1 {
		switch args[1] {
		case "maind":
			handleMaindCompat(args[2:])
			return true
		case "quasar_client":
			handleQuasarClientCompat(args[2:])
			return true
		case "cli":
			handleCLICommand(args[2:])
			return true
		case "nc", "netcat":
			handleNetcat(args[2:])
			return true
		}
	}

	return false
}

// handleMaindCompat эмулирует поведение и аргументы оригинального бинарника maind.
func handleMaindCompat(args []string) {
	if len(args) == 0 {
		runDaemon(args)
		return
	}

	for _, arg := range args {
		switch arg {
		case "--version", "-v":
			id, _ := identity.Resolve("")
			fmt.Println(id.Version)
			return
		case "--device-id":
			id, _ := identity.Resolve("")
			fmt.Println(id.DeviceID)
			return
		case "--full-info":
			id, _ := identity.Resolve("")
			info := map[string]interface{}{
				"version":           id.Version,
				"device_id":         id.DeviceID,
				"platform":          id.Platform,
				"model":             id.Model,
				"name":              id.Name,
				"token_present":     id.Token != "",
				"xtoken_present":    id.XToken != "",
				"quasar_cfg_loaded": id.QuasarCfgLoaded,
			}
			b, _ := json.MarshalIndent(info, "", "  ")
			fmt.Println(string(b))
			return
		case "--cli":
			handleCLICommand(nil)
			return
		case "--platformd", "--daemon":
			runDaemon(stripFlag(args, arg))
			return
		case "--help", "-h":
			fmt.Println("OpenQuasar maind emulation layer")
			fmt.Println("Usage: maind [--version] [--device-id] [--full-info] [--cli] [--platformd]")
			return
		}
	}

	runDaemon(args)
}

// handleQuasarClientCompat эмулирует поведение оригинальной утилиты quasar_client,
// отправляющей кадры по ASIO IPC на локальные порты (glagold 9899, aliced 9875 и т.д.).
func handleQuasarClientCompat(args []string) {
	fs := flag.NewFlagSet("quasar_client", flag.ExitOnError)
	port := fs.Int("p", 9899, "порт целевого сервиса (ASIO IPC)")
	service := fs.String("s", "", "имя сервиса (напр. glagold, aliced)")
	msgBase64 := fs.String("m", "", "сообщение в base64 или hex")
	timeout := fs.Duration("t", 3*time.Second, "таймаут операции")
	_ = fs.Parse(args)

	targetPort := *port
	if *service != "" {
		switch strings.ToLower(*service) {
		case "glagold":
			targetPort = 9899
		case "aliced":
			targetPort = paths.AlicedIPCPort
		case "authd":
			targetPort = 9878
		case "wifid":
			targetPort = 9877
		case "updatesd":
			targetPort = 9889
		case "audioclient":
			targetPort = 9906
		case "iohub":
			targetPort = 9903
		default:
			if p, err := strconv.Atoi(*service); err == nil {
				targetPort = p
			}
		}
	}

	var payload []byte
	if *msgBase64 != "" {
		if decoded, err := base64.StdEncoding.DecodeString(*msgBase64); err == nil {
			payload = decoded
		} else if hexDec, err := hex.DecodeString(strings.TrimPrefix(*msgBase64, "0x")); err == nil {
			payload = hexDec
		} else {
			payload = []byte(*msgBase64)
		}
	} else {
		// По умолчанию отправляем тестовый кадр QuasarMessage с типом 1 (Ping)
		msg := asio.NewQuasarMessage()
		msg.MessageType = 1
		marshaled, err := msg.Marshal()
		if err != nil {
			fmt.Fprintf(os.Stderr, "marshal error: %v\n", err)
			os.Exit(1)
		}
		payload = marshaled
	}

	addr := fmt.Sprintf("127.0.0.1:%d", targetPort)
	fmt.Printf("[quasar_client] connecting to %s...\n", addr)
	conn, err := asio.Dial(addr, *timeout)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error connecting to %s: %v\n", addr, err)
		os.Exit(1)
	}
	defer conn.Close()

	if err := conn.Send(payload); err != nil {
		fmt.Fprintf(os.Stderr, "error sending frame: %v\n", err)
		os.Exit(1)
	}

	resp, err := conn.Recv()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error reading response: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("[quasar_client] received %d bytes\n", len(resp))
	parsed, err := asio.Unmarshal(resp)
	if err == nil {
		fmt.Printf("QuasarMessage: type=%d, state=%d, ip=%s, glagolSignLen=%d\n",
			parsed.MessageType, parsed.StateCode, parsed.IPAddress, len(parsed.GlagolClusterSign))
	} else {
		fmt.Printf("Raw Hex: %s\n", hex.EncodeToString(resp))
	}
}

// handleLedUtilCompat обеспечивает базовую совместимость с утилитой led_util.
func handleLedUtilCompat(args []string) {
	if len(args) == 0 {
		fmt.Println("Usage: led_util <pattern_file.led>")
		return
	}
	patternPath := args[0]
	if _, err := os.Stat(patternPath); err != nil {
		fmt.Fprintf(os.Stderr, "pattern not found: %s\n", patternPath)
		os.Exit(1)
	}
	fmt.Printf("[led_util] playing pattern %s (clean-room stub)\n", patternPath)
}

func stripFlag(args []string, flagToRemove string) []string {
	var result []string
	for _, a := range args {
		if a != flagToRemove {
			result = append(result, a)
		}
	}
	return result
}

func handleNetcat(args []string) {
	var host string
	var port string
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			continue
		}
		if host == "" {
			host = a
		} else if port == "" {
			port = a
		}
	}
	if host == "" || port == "" {
		fmt.Println("Usage: nc <host> <port>")
		return
	}

	conn, err := net.Dial("tcp", net.JoinHostPort(host, port))
	if err != nil {
		fmt.Fprintf(os.Stderr, "nc error: %v\n", err)
		os.Exit(1)
	}
	defer conn.Close()

	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(os.Stdout, conn)
		close(done)
	}()
	go func() {
		_, _ = io.Copy(conn, os.Stdin)
	}()
	<-done
}
