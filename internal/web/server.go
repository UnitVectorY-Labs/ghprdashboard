// Package web serves the pull request dashboard UI and real-time SSE updates.
package web

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/UnitVectorY-Labs/ghprdashboard/internal/config"
	"github.com/UnitVectorY-Labs/ghprdashboard/internal/store"
)

//go:embed templates.html static/*
var assets embed.FS

const (
	cspHeader = "default-src 'self'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"
)

// Source provides pull request snapshots and change notifications to the web server.
type Source interface {
	Snapshot(ctx context.Context) (*store.Snapshot, error)
	Listen(ctx context.Context, onChange func())
}

// Server serves the HTML dashboard, static assets, and SSE update stream.
type Server struct {
	source    Source
	cfg       *config.Config
	version   string
	logger    *slog.Logger
	templates *template.Template

	mu      sync.Mutex
	clients map[chan struct{}]struct{}
}

// NewServer constructs a web Server with parsed templates and embedded static assets.
func NewServer(src Source, cfg *config.Config, version string, logger *slog.Logger) (*Server, error) {
	if src == nil {
		return nil, errors.New("web: source is required")
	}
	if logger == nil {
		logger = slog.Default()
	}

	funcs := template.FuncMap{
		"safeURL": SafeGitHubURL,
		"checkStatusClass": func(state store.CheckState) string {
			switch state {
			case store.CheckStatePassing:
				return "uvy-status uvy-status--ok"
			case store.CheckStateFailing:
				return "uvy-status uvy-status--danger"
			case store.CheckStatePending:
				return "uvy-status uvy-status--warn"
			default:
				return "uvy-status"
			}
		},
		"reviewBadgeClass": func(state store.ReviewState) string {
			switch state {
			case store.ReviewStateApproved:
				return "uvy-badge review-approved"
			case store.ReviewStateChangesRequested:
				return "uvy-badge review-changes"
			case store.ReviewStateCommented:
				return "uvy-badge review-commented"
			default:
				return "uvy-badge review-none"
			}
		},
		"lower": strings.ToLower,
	}

	tmpl, err := template.New("dashboard").Funcs(funcs).ParseFS(assets, "templates.html")
	if err != nil {
		return nil, fmt.Errorf("web: parse templates: %w", err)
	}

	return &Server{
		source:    src,
		cfg:       cfg,
		version:   version,
		logger:    logger,
		templates: tmpl,
		clients:   make(map[chan struct{}]struct{}),
	}, nil
}

// Handler returns the HTTP handler serving the dashboard, SSE stream, and static assets
// with strict security and CSP headers on every response.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	staticFS, err := fs.Sub(assets, "static")
	if err != nil {
		panic(fmt.Sprintf("web: embedded static fs: %v", err))
	}
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServer(http.FS(staticFS))))
	mux.HandleFunc("GET /events", s.events)
	mux.HandleFunc("GET /dashboard", func(w http.ResponseWriter, r *http.Request) {
		s.render(w, r, "dashboard")
	})
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		s.render(w, r, "page")
	})

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", cspHeader)
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}

// Run subscribes to change notifications from the source and broadcasts updates to SSE clients.
func (s *Server) Run(ctx context.Context) {
	s.source.Listen(ctx, s.broadcast)
}

func (s *Server) broadcast() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for ch := range s.clients {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (s *Server) load(ctx context.Context) (ViewModel, error) {
	qctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	snap, err := s.source.Snapshot(qctx)
	if err != nil {
		return ViewModel{}, err
	}
	return BuildViewModel(snap, s.cfg, s.version), nil
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, name string) {
	vm, err := s.load(r.Context())
	if err != nil {
		s.logger.Error("dashboard snapshot query failed")
		http.Error(w, "Dashboard temporarily unavailable. Retry shortly.", http.StatusServiceUnavailable)
		return
	}

	var buf bytes.Buffer
	if err := s.templates.ExecuteTemplate(&buf, name, vm); err != nil {
		s.logger.Error("dashboard template render failed")
		http.Error(w, "Dashboard temporarily unavailable.", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = buf.WriteTo(w)
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming unavailable", http.StatusInternalServerError)
		return
	}

	ch := make(chan struct{}, 1)
	s.mu.Lock()
	s.clients[ch] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.clients, ch)
		s.mu.Unlock()
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")

	send := func(event string, data []byte) bool {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(10 * time.Second))
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	pushSnapshot := func() bool {
		vm, err := s.load(r.Context())
		if err != nil {
			s.logger.Error("sse snapshot query failed")
			return send("unavailable", []byte(`{}`))
		}
		var buf bytes.Buffer
		if err := s.templates.ExecuteTemplate(&buf, "dashboard", vm); err != nil {
			s.logger.Error("sse template render failed")
			return send("unavailable", []byte(`{}`))
		}
		payload, err := json.Marshal(struct {
			HTML      string `json:"html"`
			UpdatedAt string `json:"updatedAt"`
		}{
			HTML:      buf.String(),
			UpdatedAt: vm.GeneratedAtISO,
		})
		if err != nil {
			return false
		}
		return send("dashboard", payload)
	}

	if !pushSnapshot() {
		return
	}

	cadence := time.NewTicker(500 * time.Millisecond)
	defer cadence.Stop()
	resync := time.NewTicker(30 * time.Second)
	defer resync.Stop()
	heartbeat := time.NewTicker(20 * time.Second)
	defer heartbeat.Stop()

	pending := false
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ch:
			pending = true
		case <-cadence.C:
			if pending {
				pending = false
				if !pushSnapshot() {
					return
				}
			}
		case <-resync.C:
			if !pushSnapshot() {
				return
			}
		case <-heartbeat.C:
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(10 * time.Second))
			if _, err := fmt.Fprint(w, ": heartbeat\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// SafeGitHubURL restricts external links to HTTPS GitHub URLs without embedded credentials.
func SafeGitHubURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, "github.com") || u.User != nil {
		return ""
	}
	return u.String()
}
