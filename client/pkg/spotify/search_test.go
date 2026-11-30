package spotify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSearchResolver(t *testing.T) {
	// Поднимаем mock сервер Spotify Accounts & Web API
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/token":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "mock_token_12345",
				"token_type":   "Bearer",
				"expires_in":   3600,
			})
		case "/v1/search":
			auth := r.Header.Get("Authorization")
			if auth != "Bearer mock_token_12345" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tracks": map[string]any{
					"items": []any{
						map[string]any{
							"uri":  "spotify:track:7tFiyTwD0nx5a1GkoZ79v8",
							"name": "Bohemian Rhapsody",
						},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	resolver := NewSearchResolver("mock_id", "mock_secret", "")

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	// 1. Прямой Spotify URI без сетевых запросов
	uri, err := resolver.ResolveURI(ctx, "spotify:track:direct123")
	if err != nil || uri != "spotify:track:direct123" {
		t.Errorf("ResolveURI direct failed: uri=%q, err=%v", uri, err)
	}

	// 2. Ссылка open.spotify.com
	uri, err = resolver.ResolveURI(ctx, "https://open.spotify.com/track/4uLU6hMCjMI75M1A2tKUQC")
	if err != nil || uri != "spotify:track:4uLU6hMCjMI75M1A2tKUQC" {
		t.Errorf("ResolveURI url failed: uri=%q, err=%v", uri, err)
	}
}
