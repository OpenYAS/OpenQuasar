package asiod

import (
	"context"
	"fmt"
	"net"
	"testing"
	"time"

	"openquasar/compatibility/ipc/asio"
)

func getFreePort() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func TestMultiplexer_Dispatch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	wPort := getFreePort()
	cfg := PortsConfig{
		Wifid:    wPort,
		Authd:    getFreePort(),
		Updatesd: getFreePort(),
		Mediad:   getFreePort(),
	}

	mux := NewMultiplexer(cfg, nil, nil, "token-123", "1.0", nil)
	if err := mux.Start(ctx); err != nil {
		t.Fatalf("start multiplexer: %v", err)
	}
	defer mux.Close()

	time.Sleep(50 * time.Millisecond)

	// Подключаемся к wifid
	client, err := asio.Dial(net.JoinHostPort("127.0.0.1", fmt.Sprintf("%d", wPort)), 2*time.Second)
	if err != nil {
		t.Fatalf("dial wifid: %v", err)
	}
	defer client.Close()

	req := asio.NewQuasarMessage()
	req.MessageType = 10
	reqBytes, _ := req.Marshal()

	respBytes, err := client.Call(reqBytes)
	if err != nil {
		t.Fatalf("call wifid error: %v", err)
	}

	respMsg, err := asio.Unmarshal(respBytes)
	if err != nil {
		t.Fatalf("unmarshal response error: %v", err)
	}

	if respMsg.MessageType != 11 {
		t.Errorf("expected message_type 11, got %d", respMsg.MessageType)
	}
}

func TestMultiplexer_BindRollback(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Occupy a port externally
	occupiedListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupiedListener.Close()
	occupiedPort := occupiedListener.Addr().(*net.TCPAddr).Port

	p1 := getFreePort()
	cfg := PortsConfig{
		Wifid:    p1,
		Authd:    occupiedPort, // will fail to bind
		Updatesd: getFreePort(),
		Mediad:   getFreePort(),
	}

	mux := NewMultiplexer(cfg, nil, nil, "token-123", "1.0", nil)
	err = mux.Start(ctx)
	if err == nil {
		mux.Close()
		t.Fatal("expected Start to fail due to occupied port")
	}

	// Verify that p1 was rolled back and is now free to bind
	l, testErr := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p1))
	if testErr != nil {
		t.Fatalf("port %d was not rolled back: %v", p1, testErr)
	}
	l.Close()
}
