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
	ErrorCode   int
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
}

// VKService handles VK mini-app Bridge integration. The user access token never
// leaves the client: VK API methods run through VKWebAppCallAPIMethod in VK, while
// twux verifies launch HMAC signatures and receives only RTMP stream parameters.
type VKService struct {
	broadcasts *BroadcastService
	cfg        config.VK
	db         store.Store
	log        *slog.Logger
	ticketTTL  time.Duration

	mu   sync.Mutex
	jobs map[string]*BridgeJob // keyed by ticket
}

// NewVKService creates a new VKService.
func NewVKService(cfg config.VK, db store.Store, broadcasts *BroadcastService) *VKService {
	return &VKService{
		broadcasts: broadcasts,
		cfg:        cfg,
		db:         db,
		log:        noplog.Logger(),
		ticketTTL:  15 * time.Minute,
		jobs:       make(map[string]*BridgeJob),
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
		s.mu.Unlock()
		return BridgeJobSpec{}, ErrBridgeTicketInvalid
	}
	if job.Status == JobFailed {
		s.mu.Unlock()
		return BridgeJobSpec{}, ErrStartCancelled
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
	defer s.mu.Unlock()
	job, ok := s.jobs[in.Ticket]
	if !ok {
		return BridgeCompleteResult{}, ErrBridgeTicketInvalid
	}
	if job.UserID != userID {
		return BridgeCompleteResult{}, ErrVKAccessDenied
	}
	if job.Status == JobPending && time.Now().After(time.Unix(job.ExpiresAt, 0)) {
		return BridgeCompleteResult{}, ErrBridgeTicketInvalid
	}

	if job.Status == JobDone {
		return s.doneResultLocked(job), nil
	}

	if job.Kind == JobStart {
		return s.completeStartLocked(job, in)
	}
	if !in.OK {
		job.Error = bridgeFailure(in.ErrorCode)
		s.log.Warn("[bridge] job failed on client", "kind", job.Kind, "user_id", userID, "code", in.ErrorCode)
		return BridgeCompleteResult{
			BroadcastID: job.BroadcastID, Kind: job.Kind, Retryable: true,
			GroupID: positiveGroupID(job.OwnerID), Message: job.Error,
		}, nil
	}

	now := time.Now().Unix()
	switch job.Kind {
	case JobRefresh:
		groups := normalizeGroups(in.Groups)
		data, err := json.Marshal(groups)
		if err != nil {
			return BridgeCompleteResult{}, err
		}
		account, err := s.db.VKAccountGet(job.UserID)
		if err != nil {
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
			return BridgeCompleteResult{}, fmt.Errorf("failed to update vk groups: %w", err)
		}
		job.Status = JobDone
		job.Error = ""
		s.log.Info("[bridge] vk admin groups refreshed", "user_id", job.UserID, "vk_user_id", info.VKUserID, "groups", len(groups))
		return BridgeCompleteResult{Kind: JobRefresh, Done: true}, nil

	case JobStop:
		if err := s.broadcasts.MarkVKClosed(job.BroadcastID); err != nil {
			return BridgeCompleteResult{}, err
		}
		job.Status = JobDone
		job.Error = ""
		return s.doneResultLocked(job), nil
	}
	return BridgeCompleteResult{}, errors.New("unsupported bridge job kind")
}

// Only numeric VK error codes may cross the client boundary. Diagnostic
// messages can contain access tokens and other request parameters.
func bridgeFailure(code int) string {
	if code > 0 && code <= 999999 {
		return fmt.Sprintf("Ошибка VK Bridge (код %d)", code)
	}
	return "VK Bridge вернул ошибку"
}

// The ticket lock serializes duplicate completions through pipeline startup.
// Never cache RTMP credentials, only the outcome and public video coordinates.
func (s *VKService) completeStartLocked(job *BridgeJob, in BridgeCompleteInput) (BridgeCompleteResult, error) {
	if job.Status == JobPending {
		if in.Stream.VideoID > 0 {
			if in.Stream.OwnerID != job.OwnerID || job.OwnerID >= 0 {
				return BridgeCompleteResult{}, ErrInvalidStream
			}
			job.VideoID = in.Stream.VideoID
		}
		job.Error = bridgeFailure(in.ErrorCode)
		if in.OK {
			stream, err := validateBridgeStream(in.Stream, job.OwnerID)
			if err != nil {
				job.Error = err.Error()
			} else if err := s.broadcasts.StartPreparedStream(context.Background(), job.BroadcastID, stream); err == nil {
				job.Status = JobDone
				job.Error = ""
				job.ResultURL = stream.URL
				return s.doneResultLocked(job), nil
			} else if errors.Is(err, ErrBroadcastNotPending) {
				job.Error = "Запуск трансляции был отменён."
			} else {
				s.log.Error("[bridge] failed to start pipeline", "broadcast_id", job.BroadcastID, "error", err)
				job.Error = "Не удалось запустить рестрим."
			}
		}
		job.Status = JobFailed
	}
	// A repeated completion after a DB failure can only save the failure,
	// never retry a start that was already rejected.
	if err := s.broadcasts.FailPreparedStream(job.BroadcastID, job.OwnerID, job.VideoID, job.Error); err != nil {
		return BridgeCompleteResult{}, err
	}
	return BridgeCompleteResult{
		BroadcastID: job.BroadcastID, Kind: JobStart, Message: job.Error,
		Cancelled: job.VideoID > 0, GroupID: positiveGroupID(job.OwnerID), VideoID: job.VideoID,
	}, nil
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
