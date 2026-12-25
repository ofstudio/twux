package services

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ofstudio/twux/internal/config"
	"github.com/ofstudio/twux/internal/models"
	"github.com/ofstudio/twux/internal/store"
	"github.com/ofstudio/twux/internal/vk"
)

const (
	testMiniAppID     = int64(54994709)
	testMiniAppSecret = "miniapp-secret"
)

func testVKService(t *testing.T) (*VKService, store.Store) {
	t.Helper()
	db, err := store.NewSQLite(filepath.Join(t.TempDir(), "test.db"), store.SchemaVersion)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	st := store.NewSQLiteStore(db)

	svc := NewVKService(config.VK{
		MiniAppID:     testMiniAppID,
		MiniAppSecret: testMiniAppSecret,
		Scope:         "video,wall",
		APIVersion:    "5.131",
	}, st)
	return svc, st
}

func newTestVKUser(t *testing.T, svc *VKService, st store.Store, vkUserID int64) models.User {
	t.Helper()
	u, err := st.UserUpsert(fmt.Sprintf("vk:%d", vkUserID))
	require.NoError(t, err)
	require.NoError(t, svc.EnsureAccount(context.Background(), u.ID, vkUserID))
	return u
}

func signedLaunchQuery(t *testing.T, vkUserID int64, startParam string) string {
	t.Helper()
	p := url.Values{
		"vk_app_id":  {strconv.FormatInt(testMiniAppID, 10)},
		"vk_user_id": {strconv.FormatInt(vkUserID, 10)},
		"vk_ts":      {strconv.FormatInt(time.Now().Unix(), 10)},
		"vk_ref":     {"test ref,1"},
	}
	if startParam != "" {
		p.Set("vk_start_param", startParam)
	}
	p.Set("sign", signLaunchParams(p, testMiniAppSecret))
	return p.Encode()
}

func signLaunchParams(p url.Values, secret string) string {
	keys := make([]string, 0, len(p))
	for k := range p {
		if strings.HasPrefix(k, "vk_") {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		val := strings.ReplaceAll(url.QueryEscape(p.Get(k)), "+", "%20")
		parts = append(parts, url.QueryEscape(k)+"="+val)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(strings.Join(parts, "&")))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func TestVKBridgeRefreshFlow(t *testing.T) {
	svc, st := testVKService(t)
	ctx := context.Background()
	u := newTestVKUser(t, svc, st, 111)

	job, err := svc.NewTicket(u.ID, JobRefresh, TicketOptions{})
	require.NoError(t, err)
	require.NotEmpty(t, job.Ticket)

	// In-place job ticket is passed in POST body, not in signed vk_start_param.
	q := signedLaunchQuery(t, 111, "unrelated_start_param")
	spec, err := svc.JobForBridge(u.ID, job.Ticket, q)
	require.NoError(t, err)
	require.Equal(t, JobRefresh, spec.Kind)
	require.Equal(t, JobPending, spec.State)

	// Invalid signature or foreign app_id is rejected.
	_, err = svc.JobForBridge(u.ID, job.Ticket, "vk_app_id=54994709&vk_user_id=111&sign=bad")
	require.ErrorIs(t, err, ErrInvalidLaunchSig)

	// Another user (even authenticated) cannot use someone else's ticket.
	u2 := newTestVKUser(t, svc, st, 222)
	_, err = svc.JobForBridge(u2.ID, job.Ticket, signedLaunchQuery(t, 222, ""))
	require.ErrorIs(t, err, ErrVKAccessDenied)
	_, err = svc.CompleteBridgeJob(u2.ID, BridgeCompleteInput{Ticket: job.Ticket, LaunchQuery: signedLaunchQuery(t, 222, ""), OK: true})
	require.ErrorIs(t, err, ErrVKAccessDenied)

	// Signed launch query from a different VK user than the account's VK ID is rejected.
	_, err = svc.JobForBridge(u.ID, job.Ticket, signedLaunchQuery(t, 222, ""))
	require.ErrorIs(t, err, ErrVKAccessDenied)

	// Preset valid OwnerID is preserved, stale one cleared.
	acc, err := st.VKAccountGet(u.ID)
	require.NoError(t, err)
	validOwner := int64(-10)
	acc.OwnerID = &validOwner
	require.NoError(t, st.VKAccountUpsert(acc))

	res, err := svc.CompleteBridgeJob(u.ID, BridgeCompleteInput{
		Ticket:      job.Ticket,
		LaunchQuery: q,
		OK:          true,
		Name:        "Test User",
		Groups:      []vk.Group{{ID: 20, Name: "Beta"}, {ID: 10, Name: "Alpha"}, {ID: -5, Name: "bad-id"}},
	})
	require.NoError(t, err)
	require.True(t, res.Done)

	acc, err = st.VKAccountGet(u.ID)
	require.NoError(t, err)
	require.Equal(t, int64(111), acc.VKUserID)
	require.Equal(t, "Test User", acc.Name)
	require.NotNil(t, acc.OwnerID)
	require.Equal(t, int64(-10), *acc.OwnerID)

	status, err := svc.Status(ctx, u.ID)
	require.NoError(t, err)
	require.Equal(t, "Test User", status.Name)

	groups, _, err := svc.AccountGroups(ctx, u.ID)
	require.NoError(t, err)
	require.Len(t, groups, 2)
	require.Equal(t, "Alpha", groups[0].Name)

	// Re-opening finished job returns state done without side effects.
	spec, err = svc.JobForBridge(u.ID, job.Ticket, q)
	require.NoError(t, err)
	require.Equal(t, JobDone, spec.State)

	// Refresh with stale OwnerID clears it.
	job2, err := svc.NewTicket(u.ID, JobRefresh, TicketOptions{})
	require.NoError(t, err)
	staleOwner := int64(-99)
	acc.OwnerID = &staleOwner
	require.NoError(t, st.VKAccountUpsert(acc))
	_, err = svc.CompleteBridgeJob(u.ID, BridgeCompleteInput{
		Ticket: job2.Ticket, LaunchQuery: signedLaunchQuery(t, 111, ""), OK: true,
		Groups: []vk.Group{{ID: 10, Name: "Alpha"}},
	})
	require.NoError(t, err)
	acc, err = st.VKAccountGet(u.ID)
	require.NoError(t, err)
	require.Nil(t, acc.OwnerID)
}

func TestVKBridgePerUserAccountsIsolated(t *testing.T) {
	svc, st := testVKService(t)
	ctx := context.Background()
	groups := []vk.Group{{ID: 10, Name: "A"}, {ID: 20, Name: "B"}}

	u1 := newTestVKUser(t, svc, st, 111)
	j1, err := svc.NewTicket(u1.ID, JobRefresh, TicketOptions{})
	require.NoError(t, err)
	_, err = svc.CompleteBridgeJob(u1.ID, BridgeCompleteInput{
		Ticket: j1.Ticket, LaunchQuery: signedLaunchQuery(t, 111, ""), OK: true, Name: "User1", Groups: groups,
	})
	require.NoError(t, err)

	u2 := newTestVKUser(t, svc, st, 222)
	j2, err := svc.NewTicket(u2.ID, JobRefresh, TicketOptions{})
	require.NoError(t, err)
	_, err = svc.CompleteBridgeJob(u2.ID, BridgeCompleteInput{
		Ticket: j2.Ticket, LaunchQuery: signedLaunchQuery(t, 222, ""), OK: true, Name: "User2",
		Groups: []vk.Group{{ID: 30, Name: "C"}},
	})
	require.NoError(t, err)

	g1, _, err := svc.AccountGroups(ctx, u1.ID)
	require.NoError(t, err)
	require.Len(t, g1, 2)
	g2, _, err := svc.AccountGroups(ctx, u2.ID)
	require.NoError(t, err)
	require.Len(t, g2, 1)
	require.Equal(t, int64(30), g2[0].ID)
}

func TestVKBridgeTicketExpiryAndSecret(t *testing.T) {
	svc, st := testVKService(t)
	u := newTestVKUser(t, svc, st, 111)

	svc.cfg.MiniAppSecret = ""
	_, err := svc.NewTicket(u.ID, JobRefresh, TicketOptions{})
	require.ErrorIs(t, err, ErrVKSecretMissing)

	svc.cfg.MiniAppSecret = testMiniAppSecret
	svc.ticketTTL = -time.Second
	job, err := svc.NewTicket(u.ID, JobRefresh, TicketOptions{})
	require.NoError(t, err)

	q := signedLaunchQuery(t, 111, "")
	_, err = svc.JobForBridge(u.ID, job.Ticket, q)
	require.ErrorIs(t, err, ErrBridgeTicketInvalid)
	_, err = svc.CompleteBridgeJob(u.ID, BridgeCompleteInput{Ticket: job.Ticket, LaunchQuery: q, OK: true})
	require.ErrorIs(t, err, ErrBridgeTicketInvalid)
}

func TestVKBridgeStartAndStopTicketLogic(t *testing.T) {
	svc, st := testVKService(t)
	u := newTestVKUser(t, svc, st, 10001)

	ownerID := int64(-70448593)
	b := &models.Broadcast{Channel: "lofigirl", Title: "Live", Status: models.BroadcastStarting, VKOwnerID: &ownerID, CreatedAt: time.Now().Unix()}
	require.NoError(t, st.BroadcastCreate(b))

	job, err := svc.NewTicket(u.ID, JobStart, TicketOptions{
		BroadcastID: b.ID, OwnerID: ownerID, Title: "My live", Description: "desc", WallPost: true,
	})
	require.NoError(t, err)
	q := signedLaunchQuery(t, 10001, "")

	spec, err := svc.JobForBridge(u.ID, job.Ticket, q)
	require.NoError(t, err)
	require.Equal(t, int64(70448593), spec.GroupID, "group_id sent to VK API must be positive")
	require.Equal(t, "My live", spec.Title)
	require.True(t, spec.WallPost)

	// Wrong community owner or non-RTMP URL rejected.
	_, err = svc.CompleteBridgeJob(u.ID, BridgeCompleteInput{
		Ticket: job.Ticket, LaunchQuery: q, OK: true,
		Stream: vk.Stream{OwnerID: -12345, VideoID: 1, Server: "rtmp://rtmp.example.com/in", Key: "k"},
	})
	require.ErrorIs(t, err, ErrInvalidStream)
	_, err = svc.CompleteBridgeJob(u.ID, BridgeCompleteInput{
		Ticket: job.Ticket, LaunchQuery: q, OK: true,
		Stream: vk.Stream{OwnerID: ownerID, VideoID: 1, Server: "http://rtmp.example.com/in", Key: "k"},
	})
	require.ErrorIs(t, err, ErrInvalidStream)

	// Valid completion returns RTMP parameters once; duplicate callback has Stream == nil.
	validIn := BridgeCompleteInput{
		Ticket: job.Ticket, LaunchQuery: q, OK: true,
		Stream: vk.Stream{OwnerID: ownerID, VideoID: 456239123, Server: "rtmp://ovsu.okcdn.ru/input/", Key: "secret-key"},
	}
	res, err := svc.CompleteBridgeJob(u.ID, validIn)
	require.NoError(t, err)
	require.True(t, res.Done)
	require.NotNil(t, res.Stream)
	require.Equal(t, "secret-key", res.Stream.Key)
	require.Equal(t, "https://vkvideo.ru/live-70448593_456239123", res.VKURL)

	res2, err := svc.CompleteBridgeJob(u.ID, validIn)
	require.NoError(t, err)
	require.True(t, res2.Done)
	require.Nil(t, res2.Stream, "duplicate bridge callback must never restart pipeline")

	// Client error on start marks ticket failed (not silently retried -> no duplicate VK lives).
	b2Owner := int64(-70448593)
	b2 := &models.Broadcast{Channel: "ch", Title: "L2", Status: models.BroadcastStarting, VKOwnerID: &b2Owner, CreatedAt: time.Now().Unix()}
	require.NoError(t, st.BroadcastCreate(b2))
	job2, err := svc.NewTicket(u.ID, JobStart, TicketOptions{BroadcastID: b2.ID, OwnerID: b2Owner})
	require.NoError(t, err)
	failRes, err := svc.CompleteBridgeJob(u.ID, BridgeCompleteInput{
		Ticket: job2.Ticket, LaunchQuery: q, OK: false, Error: "user denied",
	})
	require.NoError(t, err)
	require.False(t, failRes.Done)
	require.False(t, failRes.Retryable)

	// Stop job is retryable on VK error and confirms video_id on success.
	stopJob, err := svc.NewTicket(u.ID, JobStop, TicketOptions{OwnerID: ownerID, VideoID: 456239123, BroadcastID: b.ID})
	require.NoError(t, err)
	retryRes, err := svc.CompleteBridgeJob(u.ID, BridgeCompleteInput{Ticket: stopJob.Ticket, LaunchQuery: q, OK: false, Error: "stop live error"})
	require.NoError(t, err)
	require.True(t, retryRes.Retryable)

	specStop, err := svc.JobForBridge(u.ID, stopJob.Ticket, q)
	require.NoError(t, err)
	require.Equal(t, JobPending, specStop.State)

	okStop, err := svc.CompleteBridgeJob(u.ID, BridgeCompleteInput{
		Ticket: stopJob.Ticket, LaunchQuery: q, OK: true, Stream: vk.Stream{VideoID: 456239123},
	})
	require.NoError(t, err)
	require.True(t, okStop.Done)
	require.Equal(t, int64(456239123), okStop.VideoID)
}

func TestVKBridgeCancelledStartTriggersCleanup(t *testing.T) {
	svc, st := testVKService(t)
	u := newTestVKUser(t, svc, st, 10001)

	ownerID := int64(-70448593)
	b := &models.Broadcast{Channel: "lofigirl", Title: "Live", Status: models.BroadcastStarting, VKOwnerID: &ownerID, CreatedAt: time.Now().Unix()}
	require.NoError(t, st.BroadcastCreate(b))
	job, err := svc.NewTicket(u.ID, JobStart, TicketOptions{BroadcastID: b.ID, OwnerID: ownerID})
	require.NoError(t, err)
	q := signedLaunchQuery(t, 10001, "")

	now := time.Now().Unix()
	b.Status = models.BroadcastEnded
	b.EndedAt = &now
	require.NoError(t, st.BroadcastUpdate(b))

	_, err = svc.JobForBridge(u.ID, job.Ticket, q)
	require.ErrorIs(t, err, ErrStartCancelled)

	res, err := svc.CompleteBridgeJob(u.ID, BridgeCompleteInput{
		Ticket: job.Ticket, LaunchQuery: q, OK: true,
		Stream: vk.Stream{OwnerID: ownerID, VideoID: 777, Server: "rtmp://ovsu.okcdn.ru/input/", Key: "k"},
	})
	require.NoError(t, err)
	require.True(t, res.Cancelled)
	require.Equal(t, int64(70448593), res.GroupID)
	require.Equal(t, int64(777), res.VideoID)
}
