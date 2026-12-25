package services

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ofstudio/twux/internal/config"
	"github.com/ofstudio/twux/internal/models"
	"github.com/ofstudio/twux/internal/restream"
	"github.com/ofstudio/twux/internal/store"
	"github.com/ofstudio/twux/internal/vk"
)

func testBroadcastService(t *testing.T) (*BroadcastService, store.Store) {
	t.Helper()
	db, err := store.NewSQLite(filepath.Join(t.TempDir(), "test.db"), store.SchemaVersion)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	st := store.NewSQLiteStore(db)

	_, err = st.UserUpsert("admin")
	require.NoError(t, err)

	cfg := config.Restream{Quality: "best", StreamlinkBin: "sl", FFmpegBin: "ff", MaxRetries: 0, BackoffMin: time.Millisecond, BackoffMax: time.Millisecond}
	return NewBroadcastService(cfg, st), st
}

func bridgeTestStream() vk.Stream {
	return vk.Stream{
		Server:  "rtmp://ovsu.okcdn.ru/input/",
		Key:     "key123",
		VideoID: 456239999,
		OwnerID: -70448593,
		URL:     "https://vkvideo.ru/live-70448593_456239999",
	}
}

func waitStatus(t *testing.T, st store.Store, want string) models.Broadcast {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		b, err := st.BroadcastActive()
		if err != nil {
			break
		}
		if b.Status == want {
			return b
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for status %s", want)
	return models.Broadcast{}
}

func TestBroadcastLifecycleUserStopAndBridgeClose(t *testing.T) {
	bs, st := testBroadcastService(t)
	ctx := context.Background()

	logged := make(chan struct{})
	bs.runPipe = func(runCtx context.Context, p restream.Params, onLine func(string)) restream.Result {
		require.Equal(t, "https://www.twitch.tv/lofigirl", p.SourceURL)
		require.Equal(t, "rtmp://ovsu.okcdn.ru/input/", p.RTMPServer)
		require.Equal(t, "key123", p.RTMPKey)
		onLine("ffmpeg: ok")
		close(logged)
		<-runCtx.Done()
		return restream.Result{Reason: restream.ReasonStopped}
	}

	b, err := bs.Prepare(ctx, StartParams{Channel: "https://www.twitch.tv/LofiGirl", Title: "Test live", WallPost: true, OwnerID: -70448593})
	require.NoError(t, err)
	require.Equal(t, models.BroadcastStarting, b.Status)

	// Second start while preparing or running is rejected.
	_, err = bs.Prepare(ctx, StartParams{Channel: "lofigirl", Title: "2", OwnerID: -70448593})
	require.ErrorIs(t, err, ErrBroadcastAlreadyRunning)

	require.NoError(t, bs.StartPreparedStream(ctx, b.ID, bridgeTestStream()))
	live := waitStatus(t, st, models.BroadcastLive)
	require.Equal(t, "lofigirl", live.Channel)
	require.Equal(t, "Test live", live.Title)
	require.NotNil(t, live.VKVideoID)
	require.False(t, live.VKClosed)

	_, err = bs.Prepare(ctx, StartParams{Channel: "lofigirl", Title: "3", OwnerID: -70448593})
	require.ErrorIs(t, err, ErrBroadcastAlreadyRunning)

	// Duplicate StartPreparedStream does not spawn a second pipeline.
	require.ErrorIs(t, bs.StartPreparedStream(ctx, b.ID, bridgeTestStream()), ErrBroadcastNotPending)

	_, err = bs.Stop(ctx, b.ID+1)
	require.ErrorIs(t, err, ErrBroadcastNotRunning)
	select {
	case <-logged:
	case <-time.After(3 * time.Second):
		t.Fatal("pipeline did not emit a log line")
	}
	view, err := bs.Active()
	require.NoError(t, err)
	require.NotNil(t, view)
	require.Equal(t, models.BroadcastLive, view.Broadcast.Status)
	require.Contains(t, view.Logs, "ffmpeg: ok")

	// Stop cancels pipeline; VK live closure is confirmed separately via Bridge.
	stopped, err := bs.Stop(ctx, b.ID)
	require.NoError(t, err)
	require.Equal(t, live.ID, stopped.ID)
	bs.Shutdown()
	require.Empty(t, bs.logs)

	done, err := st.BroadcastGet(live.ID)
	require.NoError(t, err)
	require.Equal(t, models.BroadcastEnded, done.Status)
	require.NotNil(t, done.EndedAt)
	require.False(t, done.VKClosed, "server cannot call stopStreaming itself — VK live closes via Bridge")

	require.NoError(t, bs.MarkVKClosed(done.ID))
	closed, err := st.BroadcastGet(live.ID)
	require.NoError(t, err)
	require.True(t, closed.VKClosed)
}

func TestBroadcastSourceEndedLeavesVKToClose(t *testing.T) {
	bs, _ := testBroadcastService(t)
	started := make(chan struct{})
	bs.runPipe = func(_ context.Context, _ restream.Params, _ func(string)) restream.Result {
		close(started)
		return restream.Result{Reason: restream.ReasonSourceEnded}
	}

	b, err := bs.Prepare(context.Background(), StartParams{Channel: "lofigirl", Title: "Auto", OwnerID: -70448593})
	require.NoError(t, err)
	require.NoError(t, bs.StartPreparedStream(context.Background(), b.ID, bridgeTestStream()))
	<-started
	bs.Shutdown()

	list, err := bs.History(10)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, models.BroadcastEnded, list[0].Status)
	require.False(t, list[0].VKClosed)
}

func TestBroadcastPipelineFailure(t *testing.T) {
	bs, _ := testBroadcastService(t)
	bs.runPipe = func(_ context.Context, _ restream.Params, _ func(string)) restream.Result {
		return restream.Result{Reason: restream.ReasonFailed, Err: errors.New("streamlink error")}
	}

	b, err := bs.Prepare(context.Background(), StartParams{Channel: "lofigirl", Title: "Fail", OwnerID: -70448593})
	require.NoError(t, err)
	require.NoError(t, bs.StartPreparedStream(context.Background(), b.ID, bridgeTestStream()))
	bs.Shutdown()

	list, _ := bs.History(10)
	require.Len(t, list, 1)
	require.Equal(t, models.BroadcastFailed, list[0].Status)
	require.Contains(t, list[0].Error, "streamlink error")
	require.False(t, list[0].VKClosed)
}

func TestBroadcastPendingCancelAndExpiry(t *testing.T) {
	bs, st := testBroadcastService(t)
	ctx := context.Background()

	b, err := bs.Prepare(ctx, StartParams{Channel: "lofigirl", Title: "Pending", OwnerID: -70448593})
	require.NoError(t, err)

	// Cancel pending before Bridge creates VK live.
	stopped, err := bs.Stop(ctx, b.ID)
	require.NoError(t, err)
	require.False(t, stopped.VKClosed, "Bridge may still be creating a live")
	require.ErrorIs(t, bs.StartPreparedStream(ctx, b.ID, bridgeTestStream()), ErrBroadcastNotPending, "cancelled broadcast cannot start")

	// Stale pending start expires automatically.
	old := time.Now().Add(-2 * pendingStartTTL).Unix()
	b2 := &models.Broadcast{Channel: "ch", Title: "Old", Status: models.BroadcastStarting, CreatedAt: old}
	require.NoError(t, st.BroadcastCreate(b2))
	act, err := bs.Active()
	require.NoError(t, err)
	require.Nil(t, act, "expired pending start must not stay active")
	got, err := st.BroadcastGet(b2.ID)
	require.NoError(t, err)
	require.Equal(t, models.BroadcastFailed, got.Status)
}

func TestBroadcastStartValidationAndRecover(t *testing.T) {
	bs, st := testBroadcastService(t)
	ctx := context.Background()

	_, err := bs.Prepare(ctx, StartParams{Channel: "bad name!", Title: "x", OwnerID: -1})
	require.ErrorIs(t, err, ErrInvalidChannel)
	_, err = bs.Prepare(ctx, StartParams{Channel: "lofigirl", Title: "  ", OwnerID: -1})
	require.ErrorIs(t, err, ErrInvalidTitle)
	_, err = bs.Prepare(ctx, StartParams{Channel: "lofigirl", Title: "x", OwnerID: 0})
	require.ErrorIs(t, err, ErrCommunityNotSelected)

	vid := int64(99)
	b := &models.Broadcast{Channel: "lofigirl", Title: "Crash", Status: models.BroadcastLive, VKVideoID: &vid, CreatedAt: time.Now().Unix()}
	require.NoError(t, st.BroadcastCreate(b))
	bs.Recover(ctx)
	got, err := st.BroadcastGet(b.ID)
	require.NoError(t, err)
	require.Equal(t, models.BroadcastFailed, got.Status)
	require.False(t, got.VKClosed, "unclosed VK live survives restart flag so user can close via Bridge")
}

func TestNormalizeChannel(t *testing.T) {
	ch, err := normalizeChannel("LofiGirl")
	require.NoError(t, err)
	require.Equal(t, "lofigirl", ch)
	ch, err = normalizeChannel("@lofigirl")
	require.NoError(t, err)
	require.Equal(t, "lofigirl", ch)
	ch, err = normalizeChannel("https://www.twitch.tv/LofiGirl/videos?x=1")
	require.NoError(t, err)
	require.Equal(t, "lofigirl", ch)
	_, err = normalizeChannel("a b")
	require.Error(t, err)
}

type failingFinishStore struct {
	store.Store
	fail bool
}

func (s *failingFinishStore) BroadcastFinish(id int64, status, message string, endedAt int64) error {
	if s.fail {
		return errors.New("temporary database failure")
	}
	return s.Store.BroadcastFinish(id, status, message, endedAt)
}

func TestRetryPipelineFinishPreservesVKClose(t *testing.T) {
	bs, st := testBroadcastService(t)
	db := &failingFinishStore{Store: st, fail: true}
	bs.db = db
	bs.runPipe = func(context.Context, restream.Params, func(string)) restream.Result {
		return restream.Result{Reason: restream.ReasonFailed, Err: errors.New("source error")}
	}
	params := StartParams{Channel: "channel", Title: "Test", OwnerID: -70448593}
	b, err := bs.Prepare(t.Context(), params)
	require.NoError(t, err)
	require.NoError(t, bs.StartPreparedStream(t.Context(), b.ID, bridgeTestStream()))
	bs.wg.Wait()
	require.NoError(t, bs.MarkVKClosed(b.ID))
	_, err = bs.Prepare(t.Context(), params)
	require.ErrorContains(t, err, "temporary database failure")

	db.fail = false
	active, err := bs.Active()
	require.NoError(t, err)
	require.Nil(t, active)
	got, err := st.BroadcastGet(b.ID)
	require.NoError(t, err)
	require.True(t, got.VKClosed)
	require.Equal(t, models.BroadcastFailed, got.Status)
	require.Contains(t, got.Error, "source error")
	require.NotNil(t, got.EndedAt)
	_, err = bs.Prepare(t.Context(), params)
	require.NoError(t, err)
}
