package web

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ofstudio/twux/internal/config"
	"github.com/ofstudio/twux/internal/models"
	"github.com/ofstudio/twux/internal/services"
	"github.com/ofstudio/twux/internal/store"
)

const (
	webTestAppID      = int64(54994709)
	webTestSecret     = "web-bridge-secret"
	webTestAllowedID  = int64(10001)
	webTestAllowedID2 = int64(10002)
)

type testEnv struct {
	ts  *httptest.Server
	st  store.Store
	srv *Server
}

func testServer(t *testing.T) *testEnv {
	t.Helper()
	db, err := store.NewSQLite(t.TempDir()+"/test.db", store.SchemaVersion)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	st := store.NewSQLiteStore(db)

	auth := services.NewAuthService(config.Auth{
		AllowedVKUsers: []int64{webTestAllowedID, webTestAllowedID2},
		SessionTTL:     time.Hour,
	}, st)
	broadcasts := services.NewBroadcastService(config.Restream{
		StreamlinkBin: "twux-test-nonexistent-sl",
		FFmpegBin:     "twux-test-nonexistent-ff",
		MaxRetries:    0,
	}, st)
	t.Cleanup(broadcasts.Shutdown)
	vkService := services.NewVKService(config.VK{
		MiniAppID:     webTestAppID,
		MiniAppSecret: webTestSecret,
		Scope:         "video,wall",
		APIVersion:    "5.131",
	}, st, broadcasts)
	srv := NewServer(config.HTTP{Addr: ":0"}, auth, vkService, broadcasts)
	ts := httptest.NewServer(srv.http.Handler)
	t.Cleanup(ts.Close)
	return &testEnv{ts: ts, st: st, srv: srv}
}

type pageSession struct {
	token       string
	csrf        string
	launchQuery string
	html        string
}

func openAppPage(t *testing.T, tsURL string, vkUserID int64) pageSession {
	t.Helper()
	q := signedBridgeQuery(webTestAppID, webTestSecret, vkUserID, "")
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Get(tsURL + "/?" + q)
	require.NoError(t, err)
	body := readBody(t, resp)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	return pageSession{
		token:       extractAttr(t, body, `data-token="`),
		csrf:        extractAttr(t, body, `data-csrf="`),
		launchQuery: q,
		html:        body,
	}
}

func extractAttr(t *testing.T, body, marker string) string {
	t.Helper()
	idx := strings.Index(body, marker)
	require.GreaterOrEqual(t, idx, 0, "attribute marker %s must exist", marker)
	rest := body[idx+len(marker):]
	end := strings.Index(rest, `"`)
	require.Greater(t, end, 0)
	return rest[:end]
}

func readBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return string(data)
}

func doAPI(t *testing.T, method, url, bearer, csrf, contentType string, payload any) (*http.Response, map[string]any, string) {
	t.Helper()
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		require.NoError(t, err)
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, url, body)
	require.NoError(t, err)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	require.NoError(t, err)
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	_ = resp.Body.Close()
	var m map[string]any
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &m)
	}
	return resp, m, string(raw)
}

func TestVKLaunchAuthAndNeutralStub(t *testing.T) {
	env := testServer(t)
	client := &http.Client{Timeout: 5 * time.Second}

	t.Run("allowed user gets app and no stub", func(t *testing.T) {
		q := signedBridgeQuery(webTestAppID, webTestSecret, webTestAllowedID, "")
		resp, err := client.Get(env.ts.URL + "/?" + q)
		require.NoError(t, err)
		html := readBody(t, resp)
		require.Equal(t, http.StatusOK, resp.StatusCode)
		require.Contains(t, html, `id="app"`)
		require.NotContains(t, html, `id="stub"`)
		require.NotContains(t, html, "🤖")
		require.NotContains(t, html, "/login")
		require.Contains(t, resp.Header.Get("Content-Security-Policy"), "frame-ancestors https://vk.ru")
		require.Contains(t, resp.Header.Get("Content-Security-Policy"), "script-src 'self'")
		require.Equal(t, "no-referrer", resp.Header.Get("Referrer-Policy"))
		require.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
	})

	t.Run("login requires a fresh signed timestamp", func(t *testing.T) {
		for _, ts := range []string{"", "bad", "1", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)} {
			q := signedQueryAt(webTestAppID, webTestSecret, webTestAllowedID, "", ts)
			resp, err := client.Get(env.ts.URL + "/?" + q)
			require.NoError(t, err)
			require.Contains(t, readBody(t, resp), `id="stub"`)
		}
	})

	t.Run("second allowed user gets app", func(t *testing.T) {
		ps := openAppPage(t, env.ts.URL, webTestAllowedID2)
		require.Contains(t, ps.html, `id="app"`)
	})

	t.Run("foreign vk user with valid sign gets only robot stub", func(t *testing.T) {
		q := signedBridgeQuery(webTestAppID, webTestSecret, 999999, "")
		resp, err := client.Get(env.ts.URL + "/?" + q)
		require.NoError(t, err)
		html := readBody(t, resp)
		require.Equal(t, http.StatusOK, resp.StatusCode)
		require.Contains(t, html, "🤖")
		require.Contains(t, html, `id="stub"`)
		require.NotContains(t, html, `id="app"`)
		require.NotContains(t, html, "data-token=")
		require.Contains(t, html, "vk-bridge.js")
	})

	t.Run("tampered or missing signature gets stub", func(t *testing.T) {
		valid := signedBridgeQuery(webTestAppID, webTestSecret, webTestAllowedID, "")
		tampered := strings.Replace(valid, "vk_user_id="+strconv.FormatInt(webTestAllowedID, 10), "vk_user_id=999999", 1)
		require.NotEqual(t, valid, tampered)
		for _, suffix := range []string{"", "?sign=bad", "?" + tampered} {
			resp, err := client.Get(env.ts.URL + "/" + suffix)
			require.NoError(t, err)
			html := readBody(t, resp)
			require.Contains(t, html, "🤖")
			require.NotContains(t, html, `id="app"`)
		}
	})
}

func TestAPIAuthCSRFAndAllowlistRevocation(t *testing.T) {
	env := testServer(t)
	ps := openAppPage(t, env.ts.URL, webTestAllowedID)

	// No Bearer token -> 401.
	r, _, _ := doAPI(t, "GET", env.ts.URL+"/api/state", "", "", "", nil)
	require.Equal(t, http.StatusUnauthorized, r.StatusCode)

	// Valid token without CSRF header -> 403 on POST.
	r, _, _ = doAPI(t, "POST", env.ts.URL+"/api/groups/refresh", ps.token, "", "application/json", map[string]any{})
	require.Equal(t, http.StatusForbidden, r.StatusCode)

	// Valid token + CSRF -> 200.
	r, body, _ := doAPI(t, "POST", env.ts.URL+"/api/groups/refresh", ps.token, ps.csrf, "application/json", map[string]any{})
	require.Equal(t, http.StatusOK, r.StatusCode)
	require.NotEmpty(t, body["ticket"])

	// Wrong CSRF -> 403.
	r, _, _ = doAPI(t, "POST", env.ts.URL+"/api/groups/refresh", ps.token, "wrong", "application/json", map[string]any{})
	require.Equal(t, http.StatusForbidden, r.StatusCode)

	// Content-Type must be application/json on Bridge endpoints (CSRF defense).
	r, _, _ = doAPI(t, "POST", env.ts.URL+"/api/vk/bridge/job", ps.token, ps.csrf, "application/x-www-form-urlencoded", nil)
	require.Equal(t, http.StatusUnsupportedMediaType, r.StatusCode)

	// Simulate app restart with ALLOWED_VK_USERS changed in env: old DB session is rejected.
	newAuth := services.NewAuthService(config.Auth{
		AllowedVKUsers: []int64{webTestAllowedID2},
		SessionTTL:     time.Hour,
	}, env.st)
	env.srv.auth = newAuth
	r, _, _ = doAPI(t, "GET", env.ts.URL+"/api/state", ps.token, "", "", nil)
	require.Equal(t, http.StatusForbidden, r.StatusCode)
}

func TestLegacyAuthAndBridgePagesRemoved(t *testing.T) {
	env := testServer(t)
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}

	for _, tc := range []struct{ method, path string }{
		{"GET", "/login"},
		{"POST", "/login"},
		{"GET", "/settings"},
		{"POST", "/logout"},
		{"GET", "/bridge"},
		{"GET", "/settings/vk/connect"},
		{"POST", "/broadcast/start"},
		{"POST", "/settings/vk/refresh"},
	} {
		req, err := http.NewRequest(tc.method, env.ts.URL+tc.path, nil)
		require.NoError(t, err)
		resp, err := client.Do(req)
		require.NoError(t, err)
		require.Equal(t, http.StatusNotFound, resp.StatusCode, tc.path)
		_ = resp.Body.Close()
	}

	for _, p := range []string{"/static/vk-bridge.js", "/static/app.js"} {
		resp, err := client.Get(env.ts.URL + p)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.StatusCode)
		require.Contains(t, resp.Header.Get("Content-Type"), "application/javascript")
		_ = resp.Body.Close()
	}

	resp, err := client.Get(env.ts.URL + "/static/icon.svg")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Contains(t, resp.Header.Get("Content-Type"), "image/svg+xml")
	_ = resp.Body.Close()
}

func TestInPlaceBridgeFlowOverHTTP(t *testing.T) {
	env := testServer(t)
	ps := openAppPage(t, env.ts.URL, webTestAllowedID)

	// 1. Refresh groups in place with page launch query (no ticket inside URL).
	r, body, _ := doAPI(t, "POST", env.ts.URL+"/api/groups/refresh", ps.token, ps.csrf, "application/json", map[string]any{})
	require.Equal(t, http.StatusOK, r.StatusCode)
	refreshTicket := body["ticket"].(string)

	r, spec, _ := doAPI(t, "POST", env.ts.URL+"/api/vk/bridge/job", ps.token, ps.csrf, "application/json", map[string]any{
		"ticket": refreshTicket, "launch_query": signedQueryAt(webTestAppID, webTestSecret, webTestAllowedID, "", "1"),
	})
	require.Equal(t, http.StatusOK, r.StatusCode)
	require.Equal(t, "refresh", spec["kind"])

	r, comp, _ := doAPI(t, "POST", env.ts.URL+"/api/vk/bridge/complete", ps.token, ps.csrf, "application/json", map[string]any{
		"ticket": refreshTicket, "launch_query": ps.launchQuery, "ok": true, "name": "Test User",
		"groups": []map[string]any{{"id": 70448593, "name": "Тест-сообщество"}},
	})
	require.Equal(t, http.StatusOK, r.StatusCode)
	require.Equal(t, true, comp["done"])

	// Another allowed user cannot fetch or complete this ticket.
	psOther := openAppPage(t, env.ts.URL, webTestAllowedID2)
	r, _, _ = doAPI(t, "POST", env.ts.URL+"/api/vk/bridge/job", psOther.token, psOther.csrf, "application/json", map[string]any{
		"ticket": refreshTicket, "launch_query": psOther.launchQuery,
	})
	require.Equal(t, http.StatusForbidden, r.StatusCode)

	// State reflects cached groups and user info.
	r, _, stateRaw := doAPI(t, "GET", env.ts.URL+"/api/state", ps.token, "", "", nil)
	require.Equal(t, http.StatusOK, r.StatusCode)
	require.Contains(t, stateRaw, "Тест-сообщество")
	require.Contains(t, stateRaw, `"vk_user_id":10001`)

	// Group outside user's admin list cannot be started.
	r, _, _ = doAPI(t, "POST", env.ts.URL+"/api/broadcast/start", ps.token, ps.csrf, "application/json", map[string]any{
		"channel": "lofigirl", "title": "Эфир", "group_id": 12345,
	})
	require.Equal(t, http.StatusBadRequest, r.StatusCode)

	// 2. Start broadcast -> in-place Bridge start -> pipeline params stored.
	r, startBody, _ := doAPI(t, "POST", env.ts.URL+"/api/broadcast/start", ps.token, ps.csrf, "application/json", map[string]any{
		"channel": "lofigirl", "title": "Мой эфир", "owner_id": -999, "group_id": 70448593, "wall_post": true,
	})
	require.Equal(t, http.StatusOK, r.StatusCode)
	startTicket := startBody["ticket"].(string)
	broadcastID := int64(startBody["broadcast_id"].(float64))

	r, _, _ = doAPI(t, "POST", env.ts.URL+"/api/broadcast/stop", ps.token, ps.csrf, "application/json", map[string]any{})
	require.Equal(t, http.StatusBadRequest, r.StatusCode)
	r, stale, _ := doAPI(t, "POST", env.ts.URL+"/api/broadcast/stop", psOther.token, psOther.csrf, "application/json", map[string]any{"broadcast_id": broadcastID + 1})
	require.Equal(t, http.StatusOK, r.StatusCode)
	require.NotContains(t, stale, "ticket")

	pending, err := env.st.BroadcastGet(broadcastID)
	require.NoError(t, err)
	require.Equal(t, models.BroadcastStarting, pending.Status)
	require.NotNil(t, pending.VKOwnerID, "selected owner_id must be persisted at BroadcastCreate")
	require.Equal(t, int64(-70448593), *pending.VKOwnerID)

	r, startSpec, _ := doAPI(t, "POST", env.ts.URL+"/api/vk/bridge/job", ps.token, ps.csrf, "application/json", map[string]any{
		"ticket": startTicket, "launch_query": ps.launchQuery,
	})
	require.Equal(t, http.StatusOK, r.StatusCode)
	require.Equal(t, "start", startSpec["kind"])
	require.Equal(t, float64(70448593), startSpec["group_id"])

	r, startDone, _ := doAPI(t, "POST", env.ts.URL+"/api/vk/bridge/complete", ps.token, ps.csrf, "application/json", map[string]any{
		"ticket": startTicket, "launch_query": ps.launchQuery, "ok": true,
		"stream": map[string]any{
			"owner_id": -70448593, "video_id": 456239111,
			"rtmp_server": "rtmp://ovsu.okcdn.ru/input/", "rtmp_key": "rtmp-secret-key",
		},
	})
	require.Equal(t, http.StatusOK, r.StatusCode)
	require.Equal(t, true, startDone["done"])

	found, err := env.st.BroadcastGet(broadcastID)
	require.NoError(t, err)
	require.NotNil(t, found.VKVideoID)
	require.Equal(t, int64(456239111), *found.VKVideoID)
	require.Equal(t, int64(-70448593), *found.VKOwnerID)

	// Duplicate completion callback is idempotent.
	r, dupDone, _ := doAPI(t, "POST", env.ts.URL+"/api/vk/bridge/complete", ps.token, ps.csrf, "application/json", map[string]any{
		"ticket": startTicket, "launch_query": ps.launchQuery, "ok": true,
		"stream": map[string]any{
			"owner_id": -70448593, "video_id": 456239111,
			"rtmp_server": "rtmp://ovsu.okcdn.ru/input/", "rtmp_key": "rtmp-secret-key",
		},
	})
	require.Equal(t, http.StatusOK, r.StatusCode)
	require.Equal(t, true, dupDone["done"])

	// 3. Close VK live via stop ticket in place.
	r, closeBody, _ := doAPI(t, "POST", env.ts.URL+"/api/broadcast/vk-close", ps.token, ps.csrf, "application/json", map[string]any{
		"broadcast_id": broadcastID,
	})
	require.Equal(t, http.StatusOK, r.StatusCode)
	stopTicket := closeBody["ticket"].(string)

	r, stopSpec, _ := doAPI(t, "POST", env.ts.URL+"/api/vk/bridge/job", ps.token, ps.csrf, "application/json", map[string]any{
		"ticket": stopTicket, "launch_query": ps.launchQuery,
	})
	require.Equal(t, http.StatusOK, r.StatusCode)
	require.Equal(t, "stop", stopSpec["kind"])
	require.Equal(t, float64(456239111), stopSpec["video_id"])

	r, stopDone, _ := doAPI(t, "POST", env.ts.URL+"/api/vk/bridge/complete", ps.token, ps.csrf, "application/json", map[string]any{
		"ticket": stopTicket, "launch_query": ps.launchQuery, "ok": true, "stream": map[string]any{"video_id": 456239111},
	})
	require.Equal(t, http.StatusOK, r.StatusCode)
	require.Equal(t, true, stopDone["done"])

	closedRow, err := env.st.BroadcastGet(broadcastID)
	require.NoError(t, err)
	require.True(t, closedRow.VKClosed)

	// Second vk-close is a no-op (no ticket).
	r, againClose, _ := doAPI(t, "POST", env.ts.URL+"/api/broadcast/vk-close", ps.token, ps.csrf, "application/json", map[string]any{
		"broadcast_id": broadcastID,
	})
	require.Equal(t, http.StatusOK, r.StatusCode)
	_, hasTicket := againClose["ticket"]
	require.False(t, hasTicket)
}

func TestDashboardChannelSuggestions(t *testing.T) {
	env := testServer(t)

	empty := openAppPage(t, env.ts.URL, webTestAllowedID)
	require.Contains(t, empty.html, `id="channel-toggle" class="combo-toggle" hidden`)
	require.Contains(t, empty.html, `id="channel-list"`)

	for _, ch := range []string{"c1", "c2", "c3", "c1", "c4", "c5", "c6"} {
		require.NoError(t, env.st.BroadcastCreate(&models.Broadcast{
			Channel: ch, Title: ch, Status: models.BroadcastEnded,
		}))
	}

	resp, state, _ := doAPI(t, "GET", env.ts.URL+"/api/state", empty.token, "", "", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, []any{"c6", "c5", "c4", "c1", "c3"}, state["channels"])

	ps := openAppPage(t, env.ts.URL, webTestAllowedID)
	require.NotContains(t, ps.html, `<datalist`)
	require.Contains(t, ps.html, `id="channel-toggle"`)
	require.Contains(t, ps.html, `type="button" class="combo-option"`)

	start := strings.Index(ps.html, `<div id="channel-list"`)
	require.GreaterOrEqual(t, start, 0)
	end := strings.Index(ps.html[start:], `</div>`)
	require.Greater(t, end, 0)
	list := ps.html[start : start+end]

	lastPos := -1
	for _, want := range []string{`data-value="c6"`, `data-value="c5"`, `data-value="c4"`, `data-value="c1"`, `data-value="c3"`} {
		pos := strings.Index(list, want)
		require.Greater(t, pos, lastPos, "option %s must appear in most-recent-first order", want)
		lastPos = pos
	}
	require.NotContains(t, list, `data-value="c2"`)
}

func TestToBroadcastJSONLiveURL(t *testing.T) {
	ownerID := int64(-223540376)
	videoID := int64(456239205)

	got := toBroadcastJSON(models.Broadcast{
		VKOwnerID: &ownerID, VKVideoID: &videoID,
		VKURL: "https://vk.ru/video-223540376_456239205",
	})
	require.Equal(t, "https://vkvideo.ru/live-223540376_456239205", got.VKURL)

	got = toBroadcastJSON(models.Broadcast{})
	require.Empty(t, got.VKURL)
}

func signedBridgeQuery(appID int64, secret string, vkUserID int64, startParam string) string {
	return signedQueryAt(appID, secret, vkUserID, startParam, strconv.FormatInt(time.Now().Unix(), 10))
}

func signedQueryAt(appID int64, secret string, vkUserID int64, startParam, ts string) string {
	p := url.Values{
		"vk_app_id":  {strconv.FormatInt(appID, 10)},
		"vk_user_id": {strconv.FormatInt(vkUserID, 10)},
	}
	if ts != "" {
		p.Set("vk_ts", ts)
	}
	if startParam != "" {
		p.Set("vk_start_param", startParam)
	}
	keys := make([]string, 0, len(p))
	for k := range p {
		if strings.HasPrefix(k, "vk_") {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+strings.ReplaceAll(url.QueryEscape(p.Get(k)), "+", "%20"))
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(strings.Join(parts, "&")))
	p.Set("sign", base64.RawURLEncoding.EncodeToString(mac.Sum(nil)))
	return p.Encode()
}
