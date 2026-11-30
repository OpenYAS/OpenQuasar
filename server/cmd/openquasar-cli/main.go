// openquasar-cli — CLI администратора Quasar Server: устройства, состояния,
// события, команды.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

func main() {
	base := flag.String("url", "http://127.0.0.1:8080", "базовый URL Quasar Server")
	key := flag.String("key", os.Getenv("OPENQUASAR_ADMIN_KEY"), "admin-ключ (или OPENQUASAR_ADMIN_KEY)")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: openquasar-cli [-url URL] [-key KEY] <command> [args]")
		fmt.Fprintln(os.Stderr, `
commands:
  version                     — версия сервера и протокола
  devices                     — список устройств
  device <id>                 — карточка устройства
  state <id>                  — состояние устройства
  caps <id>                   — capabilities устройства
  events [since] [limit]      — журнал событий
  history <id> [limit]        — история команд устройства
  send <id> <command> [json]  — отправить команду (пример: send d1 volume.set {"volume":50})
  watch                       — см. examples/device-monitor (observer WS)`[1:])
	}
	flag.Parse()
	args := flag.Args()
	if len(args) == 0 {
		flag.Usage()
		os.Exit(2)
	}
	c := &client{Base: strings.TrimRight(*base, "/"), Key: *key}
	if err := dispatch(c, args); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func dispatch(c *client, args []string) error {
	switch args[0] {
	case "version":
		return c.get("/api/v1/version")
	case "devices":
		return c.get("/api/v1/devices")
	case "device":
		if err := argCount(args, 2, "device <id>"); err != nil {
			return err
		}
		return c.get("/api/v1/devices/" + args[1])
	case "state":
		if err := argCount(args, 2, "state <id>"); err != nil {
			return err
		}
		return c.get("/api/v1/devices/" + args[1] + "/state")
	case "caps":
		if err := argCount(args, 2, "caps <id>"); err != nil {
			return err
		}
		return c.get("/api/v1/devices/" + args[1] + "/capabilities")
	case "events":
		since, limit := "0", "100"
		if len(args) > 1 {
			since = args[1]
		}
		if len(args) > 2 {
			limit = args[2]
		}
		return c.get("/api/v1/events?since=" + since + "&limit=" + limit)
	case "history":
		if err := argCount(args, 2, "history <id> [limit]"); err != nil {
			return err
		}
		limit := "20"
		if len(args) > 2 {
			limit = args[2]
		}
		return c.get("/api/v1/devices/" + args[1] + "/commands?limit=" + limit)
	case "send":
		if err := argCount(args, 3, "send <id> <command> [json]"); err != nil {
			return err
		}
		payload := "{}"
		if len(args) > 3 {
			payload = args[3]
		}
		if !json.Valid([]byte(payload)) {
			return fmt.Errorf("payload is not valid JSON: %s", payload)
		}
		body := fmt.Sprintf(`{"command":%q,"payload":%s}`, args[2], payload)
		return c.post("/api/v1/devices/"+args[1]+"/commands", body)
	case "watch":
		return fmt.Errorf("watch: требуется WebSocket; используйте examples/device-monitor")
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func argCount(args []string, n int, usage string) error {
	if len(args) < n {
		return fmt.Errorf("usage: %s", usage)
	}
	return nil
}

type client struct {
	Base, Key string
}

func (c *client) do(method, path, body string) error {
	var rdr io.Reader
	if body != "" {
		rdr = bytes.NewReader([]byte(body))
	}
	req, err := http.NewRequest(method, c.Base+path, rdr)
	if err != nil {
		return err
	}
	if c.Key != "" {
		req.Header.Set("Authorization", "Bearer "+c.Key)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	var pretty bytes.Buffer
	if json.Indent(&pretty, b, "", "  ") == nil {
		b = pretty.Bytes()
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	os.Stdout.Write(b)
	if len(b) > 0 && b[len(b)-1] != '\n' {
		fmt.Println()
	}
	return nil
}

func (c *client) get(path string) error  { return c.do("GET", path, "") }
func (c *client) post(p, b string) error { return c.do("POST", p, b) }
