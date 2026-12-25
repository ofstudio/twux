package config

import (
	"fmt"
	"time"

	"github.com/caarlos0/env/v11"
)

// Config is application configuration
type Config struct {
	HTTP
	DB
	Auth
	VK
	Restream
}

// HTTP is the web server configuration
type HTTP struct {
	Addr string `env:"HTTP_ADDR"` // Listen address
}

// DB is SQLite database configuration
type DB struct {
	Filepath string `env:"DB_FILEPATH,required"` // Path to database file
	Version  uint   // Required database schema version
}

// Auth is the VK launch authentication configuration
type Auth struct {
	AllowedVKUsers []int64       `env:"ALLOWED_VK_USERS,required,notEmpty"` // VK user IDs allowed to use the app
	SessionTTL     time.Duration // Session lifetime
}

// VK is the VKontakte mini-app integration configuration
type VK struct {
	MiniAppID     int64  `env:"VK_MINIAPP_ID"`                             // VK mini-app ID (Bridge app_id)
	MiniAppSecret string `env:"VK_MINIAPP_SECRET,required,notEmpty,unset"` // Protected key of the mini-app for launch params sign HMAC
	Scope         string `env:"VK_SCOPE"`                                  // Scope for VKWebAppGetAuthToken
	APIVersion    string `env:"VK_API_VERSION"`                            // API version for Bridge VKWebAppCallAPIMethod
}

// Restream is the restreaming pipeline configuration
type Restream struct {
	TwitchChannels []string      `env:"TWITCH_CHANNELS"`      // Predefined Twitch channels
	Quality        string        `env:"STREAM_QUALITY"`       // Streamlink quality selector
	StreamlinkBin  string        `env:"STREAMLINK_BIN"`       // Streamlink binary name or path
	FFmpegBin      string        `env:"FFMPEG_BIN"`           // FFmpeg binary name or path
	MaxRetries     int           `env:"RESTREAM_MAX_RETRIES"` // Max retries on pipeline failure
	BackoffMin     time.Duration `env:"RESTREAM_BACKOFF_MIN"` // Initial backoff between retries
	BackoffMax     time.Duration `env:"RESTREAM_BACKOFF_MAX"` // Maximum backoff between retries
}

// Load loads configuration from [Default] and environment variables
func Load() (Config, error) {
	c := Default()
	if err := env.Parse(&c); err != nil {
		return Config{}, fmt.Errorf("failed to parse environment variables: %w", err)
	}
	for _, id := range c.Auth.AllowedVKUsers {
		if id <= 0 {
			return Config{}, fmt.Errorf("ALLOWED_VK_USERS must contain positive VK user IDs")
		}
	}
	return c, nil
}
