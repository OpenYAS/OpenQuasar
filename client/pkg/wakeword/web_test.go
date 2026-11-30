package wakeword

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestWakewordWeb_PathTraversal verifies OQ-A03:
// Попытки чтения файлов вне каталога через ../, symlinks или некорректные имена файлов блокируются.
func TestWakewordWeb_PathTraversal(t *testing.T) {
	tmpDir := t.TempDir()
	store := NewStore(tmpDir)

	// Создаем легитимный дубль
	takePath, err := store.SaveTake("alice", 1, []int16{1, 2, 3, 4}, 16000)
	if err != nil {
		t.Fatalf("save take: %v", err)
	}
	if _, err := os.Stat(takePath); err != nil {
		t.Fatalf("take file missing: %v", err)
	}

	// Создаем секретный файл вне каталога
	secretPath := filepath.Join(tmpDir, "secret.txt")
	if err := os.WriteFile(secretPath, []byte("SUPER_SECRET_DATA"), 0644); err != nil {
		t.Fatalf("write secret: %v", err)
	}

	svc := &Service{
		cfg:   Config{UIAddr: "127.0.0.1:8780"},
		store: store,
		det:   NewDetector(DefaultFeatureParams(), 1.0),
	}
	mux := http.NewServeMux()
	svc.registerHandlers(mux)

	// 1. Попытка path traversal через word
	req := httptest.NewRequest("GET", "http://127.0.0.1/api/audio?word=../../&name=secret.txt", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound && rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 404 or 400 for path traversal word, got %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "SUPER_SECRET_DATA") {
		t.Fatalf("secret leaked via word traversal!")
	}

	// 2. Попытка path traversal через name
	req2 := httptest.NewRequest("GET", "http://127.0.0.1/api/audio?word=alice&name=../../secret.txt", nil)
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusNotFound && rec2.Code != http.StatusBadRequest {
		t.Fatalf("expected 404 or 400 for path traversal name, got %d", rec2.Code)
	}
	if strings.Contains(rec2.Body.String(), "SUPER_SECRET_DATA") {
		t.Fatalf("secret leaked via name traversal!")
	}

	// 3. Легитимный запрос должен вернуть аудио
	reqLegit := httptest.NewRequest("GET", "http://127.0.0.1/api/audio?word=alice&name=take_01.wav", nil)
	recLegit := httptest.NewRecorder()
	mux.ServeHTTP(recLegit, reqLegit)
	if recLegit.Code != http.StatusOK {
		t.Fatalf("expected 200 for legit take, got %d (body: %s)", recLegit.Code, recLegit.Body.String())
	}
	if recLegit.Header().Get("Content-Type") != "audio/wav" {
		t.Fatalf("expected audio/wav, got %s", recLegit.Header().Get("Content-Type"))
	}
}

// TestWakewordWeb_BindSecurity verifies OQ-A03:
// Небезопасный bind на внешние адреса без явного allow_external и auth_token запрещён.
func TestWakewordWeb_BindSecurity(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 1. Попытка bind на 0.0.0.0 без allow_external и auth_token
	svcInsecure := NewService(Config{
		UIAddr: "0.0.0.0:8780",
	}, nil, nil)
	err := svcInsecure.Start(ctx)
	if err == nil {
		svcInsecure.Stop()
		t.Fatalf("expected error binding to 0.0.0.0 without allow_external and auth_token")
	}

	// 2. Попытка bind на :8780 без allow_external
	svcWildcard := NewService(Config{
		UIAddr: ":8780",
	}, nil, nil)
	err = svcWildcard.Start(ctx)
	if err == nil {
		svcWildcard.Stop()
		t.Fatalf("expected error binding to :8780 without allow_external")
	}

	// 3. Проверка loopback по умолчанию
	svcDefault := NewService(Config{}, nil, nil)
	if svcDefault.cfg.UIAddr != "127.0.0.1:8780" {
		t.Fatalf("expected default UIAddr 127.0.0.1:8780, got %s", svcDefault.cfg.UIAddr)
	}
}

// TestWakewordWeb_AuthAndCSRF verifies OQ-A03:
// CSRF блокируется (Sec-Fetch-Site: cross-site и чужой Origin),
// авторизация соблюдается при наличии auth_token.
func TestWakewordWeb_AuthAndCSRF(t *testing.T) {
	tmpDir := t.TempDir()
	store := NewStore(tmpDir)
	svc := &Service{
		cfg: Config{
			UIAddr:    "127.0.0.1:8780",
			AuthToken: "test-auth-token-12345",
		},
		store: store,
		det:   NewDetector(DefaultFeatureParams(), 1.0),
	}
	mux := http.NewServeMux()
	svc.registerHandlers(mux)

	// 1. Запрос без токена
	reqNoAuth := httptest.NewRequest("POST", "/api/words", strings.NewReader(`{"name":"test"}`))
	recNoAuth := httptest.NewRecorder()
	mux.ServeHTTP(recNoAuth, reqNoAuth)
	if recNoAuth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without auth token, got %d", recNoAuth.Code)
	}

	// 2. Запрос с корректным Bearer токеном
	reqWithAuth := httptest.NewRequest("POST", "/api/words", strings.NewReader(`{"name":"test"}`))
	reqWithAuth.Header.Set("Authorization", "Bearer test-auth-token-12345")
	recWithAuth := httptest.NewRecorder()
	mux.ServeHTTP(recWithAuth, reqWithAuth)
	if recWithAuth.Code != http.StatusOK {
		t.Fatalf("expected 200 with auth token, got %d (body: %s)", recWithAuth.Code, recWithAuth.Body.String())
	}

	// 3. CSRF cross-site request
	reqCrossSite := httptest.NewRequest("POST", "/api/words", strings.NewReader(`{"name":"test2"}`))
	reqCrossSite.Header.Set("Authorization", "Bearer test-auth-token-12345")
	reqCrossSite.Header.Set("Sec-Fetch-Site", "cross-site")
	recCrossSite := httptest.NewRecorder()
	mux.ServeHTTP(recCrossSite, reqCrossSite)
	if recCrossSite.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site request, got %d", recCrossSite.Code)
	}

	// 4. Чужой Origin
	reqBadOrigin := httptest.NewRequest("POST", "/api/words", strings.NewReader(`{"name":"test3"}`))
	reqBadOrigin.Header.Set("Authorization", "Bearer test-auth-token-12345")
	reqBadOrigin.Header.Set("Origin", "http://evil-attacker.com")
	reqBadOrigin.Host = "127.0.0.1:8780"
	recBadOrigin := httptest.NewRecorder()
	mux.ServeHTTP(recBadOrigin, reqBadOrigin)
	if recBadOrigin.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for evil Origin, got %d", recBadOrigin.Code)
	}
}

// TestWakewordWeb_NoXSS verifies OQ-A04:
// В JS-коде web-панели отсутствуют уязвимые конструкции innerHTML с пользовательскими данными,
// используются textContent и createElement. Добавление слов с HTML-тегами не ломает DOM.
func TestWakewordWeb_NoXSS(t *testing.T) {
	// Проверяем страницу pageHTML: в ней не должно быть innerHTML, содержащего конкатенацию w.name
	if strings.Contains(pageHTML, ".innerHTML") {
		t.Fatalf("pageHTML still contains .innerHTML assignments! Expected safe DOM methods.")
	}
	if strings.Contains(pageHTML, "onclick=\"del(") || strings.Contains(pageHTML, "onchange=\"toggle(") {
		t.Fatalf("pageHTML still contains inline event attributes with string concatenation!")
	}

	// Проверяем API с опасными именами слов
	tmpDir := t.TempDir()
	store := NewStore(tmpDir)
	svc := &Service{
		cfg:   Config{UIAddr: "127.0.0.1:8780"},
		store: store,
		det:   NewDetector(DefaultFeatureParams(), 1.0),
	}
	mux := http.NewServeMux()
	svc.registerHandlers(mux)

	// Попытка зарегистрировать слово с тегами <script>alert(1)</script>
	payload := `{"name":"<script>alert(1)</script>"}`
	req := httptest.NewRequest("POST", "http://127.0.0.1/api/words", strings.NewReader(payload))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	// Имя должно либо очиститься, либо отклониться валидатором
	if rec.Code == http.StatusOK {
		words := svc.det.Words()
		for _, w := range words {
			if strings.Contains(w.Name, "<script>") {
				t.Fatalf("raw script tag persisted in word name: %s", w.Name)
			}
		}
	}
}

// TestEnroll_TrimSilenceAndCenterOnPeak verifies OQ-A17:
// Проверяет синхронную обрезку frames и energies при длительной тишине перед словом.
func TestEnroll_TrimSilenceAndCenterOnPeak(t *testing.T) {
	params := DefaultFeatureParams()
	feat := NewFeatures(params)

	// 5 секунд тишины (5 * 16000 = 80000 сэмплов)
	silence := make([]int16, 80000)
	// 1 секунда тона (речь)
	tone := makeTone([]float32{500, 800, 1200}, 1.0, 16000, 50)
	// 1 секунда тишины после речи
	tailSilence := make([]int16, 16000)

	allSamples := append(silence, tone...)
	allSamples = append(allSamples, tailSilence...)

	frames, energies := framesFromSamples(feat, allSamples)
	if len(frames) != len(energies) {
		t.Fatalf("lengths mismatch: frames=%d energies=%d", len(frames), len(energies))
	}
	if len(frames) < 300 {
		t.Fatalf("expected > 300 frames, got %d", len(frames))
	}

	trimmedFrames, trimmedEnergies := trimSilence(frames, energies, 20)
	if len(trimmedFrames) != len(trimmedEnergies) {
		t.Fatalf("trimSilence desynchronized lengths: frames=%d energies=%d",
			len(trimmedFrames), len(trimmedEnergies))
	}

	// Тишина должна быть отрезана: длина trimmed должна быть существенно меньше исходной
	if len(trimmedFrames) >= len(frames)/2 {
		t.Fatalf("trimSilence failed to cut long silence: got %d frames from %d",
			len(trimmedFrames), len(frames))
	}

	// centerOnPeak с синхронизированными срезами
	maxLen := 50
	centered := centerOnPeak(trimmedFrames, trimmedEnergies, maxLen)
	if len(centered) > maxLen {
		t.Fatalf("centered frames exceeded maxLen: %d > %d", len(centered), maxLen)
	}
	if len(centered) == 0 {
		t.Fatalf("centered frames unexpectedly empty")
	}
}

func TestWakewordRejectsUnexpectedHostWithoutToken(t *testing.T) {
	svc := NewService(Config{StoreDir: t.TempDir()}, nil, nil)
	mux := http.NewServeMux()
	svc.registerHandlers(mux)
	for _, endpoint := range []string{"/api/record/word", "/api/audio"} {
		req := httptest.NewRequest(http.MethodPost, "http://fixture.invalid"+endpoint, nil)
		resp := httptest.NewRecorder()
		mux.ServeHTTP(resp, req)
		if resp.Code != http.StatusForbidden {
			t.Errorf("%s: got %d, want 403", endpoint, resp.Code)
		}
	}
}
