package config

import "log/slog"

func (h HTTP) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("addr", h.Addr),
	)
}

func (d DB) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("driver", "sqlite"),
		slog.String("file", d.Filepath),
		slog.Uint64("version", uint64(d.Version)),
	)
}

func (a Auth) LogValue() slog.Value {
	return slog.GroupValue(
		slog.Int("allowed_vk_users", len(a.AllowedVKUsers)),
		slog.Duration("session_ttl", a.SessionTTL),
	)
}

func (v VK) LogValue() slog.Value {
	return slog.GroupValue(
		slog.Int64("mini_app_id", v.MiniAppID),
		slog.String("scope", v.Scope),
		slog.String("api_version", v.APIVersion),
	)
}

func (r Restream) LogValue() slog.Value {
	return slog.GroupValue(
		slog.Any("twitch_channels", r.TwitchChannels),
		slog.String("quality", r.Quality),
		slog.String("streamlink_bin", r.StreamlinkBin),
		slog.String("ffmpeg_bin", r.FFmpegBin),
		slog.Int("max_retries", r.MaxRetries),
		slog.Duration("backoff_min", r.BackoffMin),
		slog.Duration("backoff_max", r.BackoffMax),
	)
}
