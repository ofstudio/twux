package config

import (
	"time"

	"github.com/ofstudio/twux/internal/store"
)

// Default returns default configuration
func Default() Config {
	return Config{

		// HTTP server default configuration
		HTTP: HTTP{
			Addr: ":8080",
		},

		// Database default configuration
		DB: DB{
			Version: store.SchemaVersion,
		},

		// Auth default configuration
		Auth: Auth{
			SessionTTL: 30 * 24 * time.Hour,
		},

		// VK default configuration
		VK: VK{
			MiniAppID:  54994709,
			Scope:      "video,wall",
			APIVersion: "5.131",
		},

		// Restream default configuration
		Restream: Restream{
			Quality:       "best",
			StreamlinkBin: "streamlink",
			FFmpegBin:     "ffmpeg",
			MaxRetries:    5,
			BackoffMin:    5 * time.Second,
			BackoffMax:    60 * time.Second,
		},
	}
}
