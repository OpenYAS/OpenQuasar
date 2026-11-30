//go:build !js

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// runSpotifyLogin — одноразовый OAuth-логин Spotify на ПК: открывает браузер,
// принимает redirect на localhost:8888, обменивает code на refresh-токен.
// Полученный refresh_token добавляется в client.yaml колонки (spotify.user_refresh_token)
// и включает фразы «Алиса, включи мои любимые треки».
//
// usage: openquasar-client spotify-login <client_id> [client_secret]
func runSpotifyLogin(args []string) {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: openquasar-client spotify-login <client_id> [client_secret]")
		os.Exit(2)
	}
	clientID := args[0]
	clientSecret := ""
	if len(args) > 1 {
		clientSecret = args[1]
	}

	const redirectURI = "http://localhost:8888/callback"
	scopes := "user-library-read user-read-private"

	codeCh := make(chan string, 1)
	errCh := make(chan error, 1)
	mux := http.NewServeMux()
	srv := &http.Server{Addr: "localhost:8888", Handler: mux}

	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		code := r.URL.Query().Get("code")
		if code == "" {
			http.Error(w, "no code in callback", http.StatusBadRequest)
			errCh <- fmt.Errorf("no code in callback")
			return
		}
		fmt.Fprintln(w, "Spotify login OK. You can close this tab and paste the refresh token into client.yaml.")
		codeCh <- code
	})

	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
	}()

	authURL := fmt.Sprintf(
		"https://accounts.spotify.com/authorize?client_id=%s&response_type=code&redirect_uri=%s&scope=%s",
		url.QueryEscape(clientID), url.QueryEscape(redirectURI), url.QueryEscape(scopes))

	fmt.Println("Opening browser for Spotify login...")
	fmt.Println("If the browser did not open, open this URL manually:")
	fmt.Println()
	fmt.Println(authURL)
	fmt.Println()
	openBrowser(authURL)

	var code string
	select {
	case code = <-codeCh:
	case err := <-errCh:
		fmt.Fprintln(os.Stderr, "login error:", err)
		os.Exit(1)
	case <-time.After(5 * time.Minute):
		fmt.Fprintln(os.Stderr, "login timeout (5 min)")
		os.Exit(1)
	}
	_ = srv.Shutdown(context.Background())

	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", redirectURI)
	if clientSecret != "" {
		form.Set("client_id", clientID)
		form.Set("client_secret", clientSecret)
	}

	req, err := http.NewRequest(http.MethodPost, "https://accounts.spotify.com/api/token",
		strings.NewReader(form.Encode()))
	if err != nil {
		fmt.Fprintln(os.Stderr, "token request:", err)
		os.Exit(1)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Fprintln(os.Stderr, "token request:", err)
		os.Exit(1)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(os.Stderr, "token exchange failed: HTTP %d: %s\n", resp.StatusCode, string(body))
		os.Exit(1)
	}

	var tok struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal(body, &tok); err != nil {
		fmt.Fprintln(os.Stderr, "decode token:", err)
		os.Exit(1)
	}
	if tok.RefreshToken == "" {
		fmt.Fprintln(os.Stderr, "Spotify did not return a refresh_token (account already authorized earlier?)")
		os.Exit(1)
	}

	fmt.Println()
	fmt.Println("============================================================")
	fmt.Println("SUCCESS! Add this line to the speaker's client.yaml")
	fmt.Println("(section spotify:):")
	fmt.Println()
	fmt.Printf("  user_refresh_token: \"%s\"\n", tok.RefreshToken)
	fmt.Println()
	fmt.Println("Then restart the client on the speaker (/tmp/openquasar/start.sh).")
}

func openBrowser(target string) {
	switch runtime.GOOS {
	case "windows":
		_ = exec.Command("rundll32", "url.dll,FileProtocolHandler", target).Start()
	case "darwin":
		_ = exec.Command("open", target).Start()
	default:
		_ = exec.Command("xdg-open", target).Start()
	}
}
