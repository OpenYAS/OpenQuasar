// basic-client — пример использования клиентской библиотеки OpenQuasar:
// подключение, регистрация, capabilities, обработка команд, реконнект.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"time"

	"openquasar/client/pkg/clientconf"
	"openquasar/client/pkg/mock"
	"openquasar/client/pkg/session"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Println("usage: basic-client <ws-url> [device-id] [token]")
		fmt.Println("  напр.: basic-client ws://127.0.0.1:8080/api/v1/ws example-speaker example-token")
		os.Exit(2)
	}
	cfg := clientconf.Default()
	cfg.ServerURL = os.Args[1]
	cfg.DeviceID = "example-speaker"
	cfg.Token = "example-token"
	if len(os.Args) > 2 {
		cfg.DeviceID = os.Args[2]
	}
	if len(os.Args) > 3 {
		cfg.Token = os.Args[3]
	}
	cfg.Device.Name = "Basic Client"
	if err := cfg.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, "config:", err)
		os.Exit(1)
	}

	dev := mock.New(cfg, nil) // программное устройство
	sess := session.New(cfg, dev, nil)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	go func() {
		<-ctx.Done()
		sess.Goodbye(context.Background())
	}()

	go func() {
		for {
			time.Sleep(2 * time.Second)
			st := sess.Stats()
			fmt.Printf("[state=%s] connects=%d reconnects=%d commands=%d\n",
				sess.State(), st.Connects, st.Reconnects, st.Commands)
		}
	}()
	if err := sess.Run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "session:", err)
		os.Exit(1)
	}
}
