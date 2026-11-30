// device-monitor — пример observer-канала: подписка на события устройств
// Quasar Server через WebSocket.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/gorilla/websocket"

	"openquasar/pkg/wire"
)

func main() {
	if len(os.Args) < 3 {
		fmt.Println("usage: device-monitor <ws-url> <admin-key>")
		fmt.Println("  напр.: device-monitor ws://127.0.0.1:8080/api/v1/ws my-admin-key")
		os.Exit(2)
	}
	url, key := os.Args[1], os.Args[2]

	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, os.Interrupt)

	for {
		conn, _, err := websocket.DefaultDialer.Dial(url, nil)
		if err != nil {
			fmt.Fprintln(os.Stderr, "dial:", err)
			fmt.Println("повтор через 3с…")
			select {
			case <-time.After(3 * time.Second):
				continue
			case <-interrupt:
				return
			}
		}
		fmt.Println("connected:", url)

		hello := &wire.Envelope{Type: wire.TypeObserveHello, Auth: wire.AuthInfo{Token: key}}
		b, _ := hello.Encode()
		if err := conn.WriteMessage(websocket.TextMessage, b); err != nil {
			fmt.Fprintln(os.Stderr, "hello:", err)
			conn.Close()
			continue
		}
		conn.SetReadLimit(wire.MaxMessageSize)

		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				mt, data, err := conn.ReadMessage()
				if err != nil {
					return
				}
				if mt != websocket.TextMessage {
					continue
				}
				env, err := wire.Decode(data)
				if err != nil {
					continue
				}
				switch env.Type {
				case wire.TypeSnapshotMessage:
					fmt.Printf("[snapshot] %d devices\n", len(env.Devices))
					for _, d := range env.Devices {
						fmt.Printf("  - %s (%s)\n", d.ID, d.Model)
					}
				case wire.TypeEventMessage:
					var ev struct {
						Seq      int64          `json:"sequence"`
						Time     string         `json:"time"`
						Type     string         `json:"type"`
						DeviceID string         `json:"device_id"`
						Data     map[string]any `json:"data"`
					}
					_ = json.Unmarshal(env.EventData, &ev)
					fmt.Printf("[ev %06d] %-20s %s\n", ev.Seq, ev.Type, ev.DeviceID)
				case wire.TypeServerError:
					fmt.Println("server error:", env.Code, env.Message)
				}
			}
		}()

		select {
		case <-done:
			fmt.Println("соединение закрыто; переподключение…")
			conn.Close()
			time.Sleep(2 * time.Second)
			continue
		case <-interrupt:
			conn.WriteControl(websocket.CloseMessage,
				websocket.FormatCloseMessage(websocket.CloseNormalClosure, "bye"),
				time.Now().Add(time.Second))
			conn.Close()
			return
		}
	}
}
