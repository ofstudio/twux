package web

import (
	_ "embed"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/ofstudio/twux/internal/services"
	"github.com/ofstudio/twux/internal/vk"
)

//go:embed static/vk-bridge.min.js
var vkBridgeLibJS []byte

//go:embed static/app.js
var appJS []byte

type bridgeJobRequest struct {
	Ticket      string `json:"ticket"`
	LaunchQuery string `json:"launch_query"`
}

type bridgeCompleteRequest struct {
	Ticket      string     `json:"ticket"`
	LaunchQuery string     `json:"launch_query"`
	OK          bool       `json:"ok"`
	ErrorCode   int        `json:"error_code"`
	Name        string     `json:"name"`
	Groups      []vk.Group `json:"groups"`
	Stream      vk.Stream  `json:"stream"`
}

type bridgeCompleteResponse struct {
	BroadcastID int64  `json:"broadcast_id,omitempty"`
	OK          bool   `json:"ok"`
	Done        bool   `json:"done"`
	Retryable   bool   `json:"retryable"`
	Message     string `json:"message,omitempty"`
	VKURL       string `json:"vk_url,omitempty"`
	Cancelled   bool   `json:"cancelled,omitempty"`
	GroupID     int64  `json:"group_id,omitempty"`
	VideoID     int64  `json:"video_id,omitempty"`
}

func (s *Server) staticJS(content []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		_, _ = w.Write(content)
	}
}

// bridgeJob returns the job spec to the authenticated app page after verifying
// session, job ownership and VK launch sign.
func (s *Server) bridgeJob(w http.ResponseWriter, r *http.Request) {
	if !requireJSON(w, r) {
		return
	}
	user, _ := userFrom(r.Context())
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req bridgeJobRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Ticket == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "некорректный запрос"})
		return
	}
	spec, err := s.vk.JobForBridge(user.ID, req.Ticket, req.LaunchQuery)
	if err != nil {
		writeBridgeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, spec)
}

// bridgeComplete processes the result reported by Bridge (token stays on client).
func (s *Server) bridgeComplete(w http.ResponseWriter, r *http.Request) {
	if !requireJSON(w, r) {
		return
	}
	user, _ := userFrom(r.Context())
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	var req bridgeCompleteRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Ticket == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "некорректный запрос"})
		return
	}

	res, err := s.vk.CompleteBridgeJob(user.ID, services.BridgeCompleteInput{
		Ticket:      req.Ticket,
		LaunchQuery: req.LaunchQuery,
		OK:          req.OK,
		ErrorCode:   req.ErrorCode,
		Name:        req.Name,
		Groups:      req.Groups,
		Stream:      req.Stream,
	})
	if err != nil {
		writeBridgeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, bridgeCompleteResponse{
		OK:          true,
		BroadcastID: res.BroadcastID,
		Cancelled:   res.Cancelled,
		GroupID:     res.GroupID,
		VideoID:     res.VideoID,
		Done:        res.Done,
		Retryable:   res.Retryable,
		Message:     res.Message,
		VKURL:       res.VKURL,
	})
}

func requireJSON(w http.ResponseWriter, r *http.Request) bool {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]any{"error": "expected application/json"})
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeBridgeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, services.ErrBridgeTicketInvalid):
		writeJSON(w, http.StatusGone, map[string]any{"error": err.Error()})
	case errors.Is(err, services.ErrInvalidLaunchSig), errors.Is(err, services.ErrVKAccessDenied):
		writeJSON(w, http.StatusForbidden, map[string]any{"error": err.Error()})
	case errors.Is(err, services.ErrStartCancelled):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "cancelled": true})
	case errors.Is(err, services.ErrInvalidStream):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
	case errors.Is(err, services.ErrVKNotConnected):
		writeJSON(w, http.StatusConflict, map[string]any{"error": "Список сообществ VK ещё не загружен — нажмите кнопку обновления рядом с выбором сообщества"})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "внутренняя ошибка twux"})
	}
}
