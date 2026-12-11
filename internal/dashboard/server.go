package dashboard

import (
	"context"
	"embed"
	"encoding/json"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"
)

//go:embed web
var webFS embed.FS

// Server serves the dashboard page, its static files and the snapshot, all behind the Access check.
type Server struct {
	Data interface {
		Snapshot(context.Context) Snapshot
	}
	Access *Access
	Log    *slog.Logger
	TTL    time.Duration // snapshot cache: page reloads must not hammer Prometheus

	mu     sync.Mutex
	cached []byte
	at     time.Time
}

func (s *Server) Mux() http.Handler {
	static, _ := fs.Sub(webFS, "web")
	files := http.FileServer(http.FS(static))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	mux.Handle("GET /api/snapshot", s.guard(http.HandlerFunc(s.snapshot)))
	mux.Handle("GET /static/", s.guard(http.StripPrefix("/static/", cacheStatic(files))))
	mux.Handle("GET /{$}", s.guard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := fs.ReadFile(static, "index.html")
		if err != nil {
			http.Error(w, "missing page", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "private, no-cache")
		_, _ = w.Write(b)
	})))
	return headers(mux)
}

// headers applies the security headers to every response.
func headers(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		hd.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("Referrer-Policy", "no-referrer")
		hd.Set("X-Frame-Options", "DENY")
		hd.Set("X-Robots-Tag", "noindex, nofollow")
		hd.Set("Cache-Control", "private, no-store") // default for every response, refusals included; handlers may relax it
		h.ServeHTTP(w, r)
	})
}

func cacheStatic(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// private: nothing of this page may be kept by a shared cache (Cloudflare caches .js, .css, fonts by default).
		if ext := path.Ext(r.URL.Path); ext == ".woff2" || ext == ".svg" {
			w.Header().Set("Cache-Control", "private, max-age=86400")
		} else {
			w.Header().Set("Cache-Control", "private, no-cache")
		}
		h.ServeHTTP(w, r)
	})
}

// guard lets a request through only with a valid Cloudflare Access token for an allowed identity. Without an Access
// configuration nothing is served (fail closed).
func (s *Server) guard(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.Access == nil || !s.Access.Configured() {
			http.Error(w, "Access is not configured: this dashboard serves nothing until it is.", http.StatusServiceUnavailable)
			return
		}
		if _, err := s.Access.Verify(r.Context(), r.Header.Get("Cf-Access-Jwt-Assertion")); err != nil {
			s.Log.Warn("request refused", "reason", err.Error(), "path", r.URL.Path)
			w.Header().Set("Cache-Control", "private, no-store")
			if strings.HasPrefix(r.URL.Path, "/api/") {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"login required"}`))
				return
			}
			http.Error(w, "Login required.", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	})
}

func (s *Server) snapshot(w http.ResponseWriter, r *http.Request) {
	ttl := s.TTL
	if ttl == 0 {
		ttl = 10 * time.Second
	}
	s.mu.Lock()
	if s.cached == nil || time.Since(s.at) > ttl {
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		snap := s.Data.Snapshot(ctx)
		cancel()
		if b, err := json.Marshal(snap); err == nil {
			s.cached, s.at = b, time.Now()
		}
	}
	b := s.cached
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	_, _ = w.Write(b)
}
