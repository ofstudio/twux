package services

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ofstudio/twux/internal/config"
	"github.com/ofstudio/twux/internal/models"
	"github.com/ofstudio/twux/internal/store"
	"github.com/ofstudio/twux/internal/vk"
)

func testAuth(t *testing.T) *AuthService {
	t.Helper()
	db, err := store.NewSQLite(filepath.Join(t.TempDir(), "test.db"), store.SchemaVersion)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return NewAuthService(config.Auth{
		AllowedVKUsers: []int64{10001, 20002},
		SessionTTL:     time.Hour,
	}, store.NewSQLiteStore(db))
}

func TestLoginVK(t *testing.T) {
	auth := testAuth(t)
	ctx := context.Background()

	_, _, _, err := auth.LoginVK(ctx, vk.LaunchInfo{VKUserID: 99999})
	require.ErrorIs(t, err, ErrVKUserNotAllowed)
	_, _, _, err = auth.LoginVK(ctx, vk.LaunchInfo{VKUserID: 0})
	require.ErrorIs(t, err, ErrVKUserNotAllowed)

	token, csrf, user, err := auth.LoginVK(ctx, vk.LaunchInfo{VKUserID: 10001})
	require.NoError(t, err)
	require.NotEmpty(t, token)
	require.NotEmpty(t, csrf)
	require.Equal(t, "vk:10001", user.Login)
	require.True(t, auth.UserAllowed(user))

	session, err := auth.VerifySession(ctx, token)
	require.NoError(t, err)
	require.Equal(t, csrf, session.CSRFToken)
	require.Equal(t, user.ID, session.UserID)

	// Second allowed VK user maps to a separate twux user.
	_, _, user2, err := auth.LoginVK(ctx, vk.LaunchInfo{VKUserID: 20002})
	require.NoError(t, err)
	require.NotEqual(t, user.ID, user2.ID)

	// Revoking from allowlist denies both new logins and existing user binding.
	delete(auth.allowed, 10001)
	require.False(t, auth.UserAllowed(user))
	_, _, _, err = auth.LoginVK(ctx, vk.LaunchInfo{VKUserID: 10001})
	require.ErrorIs(t, err, ErrVKUserNotAllowed)

	// Non-VK login is never allowed by UserAllowed.
	require.False(t, auth.UserAllowed(models.User{Login: "admin"}))
}

func TestVerifySessionInvalid(t *testing.T) {
	auth := testAuth(t)

	_, err := auth.VerifySession(context.Background(), "")
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = auth.VerifySession(context.Background(), "unknown-token")
	require.ErrorIs(t, err, store.ErrNotFound)
}
