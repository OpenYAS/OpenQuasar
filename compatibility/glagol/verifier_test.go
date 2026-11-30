package glagol

import (
	"context"
	"testing"
	"time"

	"openquasar/compatibility/cloud"
)

type mockCloudVerifier struct {
	checkResp *cloud.CheckTokenResponse
	checkErr  error
	calls     int
}

func (m *mockCloudVerifier) Ping(ctx context.Context) (string, error)               { return "", nil }
func (m *mockCloudVerifier) Generate204(ctx context.Context) (time.Duration, error) { return 0, nil }
func (m *mockCloudVerifier) CheckUpdates(ctx context.Context, req cloud.UpdateCheckRequest) (*cloud.UpdateCheckResponse, error) {
	return nil, nil
}
func (m *mockCloudVerifier) SendMetrics(ctx context.Context, batch []byte) error { return nil }
func (m *mockCloudVerifier) GetSyncInfo(ctx context.Context, req cloud.SyncInfoRequest, authToken string) (*cloud.SyncInfoResponse, error) {
	return nil, nil
}
func (m *mockCloudVerifier) CheckGlagolToken(ctx context.Context, req cloud.CheckTokenRequest) (*cloud.CheckTokenResponse, error) {
	m.calls++
	return m.checkResp, m.checkErr
}
func (m *mockCloudVerifier) UpdateDeviceState(ctx context.Context, req cloud.DeviceStateRequest, authToken string) error {
	return nil
}
func (m *mockCloudVerifier) AllowUpdate(ctx context.Context, req cloud.UpdateActionRequest) (bool, error) {
	return true, nil
}
func (m *mockCloudVerifier) ConfirmUpdate(ctx context.Context, req cloud.UpdateActionRequest) error {
	return nil
}

func TestCloudTokenVerifier(t *testing.T) {
	mock := &mockCloudVerifier{
		checkResp: &cloud.CheckTokenResponse{
			Status: "ok",
			Owner:  true,
		},
	}

	verifier := NewCloudTokenVerifier(mock, 1*time.Minute)
	ctx := context.Background()

	// 1. Пустой токен -> false
	valid, err := verifier.VerifyToken(ctx, "", "dev-1")
	if err != nil || valid {
		t.Errorf("expected empty token to be invalid, got valid=%v, err=%v", valid, err)
	}

	// 2. Валидный токен -> запрос в облако
	valid, err = verifier.VerifyToken(ctx, "valid-token", "dev-1")
	if err != nil || !valid {
		t.Fatalf("expected valid token, got valid=%v, err=%v", valid, err)
	}
	if mock.calls != 1 {
		t.Errorf("expected 1 call to cloud, got %d", mock.calls)
	}

	// 3. Повторный запрос -> из кэша, calls остается 1
	valid, err = verifier.VerifyToken(ctx, "valid-token", "dev-1")
	if err != nil || !valid {
		t.Fatalf("expected cached valid token, got valid=%v, err=%v", valid, err)
	}
	if mock.calls != 1 {
		t.Errorf("expected cached call (calls still 1), got %d", mock.calls)
	}
}
