package services

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ofstudio/twux/internal/config"
	"github.com/ofstudio/twux/internal/models"
	"github.com/ofstudio/twux/internal/restream"
	"github.com/ofstudio/twux/internal/store"
	"github.com/ofstudio/twux/internal/vk"
	"github.com/ofstudio/twux/pkg/noplog"
)

// Broadcast errors.
var (
	ErrBroadcastAlreadyRunning = errors.New("another broadcast is already running")
	ErrBroadcastNotRunning     = errors.New("no active broadcast")
	ErrCommunityNotSelected    = errors.New("vk community is not selected")
	ErrInvalidChannel          = errors.New("invalid twitch channel name")
	ErrInvalidTitle            = errors.New("stream title is required")
	ErrBroadcastNotPending     = errors.New("broadcast is not waiting for VK stream creation")
)

// StartParams are the parameters of a new broadcast from the web UI.
type StartParams struct {
	Channel     string
	Title       string
	Description string
	WallPost    bool
	OwnerID     int64 // negative community owner_id
}

// BroadcastView is a broadcast together with its recent pipeline log lines.
type BroadcastView struct {
	Broadcast models.Broadcast
	Logs      []string
}

// BroadcastService manages Twitch to VK broadcast pipelines.
// VK live creation and video.stopStreaming are executed in VK via mini-app Bridge
// because VK Bridge user tokens are IP-bound to the client; the server runs only
// the RTMP pipeline using stream parameters supplied by Bridge.
type BroadcastService struct {
	cfg     config.Restream
	db      store.Store
	log     *slog.Logger
	sup     *restream.Supervisor
	runPipe func(ctx context.Context, p restream.Params, onLine func(string)) restream.Result

	mu            sync.Mutex
	cancel        context.CancelFunc // cancel of the running pipeline, nil if none
	activeID      int64              // broadcast ID owning cancel
	pendingFinish *pipelineFinish
	logs          map[int64][]string // recent pipeline log lines per broadcast ID
	wg            sync.WaitGroup     // running pipeline lifecycles
}

const (
	logLinesMax     = 200
	pendingStartTTL = 10 * time.Minute
)

// NewBroadcastService creates a new BroadcastService.
func NewBroadcastService(cfg config.Restream, db store.Store) *BroadcastService {
	sup := restream.New()
	s := &BroadcastService{
		cfg:     cfg,
		db:      db,
		log:     noplog.Logger(),
		sup:     sup,
		logs:    make(map[int64][]string),
		runPipe: sup.Run,
	}
	return s
}

// WithLogger sets the logger.
func (s *BroadcastService) WithLogger(log *slog.Logger) *BroadcastService {
	s.log = log
	s.sup.WithLogger(log)
	return s
}

// Recover marks broadcasts left in an active state by an interrupted process as failed.
// Their VK lives may still be open on VK side and can be closed via Bridge (vk_closed = false).
func (s *BroadcastService) Recover(ctx context.Context) {
	for {
		b, err := s.db.BroadcastActive()
		if errors.Is(err, store.ErrNotFound) {
			return
		}
		if err != nil {
			s.log.ErrorContext(ctx, "[broadcast] recover check failed: "+err.Error())
			return
		}
		now := time.Now().Unix()
		b.Status = models.BroadcastFailed
		b.Error = "прервано перезапуском приложения"
		b.EndedAt = &now
		if err = s.db.BroadcastUpdate(&b); err != nil {
			s.log.ErrorContext(ctx, "[broadcast] recover update failed: "+err.Error())
			return
		}
		s.log.WarnContext(ctx, "[broadcast] stale broadcast marked failed", "id", b.ID, "channel", b.Channel)
	}
}

// Prepare validates parameters and creates a broadcast row in `starting` state,
// reserving the single active broadcast slot before the user opens VK Bridge.
func (s *BroadcastService) Prepare(_ context.Context, p StartParams) (*models.Broadcast, error) {
	channel, err := normalizeChannel(p.Channel)
	if err != nil {
		return nil, err
	}
	title := strings.TrimSpace(p.Title)
	if title == "" {
		return nil, ErrInvalidTitle
	}
	if p.OwnerID >= 0 {
		return nil, ErrCommunityNotSelected
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.saveFinishLocked(); err != nil {
		return nil, err
	}
	s.expireStalePendingLocked(time.Now())
	if s.cancel != nil {
		return nil, ErrBroadcastAlreadyRunning
	}
	if existing, err := s.db.BroadcastActive(); err == nil && existing.IsActive() {
		return nil, ErrBroadcastAlreadyRunning
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}

	wallPost := 0
	if p.WallPost {
		wallPost = 1
	}
	ownerID := p.OwnerID
	b := &models.Broadcast{
		Channel:     channel,
		Title:       title,
		Description: strings.TrimSpace(p.Description),
		WallPost:    wallPost,
		VKOwnerID:   &ownerID,
		Status:      models.BroadcastStarting,
		CreatedAt:   time.Now().Unix(),
	}
	if err = s.db.BroadcastCreate(b); err != nil {
		return nil, fmt.Errorf("failed to save broadcast: %w", err)
	}

	s.log.Info("[broadcast] prepared for VK bridge", "id", b.ID, "channel", channel, "owner_id", ownerID)
	return b, nil
}

// StartPreparedStream attaches VK live RTMP credentials created via Bridge and
// starts the supervised streamlink|ffmpeg pipeline. Returns ErrBroadcastNotPending
// if the broadcast was cancelled meanwhile.
func (s *BroadcastService) StartPreparedStream(_ context.Context, broadcastID int64, stream vk.Stream) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	b, err := s.db.BroadcastGet(broadcastID)
	if err != nil {
		return fmt.Errorf("failed to get broadcast: %w", err)
	}
	if b.Status != models.BroadcastStarting || b.VKVideoID != nil {
		return ErrBroadcastNotPending
	}
	if s.cancel != nil {
		return ErrBroadcastAlreadyRunning
	}

	now := time.Now().Unix()
	vkOwnerID := stream.OwnerID
	videoID := stream.VideoID
	b.VKOwnerID = &vkOwnerID
	b.VKVideoID = &videoID
	b.VKURL = stream.URL
	b.RTMPServer = stream.Server
	b.VKClosed = false
	b.Status = models.BroadcastLive
	b.StartedAt = &now
	b.Error = ""
	if err = s.db.BroadcastUpdate(&b); err != nil {
		return fmt.Errorf("failed to update broadcast: %w", err)
	}

	bctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.activeID = b.ID
	s.logs[b.ID] = nil
	s.wg.Add(1)
	go s.runPipeline(bctx, b, stream.Key)

	s.log.Info("[broadcast] pipeline starting with bridge stream", "id", b.ID, "video_id", stream.VideoID, "url", stream.URL)
	return nil
}

// Stop stops the running pipeline (or cancels a pending start) and returns the
// affected broadcast so the caller can close its VK live via Bridge.
func (s *BroadcastService) Stop(_ context.Context, broadcastID int64) (*models.Broadcast, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.saveFinishLocked(); err != nil {
		return nil, err
	}
	b, err := s.db.BroadcastActive()
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrBroadcastNotRunning
	}
	if err != nil {
		return nil, err
	}

	if b.ID != broadcastID || (s.cancel != nil && s.activeID != broadcastID) {
		return nil, ErrBroadcastNotRunning
	}

	now := time.Now().Unix()
	if s.cancel != nil {
		b.Status = models.BroadcastStopping
		if err = s.db.BroadcastUpdate(&b); err != nil {
			s.log.Error("[broadcast] failed to mark stopping: " + err.Error())
		}
		s.cancel()
		s.log.Info("[broadcast] stop requested", "id", b.ID)
		return &b, nil
	}

	// Pending start that has not received VK stream yet — close it directly.
	if b.Status == models.BroadcastStarting && b.VKVideoID == nil {
		b.Status = models.BroadcastEnded
		b.EndedAt = &now
		if err = s.db.BroadcastUpdate(&b); err != nil {
			return nil, fmt.Errorf("failed to cancel pending broadcast: %w", err)
		}
		s.log.Info("[broadcast] pending start cancelled by user", "id", b.ID)
		return &b, nil
	}

	return &b, nil
}

// FailPreparedStream also handles late VK results after cancellation or expiry.
// Only the first report may attach a video, so retries cannot reopen a closed live.
func (s *BroadcastService) FailPreparedStream(broadcastID, ownerID, videoID int64, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	b, err := s.db.BroadcastGet(broadcastID)
	if err != nil {
		return err
	}
	if b.VKOwnerID == nil || *b.VKOwnerID != ownerID {
		return ErrInvalidStream
	}
	if b.VKVideoID != nil {
		if *b.VKVideoID != videoID || b.IsActive() {
			return ErrBroadcastNotPending
		}
		return nil
	}
	if b.Status == models.BroadcastStarting {
		now := time.Now().Unix()
		b.Status = models.BroadcastFailed
		b.Error = reason
		b.EndedAt = &now
	}
	if videoID > 0 {
		b.VKVideoID = &videoID
		b.VKURL = vk.PublicURL(ownerID, videoID)
		b.VKClosed = false
	}
	return s.db.BroadcastUpdate(&b)
}

// MarkVKClosed records that video.stopStreaming succeeded via Bridge.
func (s *BroadcastService) MarkVKClosed(broadcastID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.db.BroadcastMarkVKClosed(broadcastID); err != nil {
		return err
	}
	s.log.Info("[broadcast] vk live marked closed", "broadcast_id", broadcastID)
	return nil
}

// Get returns a broadcast by ID.
func (s *BroadcastService) Get(id int64) (models.Broadcast, error) {
	return s.db.BroadcastGet(id)
}

// Shutdown stops the active pipeline (if any) and waits for its goroutine to finish.
func (s *BroadcastService) Shutdown() {
	s.mu.Lock()
	if s.cancel != nil {
		s.cancel()
	}
	s.mu.Unlock()

	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		s.mu.Lock()
		if err := s.saveFinishLocked(); err != nil {
			s.log.Error("[broadcast] failed to persist final status on shutdown", "error", err)
		}
		s.mu.Unlock()
	case <-time.After(20 * time.Second):
		s.log.Warn("[broadcast] shutdown timed out waiting for pipeline")
	}
}

// Active returns the currently active broadcast with its recent logs, or nil.
func (s *BroadcastService) Active() (*BroadcastView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.saveFinishLocked(); err != nil {
		return nil, err
	}
	s.expireStalePendingLocked(time.Now())

	b, err := s.db.BroadcastActive()
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	logs := append([]string(nil), s.logs[b.ID]...)
	return &BroadcastView{Broadcast: b, Logs: logs}, nil
}

// History returns the most recent broadcasts.
func (s *BroadcastService) History(limit int) ([]models.Broadcast, error) {
	return s.db.BroadcastList(limit)
}

// RecentChannels returns distinct channel names from past broadcasts, most recently used first.
func (s *BroadcastService) RecentChannels(limit int) ([]string, error) {
	return s.db.BroadcastRecentChannels(limit)
}

func (s *BroadcastService) expireStalePendingLocked(now time.Time) {
	for {
		b, err := s.db.BroadcastActive()
		if err != nil || b.Status != models.BroadcastStarting {
			return
		}
		if now.Sub(time.Unix(b.CreatedAt, 0)) < pendingStartTTL {
			return
		}
		ts := now.Unix()
		b.Status = models.BroadcastFailed
		b.Error = "запуск не подтверждён в VK за отведённое время"
		b.EndedAt = &ts
		if err = s.db.BroadcastUpdate(&b); err != nil {
			s.log.Error("[broadcast] failed to expire stale pending start: " + err.Error())
			return
		}
		s.log.Warn("[broadcast] stale pending start expired", "id", b.ID)
	}
}

// runPipeline runs the restream pipeline until it finishes. It never calls VK API
// itself; closing the VK live is confirmed via Bridge (vk_closed).
func (s *BroadcastService) runPipeline(ctx context.Context, b models.Broadcast, rtmpKey string) {
	defer s.wg.Done()

	logger := s.log.With("broadcast_id", b.ID)
	result := s.runPipe(ctx, restream.Params{
		SourceURL:     "https://www.twitch.tv/" + b.Channel,
		Quality:       s.cfg.Quality,
		RTMPServer:    b.RTMPServer,
		RTMPKey:       rtmpKey,
		StreamlinkBin: s.cfg.StreamlinkBin,
		FFmpegBin:     s.cfg.FFmpegBin,
		MaxRetries:    s.cfg.MaxRetries,
		BackoffMin:    s.cfg.BackoffMin,
		BackoffMax:    s.cfg.BackoffMax,
	}, func(line string) {
		logger.Info("[restream] " + line)
		s.appendLog(b.ID, line)
	})

	logger.Info("[broadcast] pipeline finished", "reason", result.Reason)
	s.finishPipeline(b.ID, result)
}

type pipelineFinish struct {
	id              int64
	status, message string
	endedAt         int64
}

func (s *BroadcastService) finishPipeline(broadcastID int64, result restream.Result) {
	s.mu.Lock()
	defer s.mu.Unlock()

	delete(s.logs, broadcastID)
	if s.activeID != broadcastID {
		return
	}
	s.cancel()
	s.cancel = nil
	s.activeID = 0

	f := &pipelineFinish{id: broadcastID, status: models.BroadcastEnded, endedAt: time.Now().Unix()}
	if result.Reason != restream.ReasonSourceEnded && result.Reason != restream.ReasonStopped {
		f.status = models.BroadcastFailed
		f.message = "рестрим завершился с ошибкой"
		if result.Err != nil {
			f.message += ": " + result.Err.Error()
		}
	}
	s.pendingFinish = f
	if err := s.saveFinishLocked(); err != nil {
		s.log.Error("[broadcast] failed to save final status", "id", broadcastID, "error", err)
	}
}

// A failed write is retried on the next state poll, start, stop or shutdown.
// There is only one pipeline slot and Prepare flushes it before reuse.
func (s *BroadcastService) saveFinishLocked() error {
	f := s.pendingFinish
	if f == nil {
		return nil
	}
	if err := s.db.BroadcastFinish(f.id, f.status, f.message, f.endedAt); err != nil {
		return fmt.Errorf("failed to save final status: %w", err)
	}
	s.pendingFinish = nil
	return nil
}

func (s *BroadcastService) appendLog(broadcastID int64, line string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	lines := append(s.logs[broadcastID], line)
	if len(lines) > logLinesMax {
		lines = lines[len(lines)-logLinesMax:]
	}
	s.logs[broadcastID] = lines
}

var twitchLoginRe = regexp.MustCompile(`^[A-Za-z0-9_]{3,25}$`)

// normalizeChannel extracts a Twitch login from a raw username, @handle or URL.
func normalizeChannel(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "@")
	lower := strings.ToLower(s)
	if idx := strings.Index(lower, "twitch.tv/"); idx >= 0 {
		s = s[idx+len("twitch.tv/"):]
		if i := strings.IndexAny(s, "/?#"); i >= 0 {
			s = s[:i]
		}
	}
	if !twitchLoginRe.MatchString(s) {
		return "", ErrInvalidChannel
	}
	return strings.ToLower(s), nil
}
