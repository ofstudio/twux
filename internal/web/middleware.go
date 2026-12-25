package web

import (
	"context"
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/ofstudio/twux/internal/models"
)

type userKeyType struct{}

var userKey = userKeyType{}

// userFrom returns the user from the request context.
func userFrom(ctx context.Context) (models.User, bool) {
	user, ok := ctx.Value(userKey).(models.User)
	return user, ok
}

// logging is a middleware that assigns a call ID and logs the request.
func (s *Server) logging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.log.InfoContext(r.Context(), "[http] request",
			"method", r.Method,
			"path", r.URL.Path,
			"remote", r.RemoteAddr,
		)
		next.ServeHTTP(w, r)
	})
}

// securityHeaders prevents embedding outside VK, leaks of signed launch params via
// Referer and caching of pages containing session tokens.
func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy",
			"default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; "+
				"img-src 'self' data: https:; connect-src 'self'; object-src 'none'; base-uri 'none'; "+
				"form-action 'self'; frame-ancestors https://vk.ru https://*.vk.ru https://vk.com https://*.vk.com https://vk.me https://*.vk.me")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		if !strings.HasPrefix(r.URL.Path, "/static/") {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

// requireAPIAuth authenticates JSON API calls with a Bearer session token, enforces
// CSRF header on POST and re-checks ALLOWED_VK_USERS on every request.
func (s *Server) requireAPIAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawAuth := r.Header.Get("Authorization")
		token := ""
		if strings.HasPrefix(rawAuth, "Bearer ") {
			token = strings.TrimSpace(strings.TrimPrefix(rawAuth, "Bearer "))
		}
		session, err := s.auth.VerifySession(r.Context(), token)
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "сессия истекла или недействительна"})
			return
		}
		user, err := s.auth.User(r.Context(), session.UserID)
		if err != nil || !s.auth.UserAllowed(user) {
			s.log.WarnContext(r.Context(), "[auth] API access denied: user missing or removed from allowlist", "user_id", session.UserID)
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "доступ запрещён"})
			return
		}
		if r.Method == http.MethodPost {
			csrf := r.Header.Get("X-CSRF-Token")
			if subtle.ConstantTimeCompare([]byte(csrf), []byte(session.CSRFToken)) != 1 {
				s.log.WarnContext(r.Context(), "[auth] CSRF header check failed", "path", r.URL.Path)
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "неверный CSRF-токен"})
				return
			}
		}
		ctx := context.WithValue(r.Context(), userKey, user)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
