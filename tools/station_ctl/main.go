package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/gorilla/websocket"
)

type DaemonConfig struct {
	Port      int    `json:"port"`
	Token     string `json:"token"`
	PID       int    `json:"pid"`
	Protocol  int    `json:"protocol"`
	Workspace string `json:"workspace"`
}

type RPCRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int    `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type RPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int             `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   any             `json:"error,omitempty"`
}

func readDaemonConfig() (*DaemonConfig, error) {
	appData := os.Getenv("LOCALAPPDATA")
	if appData == "" {
		appData = filepath.Join(os.Getenv("USERPROFILE"), "AppData", "Local")
	}
	baseDir := filepath.Join(appData, "StationEmu")

	// 1. Прямой путь
	cfgPath := filepath.Join(baseDir, "daemon.json")
	if _, err := os.Stat(cfgPath); os.IsNotExist(err) {
		// 2. Поиск в поддиректориях StationEmu/<hash>/daemon.json
		entries, err := os.ReadDir(baseDir)
		if err == nil {
			var newestPath string
			var newestTime time.Time
			for _, entry := range entries {
				if entry.IsDir() {
					p := filepath.Join(baseDir, entry.Name(), "daemon.json")
					if fi, err := os.Stat(p); err == nil {
						if fi.ModTime().After(newestTime) {
							newestTime = fi.ModTime()
							newestPath = p
						}
					}
				}
			}
			if newestPath != "" {
				cfgPath = newestPath
			}
		}
	}

	data, err := os.ReadFile(cfgPath)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", cfgPath, err)
	}
	var cfg DaemonConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", cfgPath, err)
	}
	return &cfg, nil
}

func callRPC(conn *websocket.Conn, method string, params any) (json.RawMessage, error) {
	req := RPCRequest{
		JSONRPC: "2.0",
		ID:      1,
		Method:  method,
		Params:  params,
	}
	if err := conn.WriteJSON(req); err != nil {
		return nil, fmt.Errorf("write: %w", err)
	}
	conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	var resp RPCResponse
	if err := conn.ReadJSON(&resp); err != nil {
		return nil, fmt.Errorf("read: %w", err)
	}
	if resp.Error != nil {
		return nil, fmt.Errorf("rpc error: %v", resp.Error)
	}
	return resp.Result, nil
}

func main() {
	cmd := flag.String("cmd", "status", "command: status, start, stop, connect-adb, forward")
	targetID := flag.String("id", "lite-01", "station id")
	flag.Parse()

	cfg, err := readDaemonConfig()
	if err != nil {
		log.Fatalf("daemon config: %v", err)
	}

	wsURL := fmt.Sprintf("ws://127.0.0.1:%d/ws", cfg.Port)
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+cfg.Token)

	dialer := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
	conn, _, err := dialer.Dial(wsURL, headers)
	if err != nil {
		log.Fatalf("connect to daemon at %s: %v", wsURL, err)
	}
	defer conn.Close()

	// Handshake hello protocol 1
	if _, err := callRPC(conn, "hello", map[string]int{"protocol": 1}); err != nil {
		log.Fatalf("hello handshake: %v", err)
	}

	switch *cmd {
	case "status":
		res, err := callRPC(conn, "list_stations", nil)
		if err != nil {
			log.Fatalf("list_stations: %v", err)
		}
		var pretty map[string]any
		json.Unmarshal(res, &pretty)
		out, _ := json.MarshalIndent(pretty, "", "  ")
		fmt.Println(string(out))

	case "start":
		res, err := callRPC(conn, "start", map[string]string{"id": *targetID})
		if err != nil {
			log.Fatalf("start %s: %v", *targetID, err)
		}
		fmt.Println("Start requested:", string(res))

		// Wait for ADB
		fmt.Println("Waiting for station to boot...")
		for i := 0; i < 20; i++ {
			time.Sleep(2 * time.Second)
			c := exec.Command("R:/Software/ADB/adb.exe", "connect", "127.0.0.1:5555")
			c.Env = append(os.Environ(), "MSYS_NO_PATHCONV=1")
			out, _ := c.CombinedOutput()
			fmt.Printf("ADB connect [%d/20]: %s", i+1, string(out))
			if string(out) == "connected to 127.0.0.1:5555\n" || string(out) == "already connected to 127.0.0.1:5555\n" {
				fmt.Println("Station online via ADB!")
				break
			}
		}

	case "connect-adb":
		c := exec.Command("R:/Software/ADB/adb.exe", "connect", "127.0.0.1:5555")
		c.Env = append(os.Environ(), "MSYS_NO_PATHCONV=1")
		out, _ := c.CombinedOutput()
		fmt.Print(string(out))

	case "forward":
		c1 := exec.Command("R:/Software/ADB/adb.exe", "forward", "tcp:1961", "tcp:1961")
		c1.Env = append(os.Environ(), "MSYS_NO_PATHCONV=1")
		_ = c1.Run()
		c2 := exec.Command("R:/Software/ADB/adb.exe", "forward", "tcp:9899", "tcp:9899")
		c2.Env = append(os.Environ(), "MSYS_NO_PATHCONV=1")
		_ = c2.Run()
		fmt.Println("Forwarded 1961 (Glagol) and 9899 (glagold ASIO) to host")

	default:
		log.Fatalf("unknown command: %s", *cmd)
	}
}
