package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/ofstudio/twux/internal/config"
	"github.com/ofstudio/twux/internal/models"
	"github.com/ofstudio/twux/internal/store"
	"github.com/ofstudio/twux/internal/vk"
	"github.com/ofstudio/twux/pkg/noplog"
)

// VK integration errors.
var (
	ErrVKNotConnected      = errors.New("vk account is not connected")
	ErrVKSecretMissing     = errors.New("не заданы VK_MINIAPP_SECRET или VK_MINIAPP_ID в конфигурации")
	ErrBridgeTicketInvalid = errors.New("задача VK не найдена или истекла")
	ErrVKAccessDenied      = errors.New("задача или параметры запуска принадлежат другому пользователю VK")
	ErrStartCancelled      = errors.New("запуск трансляции отменён или уже выполнен")
	ErrInvalidLaunchSig    = errors.New("подпись параметров запуска VK не прошла проверку")
	ErrInvalidStream       = errors.New("некорректные параметры эфира VK")
)

// Bridge job kinds.
const (
	JobRefresh = "refresh"
	JobStart   = "start"
	JobStop    = "stop"

	JobPending = "pending"
	JobDone    = "done"
	JobFailed  = "failed"
)

// VKStatus is the cached VK profile info of a user.
type VKStatus struct {
	Name     string
	VKUserID int64
}

// TicketOptions are the parameters attached to a new Bridge job ticket.
type TicketOptions struct {
	BroadcastID int64
	OwnerID     int64 // negative community owner_id
	VideoID     int64
	Title       string
	Description string
	WallPost    bool
}

// BridgeJob is a one-time action ticket executed inside the VK mini-app via Bridge.
type BridgeJob struct {
	Ticket      string // ticket key <kind>_<hex>
	Kind        string
	UserID      int64
	BroadcastID int64
	OwnerID     int64 // negative community owner_id
	VideoID     int64
	Title       string
	Description string
	WallPost    bool
	Status      string
	Error       string
	ResultURL   string
	CreatedAt   int64
	ExpiresAt   int64
}

// BridgeJobSpec is the job description returned to the Bridge page in VK.
type BridgeJobSpec struct {
	Kind        string `json:"kind"`
	State       string `json:"state"`
	GroupID     int64  `json:"group_id,omitempty"` // positive community ID for VK API
	VideoID     int64  `json:"video_id,omitempty"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	WallPost    bool   `json:"wallpost,omitempty"`
}

// BridgeCompleteInput is the result reported by the Bridge page to twux.
type BridgeCompleteInput struct {
	Ticket      string
	LaunchQuery string
	OK          bool
	Error       string
	Name        string
	Groups      []vk.Group
	Stream      vk.Stream
}

// BridgeCompleteResult describes the outcome of processing a Bridge completion.
type BridgeCompleteResult struct {
	BroadcastID int64
	Kind        string
	Done        bool
	Retryable   bool  // job remains pending and can be retried from the Bridge page
	Cancelled   bool  // start was cancelled on server: Bridge must call stopStreaming for GroupID/VideoID
	GroupID     int64 // positive group ID (for stop or cleanup)
	VideoID     int64
	VKURL       string
	Message     string
	Stream      *vk.Stream // validated RTMP parameters for start (server-side pipeline start)
}

// VKService handles VK mini-app Bridge integration. The user access token never
// leaves the client: VK API methods run through VKWebAppCallAPIMethod in VK, while
// twux verifies launch HMAC signatures and receives only RTMP stream parameters.
type VKService struct {
	cfg       config.VK
	db        store.Store
	log       *slog.Logger
	ticketTTL time.Duration

	mu   sync.Mutex
	jobs map[string]*BridgeJob // keyed by ticket
}

// NewVKService creates a new VKService.
func NewVKService(cfg config.VK, db store.Store) *VKService {
	return &VKService{
		cfg:       cfg,
		db:        db,
		log:       noplog.Logger(),
		ticketTTL: 15 * time.Minute,
		jobs:      make(map[string]*BridgeJob),
	}
}

// WithLogger sets the logger.
func (s *VKService) WithLogger(log *slog.Logger) *VKService {
	s.log = log
	return s
}

// AppID returns configured VK mini-app ID.
func (s *VKService) AppID() int64 { return s.cfg.MiniAppID }

// Scope returns configured OAuth scope requested via Bridge.
func (s *VKService) Scope() string { return s.cfg.Scope }

// APIVersion returns configured VK API version used for Bridge API calls.
func (s *VKService) APIVersion() string { return s.cfg.APIVersion }

// VerifyLoginLaunch limits reuse of a signed URL for new sessions. Bridge
// calls from an open page verify the signature against the existing session.
func (s *VKService) VerifyLoginLaunch(rawQuery string) (vk.LaunchInfo, error) {
	info, err := vk.VerifyLaunch(rawQuery, s.cfg.MiniAppSecret, s.cfg.MiniAppID)
	now := time.Now()
	if err != nil || info.Timestamp < now.Add(-5*time.Minute).Unix() || info.Timestamp > now.Add(time.Minute).Unix() {
		return vk.LaunchInfo{}, vk.ErrInvalidLaunch
	}
	return info, nil
}

// EnsureAccount creates or aligns the VK account row for an authenticated user.
// vkUserID comes from verified VK launch params.
func (s *VKService) EnsureAccount(_ context.Context, userID, vkUserID int64) error {
	now := time.Now().Unix()
	account, err := s.db.VKAccountGet(userID)
	if errors.Is(err, store.ErrNotFound) {
		return s.db.VKAccountUpsert(models.VKAccount{
			UserID:     userID,
			VKUserID:   vkUserID,
			Name:       fmt.Sprintf("id%d", vkUserID),
			GroupsJSON: "[]",
			CreatedAt:  now,
			UpdatedAt:  now,
		})
	}
	if err != nil {
		return fmt.Errorf("failed to get vk account: %w", err)
	}
	if account.VKUserID != vkUserID {
		account.VKUserID = vkUserID
		account.UpdatedAt = now
		return s.db.VKAccountUpsert(account)
	}
	return nil
}

// Status returns the VK connection status of the user (from cached account data).
func (s *VKService) Status(_ context.Context, userID int64) (*VKStatus, error) {
	account, err := s.db.VKAccountGet(userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return &VKStatus{}, nil
		}
		return nil, fmt.Errorf("failed to get vk account: %w", err)
	}
	return &VKStatus{
		Name:     account.Name,
		VKUserID: account.VKUserID,
	}, nil
}

// AccountGroups returns cached admin communities for the connected user.
func (s *VKService) AccountGroups(_ context.Context, userID int64) ([]vk.Group, *int64, error) {
	account, err := s.db.VKAccountGet(userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil, ErrVKNotConnected
		}
		return nil, nil, fmt.Errorf("failed to get vk account: %w", err)
	}
	return parseGroups(account.GroupsJSON), account.OwnerID, nil
}

// NewTicket creates a one-time Bridge action ticket for the given twux user.
func (s *VKService) NewTicket(userID int64, kind string, opts TicketOptions) (BridgeJob, error) {
	if s.cfg.MiniAppSecret == "" || s.cfg.MiniAppID <= 0 {
		return BridgeJob{}, ErrVKSecretMissing
	}
	switch kind {
	case JobRefresh, JobStart, JobStop:
	default:
		return BridgeJob{}, fmt.Errorf("unknown bridge job kind: %s", kind)
	}
	ticketHex, err := randomToken(16) // 16 bytes -> 32 hex chars
	if err != nil {
		return BridgeJob{}, fmt.Errorf("failed to generate ticket: %w", err)
	}
	now := time.Now()
	job := &BridgeJob{
		Ticket:      kind + "_" + ticketHex,
		Kind:        kind,
		UserID:      userID,
		BroadcastID: opts.BroadcastID,
		OwnerID:     opts.OwnerID,
		VideoID:     opts.VideoID,
		Title:       opts.Title,
		Description: opts.Description,
		WallPost:    opts.WallPost,
		Status:      JobPending,
		CreatedAt:   now.Unix(),
		ExpiresAt:   now.Add(s.ticketTTL).Unix(),
	}

	s.mu.Lock()
	s.cleanupOldJobsLocked(now)
	s.jobs[job.Ticket] = job
	cp := *job
	s.mu.Unlock()

	s.log.Info("[bridge] ticket created", "kind", kind, "user_id", userID, "broadcast_id", opts.BroadcastID)
	return cp, nil
}

// JobForBridge verifies caller identity and launch params and returns the job spec.
func (s *VKService) JobForBridge(userID int64, ticket, launchQuery string) (BridgeJobSpec, error) {
	if _, err := s.verifyBridgeLaunch(userID, launchQuery); err != nil {
		return BridgeJobSpec{}, err
	}

	s.mu.Lock()
	job, ok := s.jobs[ticket]
	if !ok {
		s.mu.Unlock()
		return BridgeJobSpec{}, ErrBridgeTicketInvalid
	}
	if job.UserID != userID {
		s.mu.Unlock()
		return BridgeJobSpec{}, ErrVKAccessDenied
	}
	if time.Now().After(time.Unix(job.ExpiresAt, 0)) && job.Status != JobDone {
		job.Status = JobFailed
		job.Error = "время действия тикета истекло"
		s.mu.Unlock()
		return BridgeJobSpec{}, ErrBridgeTicketInvalid
	}
	spec := s.buildSpecLocked(job)
	bid := job.BroadcastID
	s.mu.Unlock()

	// A pending start job must still be waiting for launch in DB (not cancelled by user).
	if spec.Kind == JobStart && spec.State != JobDone {
		b, err := s.db.BroadcastGet(bid)
		if err != nil || b.Status != models.BroadcastStarting {
			return BridgeJobSpec{}, ErrStartCancelled
		}
	}
	return spec, nil
}

// CompleteBridgeJob verifies caller identity and signed launch params and applies the Bridge result.
func (s *VKService) CompleteBridgeJob(userID int64, in BridgeCompleteInput) (BridgeCompleteResult, error) {
	info, err := s.verifyBridgeLaunch(userID, in.LaunchQuery)
	if err != nil {
		return BridgeCompleteResult{}, err
	}

	s.mu.Lock()
	job, ok := s.jobs[in.Ticket]
	if !ok {
		s.mu.Unlock()
		return BridgeCompleteResult{}, ErrBridgeTicketInvalid
	}
	if job.UserID != userID {
		s.mu.Unlock()
		return BridgeCompleteResult{}, ErrVKAccessDenied
	}
	if job.Status != JobDone && time.Now().After(time.Unix(job.ExpiresAt, 0)) {
		s.mu.Unlock()
		return BridgeCompleteResult{}, ErrBridgeTicketInvalid
	}

	if job.Status == JobDone {
		res := s.doneResultLocked(job)
		s.mu.Unlock()
		return res, nil
	}

	if !in.OK {
		msg := cleanText(in.Error, 300)
		if msg == "" {
			msg = "VK Bridge вернул ошибку"
		}
		job.Error = msg
		if job.Kind == JobStart {
			// For start, a retry could create a duplicate VK live — require a fresh start from Twux.
			job.Status = JobFailed
		}
		res := BridgeCompleteResult{
			BroadcastID: job.BroadcastID,
			Kind:        job.Kind,
			Done:        false,
			Retryable:   job.Status == JobPending,
			GroupID:     positiveGroupID(job.OwnerID),
			Message:     msg,
		}
		s.mu.Unlock()
		s.log.Warn("[bridge] job failed on client", "kind", res.Kind, "user_id", job.UserID, "retryable", res.Retryable, "error", msg)
		return res, nil
	}

	now := time.Now().Unix()
	switch job.Kind {
	case JobRefresh:
		groups := normalizeGroups(in.Groups)
		data, err := json.Marshal(groups)
		if err != nil {
			s.mu.Unlock()
			return BridgeCompleteResult{}, err
		}
		account, err := s.db.VKAccountGet(job.UserID)
		if err != nil {
			s.mu.Unlock()
			if errors.Is(err, store.ErrNotFound) {
				return BridgeCompleteResult{}, ErrVKNotConnected
			}
			return BridgeCompleteResult{}, fmt.Errorf("failed to get vk account: %w", err)
		}
		account.GroupsJSON = string(data)
		if name := cleanText(in.Name, 120); name != "" {
			account.Name = name
		}
		if account.OwnerID != nil && !containsGroup(groups, -*account.OwnerID) {
			account.OwnerID = nil
		}
		account.UpdatedAt = now
		if err = s.db.VKAccountUpsert(account); err != nil {
			s.mu.Unlock()
			return BridgeCompleteResult{}, fmt.Errorf("failed to update vk groups: %w", err)
		}
		job.Status = JobDone
		job.Error = ""
		s.mu.Unlock()
		s.log.Info("[bridge] vk admin groups refreshed", "user_id", job.UserID, "vk_user_id", info.VKUserID, "groups", len(groups))
		return BridgeCompleteResult{Kind: JobRefresh, Done: true}, nil

	case JobStart:
		b, bErr := s.db.BroadcastGet(job.BroadcastID)
		if bErr != nil || b.Status != models.BroadcastStarting {
			job.Status = JobFailed
			job.Error = "запуск трансляции отменён"
			res := BridgeCompleteResult{
				BroadcastID: job.BroadcastID,
				Kind:        JobStart,
				Cancelled:   true,
				GroupID:     positiveGroupID(job.OwnerID),
				VideoID:     in.Stream.VideoID,
				Message:     "Запуск трансляции был отменён в Twux.",
			}
			s.mu.Unlock()
			return res, nil
		}
		stream, verr := validateBridgeStream(in.Stream, job.OwnerID)
		if verr != nil {
			job.Error = verr.Error()
			s.mu.Unlock()
			return BridgeCompleteResult{}, verr
		}
		job.Status = JobDone
		job.Error = ""
		job.VideoID = stream.VideoID
		job.ResultURL = stream.URL
		res := BridgeCompleteResult{
			BroadcastID: job.BroadcastID,
			Kind:        JobStart,
			Done:        true,
			GroupID:     positiveGroupID(job.OwnerID),
			VideoID:     stream.VideoID,
			VKURL:       stream.URL,
			Stream:      &stream,
		}
		s.mu.Unlock()
		s.log.Info("[bridge] vk live created", "user_id", job.UserID, "broadcast_id", job.BroadcastID, "video_id", stream.VideoID, "owner_id", stream.OwnerID)
		return res, nil

	case JobStop:
		job.Status = JobDone
		job.Error = ""
		videoID := in.Stream.VideoID
		if videoID == 0 {
			videoID = job.VideoID
		}
		res := BridgeCompleteResult{
			BroadcastID: job.BroadcastID,
			Kind:        JobStop,
			Done:        true,
			GroupID:     positiveGroupID(job.OwnerID),
			VideoID:     videoID,
		}
		s.mu.Unlock()
		s.log.Info("[bridge] vk stopStreaming confirmed", "user_id", job.UserID, "broadcast_id", job.BroadcastID, "video_id", videoID)
		return res, nil
	}
	s.mu.Unlock()
	return BridgeCompleteResult{}, errors.New("unsupported bridge job kind")
}

func (s *VKService) verifyBridgeLaunch(userID int64, launchQuery string) (vk.LaunchInfo, error) {
	info, err := vk.VerifyLaunch(launchQuery, s.cfg.MiniAppSecret, s.cfg.MiniAppID)
	if err != nil {
		s.log.Warn("[bridge] invalid launch signature")
		return vk.LaunchInfo{}, ErrInvalidLaunchSig
	}
	account, err := s.db.VKAccountGet(userID)
	if err != nil || account.VKUserID != info.VKUserID {
		s.log.Warn("[bridge] launch vk_user_id does not match session vk account", "user_id", userID)
		return vk.LaunchInfo{}, ErrVKAccessDenied
	}
	return info, nil
}

func (s *VKService) buildSpecLocked(job *BridgeJob) BridgeJobSpec {
	state := JobPending
	if job.Status == JobDone {
		state = JobDone
	}
	return BridgeJobSpec{
		Kind:        job.Kind,
		State:       state,
		GroupID:     positiveGroupID(job.OwnerID),
		VideoID:     job.VideoID,
		Title:       job.Title,
		Description: job.Description,
		WallPost:    job.WallPost,
	}
}

func (s *VKService) doneResultLocked(job *BridgeJob) BridgeCompleteResult {
	res := BridgeCompleteResult{
		BroadcastID: job.BroadcastID,
		Kind:        job.Kind,
		Done:        true,
		GroupID:     positiveGroupID(job.OwnerID),
		VideoID:     job.VideoID,
		VKURL:       job.ResultURL,
	}
	return res
}

func (s *VKService) cleanupOldJobsLocked(now time.Time) {
	cutoff := now.Add(-time.Hour).Unix()
	for k, j := range s.jobs {
		if j.ExpiresAt < cutoff {
			delete(s.jobs, k)
		}
	}
}

func positiveGroupID(ownerID int64) int64 {
	if ownerID < 0 {
		return -ownerID
	}
	return ownerID
}

func cleanText(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) > maxRunes {
		r = r[:maxRunes]
	}
	return string(r)
}

func normalizeGroups(in []vk.Group) []vk.Group {
	out := make([]vk.Group, 0, min(len(in), 500))
	for _, g := range in {
		if g.ID <= 0 {
			continue
		}
		name := cleanText(g.Name, 200)
		if name == "" {
			name = fmt.Sprintf("Сообщество %d", g.ID)
		}
		out = append(out, vk.Group{ID: g.ID, Name: name})
		if len(out) >= 500 {
			break
		}
	}
	slices.SortFunc(out, func(a, b vk.Group) int {
		if c := strings.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	return out
}

func containsGroup(groups []vk.Group, groupID int64) bool {
	for _, g := range groups {
		if g.ID == groupID {
			return true
		}
	}
	return false
}

func parseGroups(data string) []vk.Group {
	var groups []vk.Group
	if data == "" || json.Unmarshal([]byte(data), &groups) != nil {
		return nil
	}
	return groups
}

func validateBridgeStream(in vk.Stream, wantOwnerID int64) (vk.Stream, error) {
	if in.VideoID <= 0 || in.OwnerID != wantOwnerID || wantOwnerID >= 0 {
		return vk.Stream{}, fmt.Errorf("%w: эфир создан не в том сообществе или с некорректным ID", ErrInvalidStream)
	}
	u, err := url.Parse(in.Server)
	if err != nil || (u.Scheme != "rtmp" && u.Scheme != "rtmps") || u.Host == "" || u.User != nil {
		return vk.Stream{}, fmt.Errorf("%w: VK вернул некорректный адрес RTMP-сервера", ErrInvalidStream)
	}
	if in.Key == "" || len(in.Key) > 512 || strings.IndexFunc(in.Key, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return vk.Stream{}, fmt.Errorf("%w: VK вернул пустой или некорректный ключ трансляции", ErrInvalidStream)
	}
	return vk.Stream{
		Server:  u.String(),
		Key:     in.Key,
		VideoID: in.VideoID,
		OwnerID: in.OwnerID,
		URL:     vk.PublicURL(in.OwnerID, in.VideoID),
	}, nil
}
