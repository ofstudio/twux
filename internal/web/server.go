package web

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/ofstudio/twux/internal/config"
	"github.com/ofstudio/twux/internal/services"
	"github.com/ofstudio/twux/pkg/noplog"
)

// Server is the web application HTTP server.
type Server struct {
	cfg        config.HTTP
	auth       *services.AuthService
	vk         *services.VKService
	broadcasts *services.BroadcastService
	log        *slog.Logger
	http       *http.Server
}

//go:embed static/icon.svg
var iconSVG []byte

func (s *Server) staticIcon(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "image/svg+xml")
	_, _ = w.Write(iconSVG)
}

// NewServer creates a new web server.
func NewServer(cfg config.HTTP, auth *services.AuthService, vk *services.VKService, broadcasts *services.BroadcastService) *Server {
	s := &Server{
		cfg:        cfg,
		auth:       auth,
		vk:         vk,
		broadcasts: broadcasts,
		log:        noplog.Logger(),
	}
	mux := http.NewServeMux()
	mux.Handle("GET /healthz", http.HandlerFunc(s.healthz))
	mux.Handle("GET /static/vk-bridge.js", s.staticJS(vkBridgeLibJS))
	mux.Handle("GET /static/app.js", s.staticJS(appJS))
	mux.Handle("GET /static/icon.svg", http.HandlerFunc(s.staticIcon))

	// Main mini-app page inside VK iframe / WebView. Authorizes by signed VK launch query.
	mux.Handle("GET /{$}", http.HandlerFunc(s.dashboard))

	// All API endpoints require a Bearer session token issued on page load, CSRF header
	// and current ALLOWED_VK_USERS membership (checked in requireAPIAuth).
	mux.Handle("GET /api/state", s.requireAPIAuth(http.HandlerFunc(s.apiState)))
	mux.Handle("POST /api/groups/refresh", s.requireAPIAuth(http.HandlerFunc(s.apiGroupsRefresh)))
	mux.Handle("POST /api/broadcast/start", s.requireAPIAuth(http.HandlerFunc(s.apiBroadcastStart)))
	mux.Handle("POST /api/broadcast/stop", s.requireAPIAuth(http.HandlerFunc(s.apiBroadcastStop)))
	mux.Handle("POST /api/broadcast/vk-close", s.requireAPIAuth(http.HandlerFunc(s.apiBroadcastVKClose)))
	mux.Handle("POST /api/vk/bridge/job", s.requireAPIAuth(http.HandlerFunc(s.bridgeJob)))
	mux.Handle("POST /api/vk/bridge/complete", s.requireAPIAuth(http.HandlerFunc(s.bridgeComplete)))

	s.http = &http.Server{
		Addr:              cfg.Addr,
		Handler:           s.logging(s.securityHeaders(mux)),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	return s
}

// WithLogger sets the logger.
func (s *Server) WithLogger(log *slog.Logger) *Server {
	s.log = log
	return s
}

// Start runs the server until the context is done.
func (s *Server) Start(ctx context.Context) error {
	errCh := make(chan error, 1)
	go func() {
		s.log.Info("[http] server listening", "addr", s.cfg.Addr)
		if err := s.http.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case err := <-errCh:
		return fmt.Errorf("http server error: %w", err)
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := s.http.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("http server shutdown error: %w", err)
		}
		s.log.Info("[http] server stopped")
		return nil
	}
}
