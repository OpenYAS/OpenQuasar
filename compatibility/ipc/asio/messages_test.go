package asio

import (
	"bytes"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"testing"
	"time"
)

func TestQuasarMessageRoundTrip(t *testing.T) {
	orig := NewQuasarMessage()
	orig.MessageType = 42
	orig.IPAddress = "192.168.1.100"
	orig.StateCode = 82
	orig.GlagolClusterSign = []byte("cluster-sign-bytes")
	orig.ConfigEvents = []byte("config-events-payload")
	orig.ConfigSubscriptions = []byte("config-subs-payload")

	// Добавляем неизвестное поле для проверки сохранения unknown fields
	fakeUnknownBytes := []byte{0xfa, 0x07, 0x04, 't', 'e', 's', 't'} // tag 127 (127<<3 | 2), len 4
	orig.UnknownFields[127] = fakeUnknownBytes

	data, err := orig.Marshal()
	if err != nil {
		t.Fatalf("Marshal error: %v", err)
	}

	decoded, err := Unmarshal(data)
	if err != nil {
		t.Fatalf("Unmarshal error: %v", err)
	}

	if decoded.MessageType != orig.MessageType {
		t.Errorf("MessageType mismatch: %d != %d", decoded.MessageType, orig.MessageType)
	}
	if decoded.IPAddress != orig.IPAddress {
		t.Errorf("IPAddress mismatch: %s != %s", decoded.IPAddress, orig.IPAddress)
	}
	if decoded.StateCode != orig.StateCode {
		t.Errorf("StateCode mismatch: %d != %d", decoded.StateCode, orig.StateCode)
	}
	if !bytes.Equal(decoded.GlagolClusterSign, orig.GlagolClusterSign) {
		t.Errorf("GlagolClusterSign mismatch")
	}
	if !bytes.Equal(decoded.ConfigEvents, orig.ConfigEvents) {
		t.Errorf("ConfigEvents mismatch")
	}
	if !bytes.Equal(decoded.ConfigSubscriptions, orig.ConfigSubscriptions) {
		t.Errorf("ConfigSubscriptions mismatch")
	}

	// Проверяем сохранность неизвестного поля
	if !bytes.Equal(decoded.UnknownFields[127], fakeUnknownBytes) {
		t.Errorf("Unknown field 127 preservation failed: got %x, expected %x",
			decoded.UnknownFields[127], fakeUnknownBytes)
	}
}

func TestObservedGlagoldFrameDecode(t *testing.T) {
	// Эталонный hex-дамп полезной нагрузки glagold (порт 9899, EV-0017)
	payloadHex := "e20f0b420931302e302e322e3135e80f52"
	payloadBytes, err := hex.DecodeString(payloadHex)
	if err != nil {
		t.Fatalf("hex decode error: %v", err)
	}

	msg, err := Unmarshal(payloadBytes)
	if err != nil {
		t.Fatalf("Unmarshal observed glagold payload error: %v", err)
	}

	if msg.IPAddress != "10.0.2.15" {
		t.Errorf("expected IPAddress '10.0.2.15', got %q", msg.IPAddress)
	}
	if msg.StateCode != 82 {
		t.Errorf("expected StateCode 82, got %d", msg.StateCode)
	}
}

func TestServerClientCommunication(t *testing.T) {
	srv, err := Listen("127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen error: %v", err)
	}
	defer srv.Close()

	// Handler: echo request with prefix "ECHO:"
	go srv.Serve(func(req []byte) ([]byte, error) {
		return append([]byte("ECHO:"), req...), nil
	})

	client, err := Dial(srv.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatalf("Dial error: %v", err)
	}
	defer client.Close()

	reqPayload := []byte("hello-asio-ipc")
	resp, err := client.Call(reqPayload)
	if err != nil {
		t.Fatalf("Call error: %v", err)
	}

	expected := "ECHO:hello-asio-ipc"
	if string(resp) != expected {
		t.Errorf("expected %q, got %q", expected, string(resp))
	}
}

func TestServerRejectsOversized(t *testing.T) {
	srv, err := Listen("127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen error: %v", err)
	}
	defer srv.Close()

	go srv.Serve(func(req []byte) ([]byte, error) {
		return []byte("ok"), nil
	})

	conn, err := net.Dial("tcp", srv.Addr().String())
	if err != nil {
		t.Fatalf("dial error: %v", err)
	}
	defer conn.Close()

	// Отправляем заголовок длины > 10 МиБ (10485860 байт = 0x00A00064)
	oversizedHeader := []byte{0x64, 0x00, 0xa0, 0x00}
	if _, err := conn.Write(oversizedHeader); err != nil {
		t.Fatalf("write error: %v", err)
	}

	buf := make([]byte, 16)
	conn.SetReadDeadline(time.Now().Add(time.Second))
	n, err := conn.Read(buf)
	if n != 0 || !errors.Is(err, io.EOF) {
		t.Errorf("expected immediate EOF on oversized length header, got n=%d, err=%v", n, err)
	}
}

func TestQuasarMessage_RequestIDAndPayloadRoundTrip(t *testing.T) {
	orig := NewQuasarMessage()
	orig.RequestID = "req-998877-uuid"
	orig.Payload = []byte{0x08, 0x03, 0x12, 0x05, 'A', 'l', 'i', 'c', 'e'}
	orig.Type = TypeAliceState

	data, err := orig.Marshal()
	if err != nil {
		t.Fatalf("Marshal error: %v", err)
	}

	decoded, err := Unmarshal(data)
	if err != nil {
		t.Fatalf("Unmarshal error: %v", err)
	}

	if decoded.RequestID != orig.RequestID {
		t.Fatalf("RequestID mismatch: %s != %s", decoded.RequestID, orig.RequestID)
	}
	if !bytes.Equal(decoded.Payload, orig.Payload) {
		t.Fatalf("Payload mismatch: %x != %x", decoded.Payload, orig.Payload)
	}
	if decoded.Type != TypeAliceState {
		t.Fatalf("Type mismatch: %d != %d", decoded.Type, TypeAliceState)
	}
}
