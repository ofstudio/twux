package vk

import "fmt"

// Group is a VK community where the user is an administrator.
type Group struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// Stream is a VK live created via Bridge video.startStreaming on the client.
type Stream struct {
	Server    string `json:"rtmp_server"` // RTMP server URL (response.stream.url)
	Key       string `json:"rtmp_key"`    // RTMP stream key (response.stream.key)
	VideoID   int64  `json:"video_id"`
	OwnerID   int64  `json:"owner_id"` // negative for communities
	AccessKey string `json:"access_key,omitempty"`
	URL       string `json:"url"` // public URL of the live on VK
}

// PublicURL returns the public VK Video Live URL of a VK live.
func PublicURL(ownerID, videoID int64) string {
	return fmt.Sprintf("https://vkvideo.ru/live%d_%d", ownerID, videoID)
}
