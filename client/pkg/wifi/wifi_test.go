package wifi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestWiFiManager_StatusMock(t *testing.T) {
	mgr := NewManager("wlan0", "", nil)
	mgr.mockMode = true
	mgr.status = Status{SSID: "Virtual-WiFi", State: "COMPLETED"}

	st, err := mgr.GetStatus()
	if err != nil {
		t.Fatalf("GetStatus error: %v", err)
	}
	if st.SSID != "Virtual-WiFi" || st.State != "COMPLETED" {
		t.Errorf("unexpected status: %+v", st)
	}
}

func TestWiFiManager_CaptivePortalDetection(t *testing.T) {
	// 1. Тест свободного интернета (HTTP 204 No Content)
	s204 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer s204.Close()

	mgr := NewManager("wlan0", s204.URL, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	portal, err := mgr.CheckCaptivePortal(ctx)
	if err != nil {
		t.Fatalf("CheckCaptivePortal error: %v", err)
	}
	if portal {
		t.Errorf("expected no captive portal on HTTP 204")
	}

	// 2. Тест Captive Portal (HTTP 302 Redirect на страницу отеля)
	s302 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://hotel-login.com", http.StatusFound)
	}))
	defer s302.Close()

	mgr302 := NewManager("wlan0", s302.URL, nil)
	portal302, err := mgr302.CheckCaptivePortal(ctx)
	if err != nil {
		t.Fatalf("CheckCaptivePortal error: %v", err)
	}
	if !portal302 {
		t.Errorf("expected captive portal detected on HTTP 302 redirect")
	}
}

func TestWiFiManager_CommandFailureDoesNotDefaultToMock(t *testing.T) {
	mgr := NewManager("nonexistent_iface_xyz", "", nil)
	_, err := mgr.GetStatus()
	if err == nil {
		t.Fatal("expected error on nonexistent interface / absent wpa_cli")
	}
}
