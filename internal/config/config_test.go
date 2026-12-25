package config

import (
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ofstudio/twux/internal/store"
)

func setRequiredEnv(t *testing.T) {
	t.Helper()
	t.Setenv("DB_FILEPATH", "/tmp/twux.db")
	t.Setenv("ALLOWED_VK_USERS", "10001,10002")
	t.Setenv("VK_MINIAPP_SECRET", "protected-key")
}

func TestEmptyDBFilepath(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("DB_FILEPATH", "")
	_, err := Load()
	require.ErrorContains(t, err, "DB_FILEPATH")
}

func TestLoadDefaults(t *testing.T) {
	setRequiredEnv(t)

	cfg, err := Load()
	require.NoError(t, err)

	require.Equal(t, ":8080", cfg.HTTP.Addr)
	require.Equal(t, "/tmp/twux.db", cfg.DB.Filepath)
	require.Equal(t, store.SchemaVersion, cfg.DB.Version)
	require.Equal(t, []int64{10001, 10002}, cfg.Auth.AllowedVKUsers)
	require.Equal(t, 30*24*time.Hour, cfg.Auth.SessionTTL)
	require.Equal(t, int64(54994709), cfg.VK.MiniAppID)
	require.Equal(t, "video,wall", cfg.VK.Scope)
	require.Equal(t, "5.131", cfg.VK.APIVersion)
	require.Equal(t, "protected-key", cfg.VK.MiniAppSecret)
	require.Empty(t, os.Getenv("VK_MINIAPP_SECRET"), "mini-app secret must be unset from process env after load")
}

func TestLoadOverrides(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("HTTP_ADDR", ":9999")
	t.Setenv("ALLOWED_VK_USERS", "6134998")

	cfg, err := Load()
	require.NoError(t, err)

	require.Equal(t, ":9999", cfg.HTTP.Addr)
	require.Equal(t, []int64{6134998}, cfg.Auth.AllowedVKUsers)
}

func TestLoadRequiredAuthAndSecret(t *testing.T) {
	t.Run("missing allowed list", func(t *testing.T) {
		t.Setenv("DB_FILEPATH", "/tmp/twux.db")
		t.Setenv("VK_MINIAPP_SECRET", "protected-key")
		t.Setenv("ALLOWED_VK_USERS", "")
		os.Unsetenv("ALLOWED_VK_USERS")
		_, err := Load()
		require.Error(t, err)
	})

	t.Run("empty allowed list", func(t *testing.T) {
		t.Setenv("DB_FILEPATH", "/tmp/twux.db")
		t.Setenv("VK_MINIAPP_SECRET", "protected-key")
		t.Setenv("ALLOWED_VK_USERS", "")
		_, err := Load()
		require.Error(t, err)
	})

	t.Run("non-positive vk id rejected", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("ALLOWED_VK_USERS", "10001,0")
		_, err := Load()
		require.Error(t, err)
	})

	t.Run("spaces in list rejected cleanly", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("ALLOWED_VK_USERS", "10001, 10002")
		_, err := Load()
		require.Error(t, err)
	})

	t.Run("missing miniapp secret", func(t *testing.T) {
		t.Setenv("DB_FILEPATH", "/tmp/twux.db")
		t.Setenv("ALLOWED_VK_USERS", "10001")
		os.Unsetenv("VK_MINIAPP_SECRET")
		_, err := Load()
		require.Error(t, err)
	})
}
