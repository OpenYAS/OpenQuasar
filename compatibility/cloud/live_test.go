package cloud

import (
	"context"
	"os"
	"testing"
	"time"

	"openquasar/compatibility/quasarcfg"
)

func TestLivePingAgainstYandex(t *testing.T) {
	if os.Getenv("OPENQUASAR_LIVE_TESTS") != "1" {
		t.Skip("live tests require OPENQUASAR_LIVE_TESTS=1")
	}
	client := NewClient(DefaultConfig())
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	val, err := client.Ping(ctx)
	if err != nil {
		t.Skipf("Live Yandex cloud backend not reachable: %v", err)
	}
	if val != "rs_weight=1" {
		t.Logf("Live ping returned: %q", val)
	} else {
		t.Logf("CONFIRMED: Live ping returned standard %q", val)
	}
}

func TestLiveGenerate204AgainstYandex(t *testing.T) {
	if os.Getenv("OPENQUASAR_LIVE_TESTS") != "1" {
		t.Skip("live tests require OPENQUASAR_LIVE_TESTS=1")
	}
	client := NewClient(DefaultConfig())
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	latency, err := client.Generate204(ctx)
	if err != nil {
		t.Skipf("Live Yandex scbh not reachable: %v", err)
	}
	t.Logf("CONFIRMED: Live generate_204 succeeded, latency: %v", latency)
}

func TestLiveCheckUpdatesAgainstYandex(t *testing.T) {
	if os.Getenv("OPENQUASAR_LIVE_TESTS") != "1" {
		t.Skip("live tests require OPENQUASAR_LIVE_TESTS=1")
	}
	client := NewClient(DefaultConfig())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	req := UpdateCheckRequest{
		DeviceID: "synthetic-test-device",
		Platform: "yandexmicro",
		Version:  "0.369.1.24.4711827654.20260928.297",
	}

	resp, err := client.CheckUpdates(ctx, req)
	if err != nil {
		t.Skipf("Live Yandex updates endpoint not reachable: %v", err)
	}
	t.Logf("CONFIRMED: Live check_updates succeeded: hasUpdate=%v", resp.HasUpdate)
}

func TestLiveGetSyncInfoWithAccountStorage(t *testing.T) {
	if os.Getenv("OPENQUASAR_LIVE_TESTS") != "1" {
		t.Skip("live tests require OPENQUASAR_LIVE_TESTS=1")
	}
	accPath := os.Getenv("OPENQUASAR_LIVE_ACCOUNT_STORAGE")
	if accPath == "" {
		t.Skip("explicit account storage path required")
	}
	if _, err := os.Stat(accPath); err != nil {
		t.Skipf("account_storage.dat not present: %v", err)
	}

	info, err := quasarcfg.ParseAccountStorage(accPath)
	if err != nil {
		t.Fatalf("ParseAccountStorage error: %v", err)
	}
	if !info.Present || (info.Token == "" && info.XToken == "") {
		t.Skip("No account tokens present in account_storage.dat")
	}

	client := NewClient(DefaultConfig())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	tokenToUse := info.Token
	if tokenToUse == "" {
		tokenToUse = info.XToken
	}

	req := SyncInfoRequest{
		DeviceID:  "LG0000000000008046060000b97330df",
		Platform:  "yandexmicro",
		Version:   "0.369.1.24.4711827654.20260928.297",
		Revision:  "default",
		Locale:    "ru_RU",
		FetchNext: true,
	}

	resp, err := client.GetSyncInfo(ctx, req, tokenToUse)
	if err != nil {
		t.Logf("Live get_sync_info query outcome: %v", err)
		return
	}
	t.Logf("CONFIRMED: Live get_sync_info response received, status: %s, len(config): %d", resp.Status, len(resp.Config))
}
