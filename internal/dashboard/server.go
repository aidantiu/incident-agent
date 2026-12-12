package dashboard

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"
)

//go:embed web
var webFS embed.FS

// Source is everything the dashboard reads; *Builder implements it.
type Source interface {
	Snapshot(context.Context) Snapshot
	Cluster(context.Context) Cluster
	Delivery(context.Context) Delivery
	Service(context.Context) Service
	Security(context.Context) Security
	AgentTab(context.Context) AgentTab
	Namespaces(context.Context) ([]string, error)
	Logs(context.Context, LogQuery) (Logs, error)
}

// Server serves the dashboard page, its static files and the API, all behind the Access check.
type Server struct {
	Data   Source
	Access *Access
	Log    *slog.Logger
	TTL    time.Duration // response cache: reloads and several tabs must not hammer Prometheus
	// Local skips the Access check for a preview on the owner's machine. It is honoured only for requests from a
	// loopback address; the command also binds to 127.0.0.1 only. Never set in the cluster.
	Local bool

	mu    sync.Mutex
	cache map[string]cached
	build map[string]*sync.Mutex
}

type cached struct {
	val  any
	body []byte
	at   time.Time
}

func (s *Server) Mux() http.Handler {
	static, _ := fs.Sub(webFS, "web")
	files := http.FileServer(http.FS(static))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	mux.Handle("GET /api/snapshot", s.guard(s.json("snapshot", func(ctx context.Context) any { return s.Data.Snapshot(ctx) })))
	mux.Handle("GET /api/checks", s.guard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// the checks are part of the snapshot: reuse its cache instead of building everything twice
		snap, _ := s.get(r.Context(), "snapshot", func(ctx context.Context) any { return s.Data.Snapshot(ctx) }).val.(Snapshot)
		b, _ := json.Marshal(map[string]any{"checks": snap.Checks, "errors": snap.Errors})
		writeJSON(w, http.StatusOK, b)
	})))
	mux.Handle("GET /api/cluster", s.guard(s.json("cluster", func(ctx context.Context) any { return s.Data.Cluster(ctx) })))
	mux.Handle("GET /api/delivery", s.guard(s.json("delivery", func(ctx context.Context) any { return s.Data.Delivery(ctx) })))
	mux.Handle("GET /api/service", s.guard(s.json("service", func(ctx context.Context) any { return s.Data.Service(ctx) })))
	mux.Handle("GET /api/security", s.guard(s.json("security", func(ctx context.Context) any { return s.Data.Security(ctx) })))
	mux.Handle("GET /api/agent", s.guard(s.json("agent", func(ctx context.Context) any { return s.Data.AgentTab(ctx) })))
	mux.Handle("GET /api/logs/namespaces", s.guard(http.HandlerFunc(s.namespaces)))
	mux.Handle("GET /api/logs", s.guard(http.HandlerFunc(s.logs)))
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
		if s.Local && loopback(r.RemoteAddr) {
			h.ServeHTTP(w, r)
			return
		}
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

func loopback(remote string) bool {
	host, _, err := net.SplitHostPort(remote)
	ip := net.ParseIP(host)
	return err == nil && ip != nil && ip.IsLoopback()
}

// get returns key's cached result, rebuilding it with f when older than the TTL (one build at a time per key).
func (s *Server) get(ctx context.Context, key string, f func(context.Context) any) cached {
	ttl := s.TTL
	if ttl == 0 {
		ttl = 10 * time.Second
	}
	s.mu.Lock()
	if s.build == nil {
		s.build, s.cache = map[string]*sync.Mutex{}, map[string]cached{}
	}
	lock := s.build[key]
	if lock == nil {
		lock = &sync.Mutex{}
		s.build[key] = lock
	}
	s.mu.Unlock()
	lock.Lock()
	defer lock.Unlock()
	s.mu.Lock()
	c := s.cache[key]
	s.mu.Unlock()
	if c.body != nil && time.Since(c.at) <= ttl {
		return c
	}
	bctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	v := f(bctx)
	if b, err := json.Marshal(v); err == nil {
		c = cached{val: v, body: b, at: time.Now()}
		s.mu.Lock()
		s.cache[key] = c
		s.mu.Unlock()
	}
	return c
}

// json serves key's cached result as JSON.
func (s *Server) json(key string, f func(context.Context) any) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, s.get(r.Context(), key, f).body)
	})
}

func writeJSON(w http.ResponseWriter, code int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(code)
	_, _ = w.Write(body)
}

func jsonError(w http.ResponseWriter, code int, msg string) {
	b, _ := json.Marshal(map[string]string{"error": msg})
	writeJSON(w, code, b)
}

func (s *Server) namespaces(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	ns, err := s.Data.Namespaces(ctx)
	if err != nil {
		jsonError(w, http.StatusBadGateway, "loki: "+err.Error())
		return
	}
	b, _ := json.Marshal(ns)
	writeJSON(w, http.StatusOK, b)
}

// logs runs the log viewer's search. The parameters are validated by the builder against an allow-list; the LogQL
// is built server-side, never taken from the browser.
func (s *Server) logs(w http.ResponseWriter, r *http.Request) {
	v := r.URL.Query()
	q := LogQuery{NS: v.Get("ns"), Level: v.Get("level"), Q: v.Get("q"), Range: v.Get("range")}
	if q.Level == "" {
		q.Level = "any"
	}
	if q.Range == "" {
		q.Range = "1h"
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	out, err := s.Data.Logs(ctx, q)
	var bad *BadQuery
	switch {
	case errors.As(err, &bad):
		jsonError(w, http.StatusBadRequest, bad.Error())
		return
	case err != nil:
		jsonError(w, http.StatusBadGateway, err.Error())
		return
	}
	b, _ := json.Marshal(out)
	writeJSON(w, http.StatusOK, b)
}
