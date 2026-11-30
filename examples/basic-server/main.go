// basic-server — минимальный пример запуска Quasar Server как библиотеки
// (тот же стек, что в e2e-тестах; порт выбирается свободный).
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"

	"openquasar/server/pkg/teststack"
)

func main() {
	st := teststack.Start(nil, teststack.Options{
		AdminKey:     "example-admin-key",
		DatabasePath: "basic-server.db",
		Devices:      map[string]string{"example-speaker": "example-token"},
	})
	defer st.HS.Close()

	ws := "ws" + strings.TrimPrefix(st.HS.URL, "http") + "/api/v1/ws"
	fmt.Println("OpenQuasar server example")
	fmt.Println("  REST:      " + st.HS.URL + "/api/v1/...")
	fmt.Println("  WebSocket: " + ws)
	fmt.Println("  admin key: example-admin-key")
	fmt.Println("  device:    example-speaker / example-token")
	fmt.Println("  db:        basic-server.db")
	fmt.Println("Запустите: openquasar-client -server " + ws +
		" -id example-speaker -token example-token")
	fmt.Println("Ctrl+C — остановка")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	<-ctx.Done()
	fmt.Println("bye")
}
