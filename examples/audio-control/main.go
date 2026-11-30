// audio-control — пример управления устройством через REST API
// Quasar Server (громкость/воспроизведение).
package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

func main() {
	if len(os.Args) < 5 {
		fmt.Println(`usage: audio-control <base-url> <admin-key> <device-id> <command> [аргумент]

команды:
  volume <0..100>     — установить громкость
  play | pause | stop | next | prev
  state               — показать состояние

примеры:
  audio-control http://127.0.0.1:8080 my-admin-key example-speaker volume 42
  audio-control http://127.0.0.1:8080 my-admin-key example-speaker play`)
		os.Exit(2)
	}
	base, key, id := strings.TrimRight(os.Args[1], "/"), os.Args[2], os.Args[3]
	cmd := os.Args[4]

	var body string
	switch cmd {
	case "volume":
		if len(os.Args) < 6 {
			fmt.Fprintln(os.Stderr, "volume требует аргумент 0..100")
			os.Exit(2)
		}
		body = fmt.Sprintf(`{"command":"volume.set","payload":{"volume":%s}}`, os.Args[5])
	case "play", "pause", "stop", "next", "prev":
		body = fmt.Sprintf(`{"command":"playback.%s"}`, cmd)
	case "state":
		out := httpDo("GET", base+"/api/v1/devices/"+id+"/state", key, "")
		fmt.Println(out)
		return
	default:
		fmt.Fprintln(os.Stderr, "неизвестная команда:", cmd)
		os.Exit(2)
	}

	start := time.Now()
	out := httpDo("POST", base+"/api/v1/devices/"+id+"/commands", key, body)
	fmt.Println(out)
	fmt.Printf("за %s\n", time.Since(start).Round(time.Millisecond))
}

func httpDo(method, url, key, body string) string {
	var rdr io.Reader
	if body != "" {
		rdr = bytes.NewReader([]byte(body))
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		panic(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		panic(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var pretty bytes.Buffer
	if jsonIndent(&pretty, b) {
		b = pretty.Bytes()
	}
	if resp.StatusCode >= 300 {
		fmt.Fprintln(os.Stderr, "HTTP", resp.StatusCode)
		os.Exit(1)
	}
	return string(b)
}

func jsonIndent(buf *bytes.Buffer, b []byte) bool {
	// минималистичная проверка без зависимости: просто выводим как есть,
	// если это не JSON-объект
	if len(b) > 0 && b[0] == '{' {
		return indentSimple(buf, b)
	}
	buf.Write(b)
	return false
}

func indentSimple(buf *bytes.Buffer, b []byte) bool {
	depth := 0
	inStr := false
	esc := false
	for _, c := range b {
		if esc {
			esc = false
			buf.WriteByte(c)
			continue
		}
		switch c {
		case '\\':
			esc = true
			buf.WriteByte(c)
		case '"':
			inStr = !inStr
			buf.WriteByte(c)
		case '{', '[':
			buf.WriteByte(c)
			if !inStr {
				depth++
				buf.WriteString("\n" + strings.Repeat("  ", depth))
			}
		case '}', ']':
			if !inStr {
				depth--
				buf.WriteString("\n" + strings.Repeat("  ", depth))
			}
			buf.WriteByte(c)
		case ',':
			buf.WriteByte(c)
			if !inStr {
				buf.WriteString("\n" + strings.Repeat("  ", depth))
			}
		case ':':
			buf.WriteByte(c)
			if !inStr {
				buf.WriteByte(' ')
			}
		default:
			buf.WriteByte(c)
		}
	}
	return true
}
