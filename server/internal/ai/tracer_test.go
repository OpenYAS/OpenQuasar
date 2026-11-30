package ai

import (
	"fmt"
	"testing"
	"time"
)

func TestTracerRingBuffer(t *testing.T) {
	tracer := NewTracer(3)

	for i := 1; i <= 5; i++ {
		tracer.Record(&RequestTrace{
			RequestID:    fmt.Sprintf("req-%d", i),
			DeviceID:     "device-1",
			PrivacyRoute: PrivacyHomeServer,
			StartTime:    time.Now().UTC(),
			Status:       "ok",
		})
	}

	traces := tracer.List(10, "")
	if len(traces) != 3 {
		t.Fatalf("expected 3 traces in ring buffer, got %d", len(traces))
	}

	// Самый новый первым
	if traces[0].RequestID != "req-5" || traces[2].RequestID != "req-3" {
		t.Errorf("unexpected traces order: %s, %s, %s", traces[0].RequestID, traces[1].RequestID, traces[2].RequestID)
	}

	// Старые req-1 и req-2 вытеснены
	if _, ok := tracer.Get("req-1"); ok {
		t.Errorf("req-1 should have been evicted")
	}
	if _, ok := tracer.Get("req-5"); !ok {
		t.Errorf("req-5 should exist in tracer")
	}
}

func TestTracerFilterByDevice(t *testing.T) {
	tracer := NewTracer(10)

	tracer.Record(&RequestTrace{RequestID: "r1", DeviceID: "dev-A", PrivacyRoute: PrivacyLocal, Status: "ok"})
	tracer.Record(&RequestTrace{RequestID: "r2", DeviceID: "dev-B", PrivacyRoute: PrivacyExternalCloud, Status: "ok"})
	tracer.Record(&RequestTrace{RequestID: "r3", DeviceID: "dev-A", PrivacyRoute: PrivacyHomeServer, Status: "ok"})

	tracesA := tracer.List(10, "dev-A")
	if len(tracesA) != 2 {
		t.Fatalf("expected 2 traces for dev-A, got %d", len(tracesA))
	}
	for _, tr := range tracesA {
		if tr.DeviceID != "dev-A" {
			t.Errorf("expected dev-A, got %s", tr.DeviceID)
		}
	}
}
