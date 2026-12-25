package web

import (
	"errors"
	"net/http"

	"github.com/ofstudio/twux/internal/services"
)

const recentChannelLimit = 5

type dashboardData struct {
	SessionToken string
	CSRF         string
	AppID        int64
	Scope        string
	APIVersion   string
	Channels     []string
	VKName       string
	VKUserID     int64
}

// healthz is a liveness probe endpoint.
func (s *Server) healthz(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}

// dashboard renders the app for an allowed VK launch or a neutral stub otherwise.
func (s *Server) dashboard(w http.ResponseWriter, r *http.Request) {
	info, err := s.vk.VerifyLoginLaunch(r.URL.RawQuery)
	if err != nil || !s.auth.IsAllowedVKUser(info.VKUserID) {
		s.render(w, r, "stub.body", "", struct{}{})
		return
	}

	token, csrf, user, err := s.auth.LoginVK(r.Context(), info)
	if err != nil {
		if errors.Is(err, services.ErrVKUserNotAllowed) {
			s.render(w, r, "stub.body", "", struct{}{})
			return
		}
		s.log.ErrorContext(r.Context(), "[auth] vk login error: "+err.Error())
		http.Error(w, "500 Internal Server Error", http.StatusInternalServerError)
		return
	}
	if err := s.vk.EnsureAccount(r.Context(), user.ID, info.VKUserID); err != nil {
		s.log.ErrorContext(r.Context(), "[vk] ensure account error: "+err.Error())
		http.Error(w, "500 Internal Server Error", http.StatusInternalServerError)
		return
	}
	name := ""
	if st, stErr := s.vk.Status(r.Context(), user.ID); stErr == nil && st != nil {
		name = st.Name
	}

	channels, err := s.broadcasts.RecentChannels(recentChannelLimit)
	if err != nil {
		s.log.ErrorContext(r.Context(), "[broadcast] recent channels error: "+err.Error())
	}

	s.render(w, r, "dashboard.body", "app-body", dashboardData{
		SessionToken: token,
		CSRF:         csrf,
		AppID:        s.vk.AppID(),
		Scope:        s.vk.Scope(),
		APIVersion:   s.vk.APIVersion(),
		Channels:     channels,
		VKName:       name,
		VKUserID:     info.VKUserID,
	})
}
