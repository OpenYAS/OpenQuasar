package wire

import (
	"encoding/json"
	"testing"
)

func TestRoundTripHello(t *testing.T) {
	caps := map[string]bool{CapAudioVolume: true, CapDeviceState: true}
	e := Hello(ProtocolVersion, DeviceInfo{ID: "test-speaker-001", Model: "openquasar-reference", Caps: caps}, "secret")
	b, err := e.Encode()
	if err != nil {
		t.Fatal(err)
	}
	d, err := Decode(b)
	if err != nil {
		t.Fatal(err)
	}
	if d.Type != TypeDeviceHello || d.Device.ID != "test-speaker-001" || d.Auth.Token != "secret" {
		t.Fatalf("round trip mismatch: %+v", d)
	}
	if !d.Device.Caps[CapAudioVolume] {
		t.Fatal("capability lost")
	}
	if err := d.ValidateHello(); err != nil {
		t.Fatalf("valid hello rejected: %v", err)
	}
}

func TestDecodeRejectsTypeless(t *testing.T) {
	if _, err := Decode([]byte(`{"request_id":"r"}`)); err == nil {
		t.Fatal("typeless message accepted")
	}
	if _, err := Decode([]byte(`not json`)); err == nil {
		t.Fatal("invalid json accepted")
	}
}

func TestDecodeRejectsTooLarge(t *testing.T) {
	big := make([]byte, MaxMessageSize+10)
	for i := range big {
		big[i] = 'a'
	}
	if _, err := Decode(big); err == nil {
		t.Fatal("oversized message accepted")
	}
}

func TestCommandResultShapes(t *testing.T) {
	ok := CommandResultOK("req-1", json.RawMessage(`{"echo":true}`))
	b, _ := ok.Encode()
	d, _ := Decode(b)
	if d.Status != StatusOK || d.RequestID != "req-1" {
		t.Fatalf("ok result mismatch: %+v", d)
	}
	er := CommandResultError("req-2", ErrCommandUnsupported, "no led")
	b, _ = er.Encode()
	d, _ = Decode(b)
	if d.Status != StatusError || d.ErrCode != ErrCommandUnsupported {
		t.Fatalf("error result mismatch: %+v", d)
	}
}

func TestSpecExamplesParsable(t *testing.T) {
	// Примеры из постановки задачи (ЧАСТЬ XII) должны разбираться нашим
	// конвертом, даже если поля слегка отличаются от текущих хелперов.
	for _, s := range []string{
		`{"type":"device.hello","request_id":"req-001","protocol_version":1,"device":{"id":"test-speaker-001","model":"openquasar-reference"}}`,
		`{"type":"device.state","device_id":"test-speaker-001","state":{"volume":35,"playing":false}}`,
		`{"type":"device.command","request_id":"req-002","device_id":"test-speaker-001","command":"volume.set","payload":{"volume":50}}`,
	} {
		if _, err := Decode([]byte(s)); err != nil {
			t.Fatalf("spec example rejected: %v\n%s", err, s)
		}
	}
}
