// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"embed"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"strings"
)

//go:embed web/next/*
var webFS embed.FS

// cspPolicy — строгая Content Security Policy.
// Запрещает inline-скрипты, eval и внешние источники ресурсов, гарантируя
// защиту от XSS и загрузки недоверенного кода в панель управления.
const cspPolicy = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self' ws: wss:; font-src 'self'; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none';"

// webPanel отдаёт встроенную веб-панель управления OpenQuasar Server.
// Поддерживает полноценную SPA-архитектуру, отдачу встроенных ассетов (HTML, CSS, JS)
// с нулевой зависимостью от внешних CDN и Node.js рантаймов.
func (s *Server) webPanel(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/panel"), "/")
	switch {
	case path == "next":
		http.Redirect(w, r, "next/", http.StatusPermanentRedirect)
		return
	case strings.HasPrefix(path, "next/"):
		path = strings.TrimPrefix(path, "next/")
	case path == "legacy" || strings.HasPrefix(path, "legacy/"):
		http.Redirect(w, r, "/panel/", http.StatusMovedPermanently)
		return
	}

	if path == "source" {
		// The operator publishes a source archive for this exact build, including
		// local modifications. A generic upstream URL would misidentify forks.
		source, err := url.Parse(os.Getenv("OPENQUASAR_CORRESPONDING_SOURCE_URL"))
		if err != nil || (source.Scheme != "https" && source.Scheme != "http") ||
			source.Hostname() == "" || source.User != nil {
			http.Error(w, "Corresponding source URL is not configured", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		http.Redirect(w, r, source.String(), http.StatusFound)
		return
	}
	sub, err := fs.Sub(webFS, "web/next")
	if err != nil {
		http.Error(w, "web assets unavailable", http.StatusInternalServerError)
		return
	}

	// Security headers
	w.Header().Set("Content-Security-Policy", cspPolicy)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")

	if path == "" || path == "index.html" {
		data, err := fs.ReadFile(sub, "index.html")
		if err != nil {
			http.Error(w, "index.html not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
		w.WriteHeader(http.StatusOK)
		w.Write(data)
		return
	}

	// Отдаём статические ассеты встроенной Svelte-панели.
	fileServer := http.FileServer(http.FS(sub))
	r2 := new(http.Request)
	*r2 = *r
	r2.URL.Path = "/" + path

	if strings.HasSuffix(path, ".css") {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	} else if strings.HasSuffix(path, ".js") {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	}
	w.Header().Set("Cache-Control", "no-cache")
	fileServer.ServeHTTP(w, r2)
}
