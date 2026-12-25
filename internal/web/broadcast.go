package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/ofstudio/twux/internal/models"
	"github.com/ofstudio/twux/internal/services"
	"github.com/ofstudio/twux/internal/vk"
)

type broadcastJSON struct {
	ID        int64    `json:"id"`
	Channel   string   `json:"channel"`
	Title     string   `json:"title"`
	VKVideoID *int64   `json:"vk_video_id"`
	VKURL     string   `json:"vk_url"`
	VKClosed  bool     `json:"vk_closed"`
	Status    string   `json:"status"`
	Error     string   `json:"error"`
	CreatedAt int64    `json:"created_at"`
	StartedAt *int64   `json:"started_at"`
	EndedAt   *int64   `json:"ended_at"`
	Active    bool     `json:"active"`
	Logs      []string `json:"logs,omitempty"`
}

type stateResponse struct {
	Active          *broadcastJSON  `json:"active"`
	Channels        []string        `json:"channels"`
	History         []broadcastJSON `json:"history"`
	Groups          []vk.Group      `json:"groups"`
	SelectedGroupID int64           `json:"selected_group_id"`
	VKName          string          `json:"vk_name"`
	VKUserID        int64           `json:"vk_user_id"`
}

func (s *Server) apiState(w http.ResponseWriter, r *http.Request) {
	user, _ := userFrom(r.Context())
	st, err := s.buildState(r.Context(), user.ID)
	if err != nil {
		s.log.ErrorContext(r.Context(), "[api] state error: "+err.Error())
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "не удалось загрузить состояние"})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) buildState(ctx context.Context, userID int64) (*stateResponse, error) {
	active, err := s.broadcasts.Active()
	if err != nil {
		return nil, err
	}
	history, err := s.broadcasts.History(20)
	if err != nil {
		return nil, err
	}
	channels, err := s.broadcasts.RecentChannels(recentChannelLimit)
	if err != nil {
		return nil, err
	}
	if channels == nil {
		channels = []string{}
	}
	groups, savedOwner, err := s.vk.AccountGroups(ctx, userID)
	if err != nil && !errors.Is(err, services.ErrVKNotConnected) {
		return nil, err
	}
	if groups == nil {
		groups = []vk.Group{}
	}

	// Default community: last used community (if still in admin list), else saved selection.
	var defaultGroupID int64
	for _, b := range history {
		if b.VKOwnerID != nil && *b.VKOwnerID < 0 && groupAllowed(groups, *b.VKOwnerID) {
			defaultGroupID = -*b.VKOwnerID
			break
		}
	}
	if defaultGroupID == 0 && savedOwner != nil && groupAllowed(groups, *savedOwner) {
		defaultGroupID = -*savedOwner
	}

	vkName := ""
	vkUserID := int64(0)
	if st, stErr := s.vk.Status(ctx, userID); stErr == nil && st != nil {
		vkName = st.Name
		vkUserID = st.VKUserID
	}

	resp := &stateResponse{
		Channels:        channels,
		History:         make([]broadcastJSON, 0, len(history)),
		Groups:          groups,
		SelectedGroupID: defaultGroupID,
		VKName:          vkName,
		VKUserID:        vkUserID,
	}
	if active != nil {
		item := toBroadcastJSON(active.Broadcast)
		item.Logs = active.Logs
		resp.Active = &item
	}
	for _, b := range history {
		resp.History = append(resp.History, toBroadcastJSON(b))
	}
	return resp, nil
}

func toBroadcastJSON(b models.Broadcast) broadcastJSON {
	vkURL := b.VKURL
	if b.VKOwnerID != nil && b.VKVideoID != nil && *b.VKVideoID > 0 {
		vkURL = vk.PublicURL(*b.VKOwnerID, *b.VKVideoID)
	}
	return broadcastJSON{
		ID:        b.ID,
		Channel:   b.Channel,
		Title:     b.Title,
		VKVideoID: b.VKVideoID,
		VKURL:     vkURL,
		VKClosed:  b.VKClosed,
		Status:    b.Status,
		Error:     b.Error,
		CreatedAt: b.CreatedAt,
		StartedAt: b.StartedAt,
		EndedAt:   b.EndedAt,
		Active:    b.IsActive(),
	}
}

func (s *Server) apiGroupsRefresh(w http.ResponseWriter, r *http.Request) {
	user, _ := userFrom(r.Context())
	job, err := s.vk.NewTicket(user.ID, services.JobRefresh, services.TicketOptions{})
	if err != nil {
		writeBridgeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ticket": job.Ticket})
}

type startRequest struct {
	Channel     string `json:"channel"`
	Title       string `json:"title"`
	Description string `json:"description"`
	WallPost    bool   `json:"wall_post"`
	GroupID     int64  `json:"group_id"` // positive community ID
}

func (s *Server) apiBroadcastStart(w http.ResponseWriter, r *http.Request) {
	user, _ := userFrom(r.Context())
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var req startRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "некорректный запрос"})
		return
	}

	groups, _, err := s.vk.AccountGroups(r.Context(), user.ID)
	if err != nil && !errors.Is(err, services.ErrVKNotConnected) {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "не удалось загрузить список сообществ"})
		return
	}
	if req.GroupID <= 0 || !groupAllowed(groups, -req.GroupID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Выберите сообщество VK из списка (при необходимости обновите его кнопкой рядом)."})
		return
	}

	p := services.StartParams{
		Channel:     req.Channel,
		Title:       req.Title,
		Description: req.Description,
		WallPost:    req.WallPost,
		OwnerID:     -req.GroupID,
	}
	b, err := s.broadcasts.Prepare(r.Context(), p)
	if err != nil {
		s.log.WarnContext(r.Context(), "[broadcast] prepare error: "+err.Error())
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": friendlyBroadcastError(err)})
		return
	}

	job, err := s.vk.NewTicket(user.ID, services.JobStart, services.TicketOptions{
		BroadcastID: b.ID,
		OwnerID:     *b.VKOwnerID,
		Title:       b.Title,
		Description: b.Description,
		WallPost:    b.WallPost == 1,
	})
	if err != nil {
		s.log.WarnContext(r.Context(), "[broadcast] start ticket error: "+err.Error())
		if saveErr := s.broadcasts.FailPreparedStream(b.ID, *b.VKOwnerID, 0, "не удалось создать задачу запуска VK"); saveErr != nil {
			s.log.ErrorContext(r.Context(), "[broadcast] failed to cancel start", "error", saveErr)
		}
		writeBridgeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ticket": job.Ticket, "broadcast_id": b.ID})
}

func (s *Server) apiBroadcastStop(w http.ResponseWriter, r *http.Request) {
	user, _ := userFrom(r.Context())
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var req broadcastIDRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.BroadcastID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "некорректный запрос"})
		return
	}
	b, err := s.broadcasts.Stop(r.Context(), req.BroadcastID)
	if errors.Is(err, services.ErrBroadcastNotRunning) {
		writeJSON(w, http.StatusOK, map[string]any{"done": true, "message": "Трансляция уже остановлена."})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "не удалось остановить трансляцию"})
		return
	}
	if b.VKVideoID == nil || b.VKOwnerID == nil || b.VKClosed {
		writeJSON(w, http.StatusOK, map[string]any{"done": true, "broadcast_id": b.ID})
		return
	}
	s.writeStopTicket(w, r, user.ID, *b)
}

type broadcastIDRequest struct {
	BroadcastID int64 `json:"broadcast_id"`
}

func (s *Server) apiBroadcastVKClose(w http.ResponseWriter, r *http.Request) {
	user, _ := userFrom(r.Context())
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var req broadcastIDRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.BroadcastID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "некорректный запрос"})
		return
	}
	b, err := s.broadcasts.Get(req.BroadcastID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "не удалось загрузить трансляцию"})
		return
	}
	if b.VKVideoID == nil || b.VKOwnerID == nil || b.VKClosed {
		writeJSON(w, http.StatusOK, map[string]any{"done": true, "broadcast_id": req.BroadcastID})
		return
	}
	s.writeStopTicket(w, r, user.ID, b)
}

func (s *Server) writeStopTicket(w http.ResponseWriter, r *http.Request, userID int64, b models.Broadcast) {
	job, err := s.vk.NewTicket(userID, services.JobStop, services.TicketOptions{
		BroadcastID: b.ID,
		OwnerID:     *b.VKOwnerID,
		VideoID:     *b.VKVideoID,
	})
	if err != nil {
		writeBridgeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ticket": job.Ticket, "broadcast_id": b.ID})
}

func groupAllowed(groups []vk.Group, ownerID int64) bool {
	if ownerID >= 0 {
		return false
	}
	for _, g := range groups {
		if -g.ID == ownerID {
			return true
		}
	}
	return false
}

func friendlyBroadcastError(err error) string {
	switch {
	case errors.Is(err, services.ErrBroadcastAlreadyRunning):
		return "Уже запущена другая трансляция. Дождитесь её завершения."
	case errors.Is(err, services.ErrCommunityNotSelected):
		return "Выберите сообщество VK для трансляции."
	case errors.Is(err, services.ErrInvalidChannel):
		return "Некорректное имя канала Twitch. Укажите логин канала (например, lofgirl) или ссылку вида twitch.tv/имя_канала."
	case errors.Is(err, services.ErrInvalidTitle):
		return "Укажите название трансляции для VK."
	default:
		return err.Error()
	}
}
