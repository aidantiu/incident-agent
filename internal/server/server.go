// Package server is the Alertmanager webhook receiver: bearer token, size limit, 202 at once, incidents handled one
// at a time in the background.
package server

import (
	"context"
	"crypto/subtle"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/aidantiu/incident-agent/internal/evidence"
	"github.com/aidantiu/incident-agent/internal/metrics"
)

type Server struct {
	Token   string
	Handle  func(ctx context.Context, t evidence.Trigger) error
	Metrics *metrics.Registry
	Log     *slog.Logger
	queue   chan evidence.Trigger
}

const maxBody = 1 << 20

func New(token string, handle func(context.Context, evidence.Trigger) error, m *metrics.Registry, log *slog.Logger) *Server {
	return &Server{Token: token, Handle: handle, Metrics: m, Log: log, queue: make(chan evidence.Trigger, 16)}
}

// Run processes queued incidents one at a time until ctx ends.
func (s *Server) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case t := <-s.queue:
			c, cancel := context.WithTimeout(ctx, 2*time.Minute)
			if err := s.Handle(c, t); err != nil {
				s.Log.Error("incident failed", "key", t.Key(), "error", err.Error())
				s.Metrics.Add("incident_agent_failed_total", 1)
			}
			cancel()
		}
	}
}

func (s *Server) Mux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok\n")) })
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) { s.Metrics.Write(w) })
	mux.HandleFunc("/alert", s.alert)
	return mux
}

func (s *Server) alert(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if s.Token == "" || subtle.ConstantTimeCompare([]byte(got), []byte(s.Token)) != 1 {
		s.Metrics.Add("incident_agent_webhook_total", 1, "result", "unauthorized")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil || len(body) > maxBody {
		s.Metrics.Add("incident_agent_webhook_total", 1, "result", "too-large")
		http.Error(w, "payload too large", http.StatusRequestEntityTooLarge)
		return
	}
	ts, err := evidence.ParseWebhook(body)
	if err != nil {
		s.Metrics.Add("incident_agent_webhook_total", 1, "result", "bad-payload")
		http.Error(w, "bad payload", http.StatusBadRequest)
		return
	}
	queued := 0
	for _, t := range ts {
		select {
		case s.queue <- t:
			queued++
		default:
			s.Metrics.Add("incident_agent_dropped_total", 1)
		}
	}
	s.Metrics.Add("incident_agent_webhook_total", 1, "result", "accepted")
	w.WriteHeader(http.StatusAccepted)
	w.Write([]byte("accepted\n"))
}
