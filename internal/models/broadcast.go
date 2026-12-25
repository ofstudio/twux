package models

// Broadcast statuses.
const (
	BroadcastStarting = "starting"
	BroadcastLive     = "live"
	BroadcastStopping = "stopping"
	BroadcastEnded    = "ended"
	BroadcastFailed   = "failed"
)

// Broadcast is a Twitch to VK live restream session.
type Broadcast struct {
	ID          int64  `db:"id"`
	Channel     string `db:"channel"` // Twitch channel login
	Title       string `db:"title"`   // VK live title
	Description string `db:"description"`
	WallPost    int    `db:"wall_post"` // 1 if published on the community wall
	VKOwnerID   *int64 `db:"vk_owner_id"`
	VKVideoID   *int64 `db:"vk_video_id"`
	VKURL       string `db:"vk_url"`
	VKClosed    bool   `db:"vk_closed"` // VK live was confirmed closed via Bridge video.stopStreaming
	RTMPServer  string `db:"rtmp_server"`
	Status      string `db:"status"`
	Error       string `db:"error"`
	StartedAt   *int64 `db:"started_at"` // Unix seconds
	EndedAt     *int64 `db:"ended_at"`   // Unix seconds
	CreatedAt   int64  `db:"created_at"` // Unix seconds
}

// IsActive returns true if the broadcast is still running or transitioning.
func (b Broadcast) IsActive() bool {
	switch b.Status {
	case BroadcastStarting, BroadcastLive, BroadcastStopping:
		return true
	default:
		return false
	}
}
