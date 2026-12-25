package store

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ofstudio/twux/internal/models"
)

func TestBroadcastCreateAndGet(t *testing.T) {
	s := testStore(t)

	_, err := s.BroadcastGet(1)
	require.ErrorIs(t, err, ErrNotFound)

	ownerID := int64(-70448593)
	initial := models.Broadcast{
		Channel:     "channel",
		Title:       "Title",
		Description: "Description",
		WallPost:    1,
		VKOwnerID:   &ownerID,
		Status:      models.BroadcastStarting,
		CreatedAt:   100,
	}
	require.NoError(t, s.BroadcastCreate(&initial))
	require.Positive(t, initial.ID)

	got, err := s.BroadcastGet(initial.ID)
	require.NoError(t, err)
	require.Equal(t, initial, got)
	require.Empty(t, got.VKURL)
	require.False(t, got.VKClosed)
	require.NotNil(t, got.VKOwnerID)
	require.Equal(t, int64(-70448593), *got.VKOwnerID)
	require.Nil(t, got.VKVideoID)
	require.Nil(t, got.StartedAt)
	require.Nil(t, got.EndedAt)

	minimal := models.Broadcast{Channel: "other", Title: "Minimal", Status: models.BroadcastStarting}
	require.NoError(t, s.BroadcastCreate(&minimal))
	require.Greater(t, minimal.ID, initial.ID)

	got, err = s.BroadcastGet(minimal.ID)
	require.NoError(t, err)
	require.Zero(t, got.WallPost)
	require.Empty(t, got.Description)
	require.Empty(t, got.VKURL)
	require.False(t, got.VKClosed)
	require.Nil(t, got.VKOwnerID)
	require.Nil(t, got.VKVideoID)
	require.Nil(t, got.StartedAt)
	require.Nil(t, got.EndedAt)
}

func TestBroadcastUpdate(t *testing.T) {
	s := testStore(t)

	b := models.Broadcast{Channel: "channel", Title: "Original", Description: "Desc", WallPost: 1, Status: models.BroadcastStarting, CreatedAt: 10}
	require.NoError(t, s.BroadcastCreate(&b))

	ownerID := int64(-200)
	videoID := int64(789)
	startedAt := int64(20)
	b.VKOwnerID = &ownerID
	b.VKVideoID = &videoID
	b.VKURL = "https://vk.com/video-200_789"
	b.VKClosed = true
	b.RTMPServer = "rtmp://example.test/new"
	b.Status = models.BroadcastLive
	b.Error = "transient"
	b.StartedAt = &startedAt
	// Immutable fields are not part of BroadcastUpdate.
	b.Title = "Changed locally"
	b.Description = "Changed locally"
	b.WallPost = 0
	b.CreatedAt = 999
	require.NoError(t, s.BroadcastUpdate(&b))

	got, err := s.BroadcastGet(b.ID)
	require.NoError(t, err)
	require.Equal(t, "Original", got.Title)
	require.Equal(t, "Desc", got.Description)
	require.Equal(t, 1, got.WallPost)
	require.Equal(t, int64(10), got.CreatedAt)
	require.Equal(t, b.VKOwnerID, got.VKOwnerID)
	require.Equal(t, b.VKVideoID, got.VKVideoID)
	require.Equal(t, b.VKURL, got.VKURL)
	require.True(t, got.VKClosed)
	require.Equal(t, b.RTMPServer, got.RTMPServer)
	require.Equal(t, models.BroadcastLive, got.Status)
	require.Equal(t, b.Error, got.Error)
	require.Equal(t, b.StartedAt, got.StartedAt)

	endedAt := int64(40)
	b.VKOwnerID = nil
	b.VKVideoID = nil
	b.VKClosed = false
	b.Status = models.BroadcastFailed
	b.EndedAt = &endedAt
	require.NoError(t, s.BroadcastUpdate(&b))

	got, err = s.BroadcastGet(b.ID)
	require.NoError(t, err)
	require.Nil(t, got.VKOwnerID)
	require.Nil(t, got.VKVideoID)
	require.False(t, got.VKClosed)
	require.Equal(t, models.BroadcastFailed, got.Status)
	require.NotNil(t, got.EndedAt)
	require.Equal(t, endedAt, *got.EndedAt)
}

func TestBroadcastMarkVKClosed(t *testing.T) {
	s := testStore(t)

	b := models.Broadcast{Channel: "channel", Title: "Title", Status: models.BroadcastLive, VKClosed: false}
	require.NoError(t, s.BroadcastCreate(&b))
	require.NoError(t, s.BroadcastMarkVKClosed(b.ID))

	got, err := s.BroadcastGet(b.ID)
	require.NoError(t, err)
	require.True(t, got.VKClosed)
	require.Equal(t, models.BroadcastLive, got.Status)

	require.NoError(t, s.BroadcastMarkVKClosed(9999))
}

func TestBroadcastActive(t *testing.T) {
	s := testStore(t)

	_, err := s.BroadcastActive()
	require.ErrorIs(t, err, ErrNotFound)

	ended := models.Broadcast{Channel: "c", Title: "Ended", Status: models.BroadcastEnded}
	failed := models.Broadcast{Channel: "c", Title: "Failed", Status: models.BroadcastFailed}
	require.NoError(t, s.BroadcastCreate(&ended))
	require.NoError(t, s.BroadcastCreate(&failed))
	_, err = s.BroadcastActive()
	require.ErrorIs(t, err, ErrNotFound)

	starting := models.Broadcast{Channel: "c", Title: "Starting", Status: models.BroadcastStarting}
	live := models.Broadcast{Channel: "c", Title: "Live", Status: models.BroadcastLive}
	stopping := models.Broadcast{Channel: "c", Title: "Stopping", Status: models.BroadcastStopping}
	for _, b := range []*models.Broadcast{&starting, &live, &stopping} {
		require.NoError(t, s.BroadcastCreate(b))
	}

	got, err := s.BroadcastActive()
	require.NoError(t, err)
	require.Equal(t, stopping.ID, got.ID)

	stopping.Status = models.BroadcastEnded
	require.NoError(t, s.BroadcastUpdate(&stopping))
	got, err = s.BroadcastActive()
	require.NoError(t, err)
	require.Equal(t, live.ID, got.ID)

	live.Status = models.BroadcastEnded
	require.NoError(t, s.BroadcastUpdate(&live))
	got, err = s.BroadcastActive()
	require.NoError(t, err)
	require.Equal(t, starting.ID, got.ID)

	starting.Status = models.BroadcastFailed
	require.NoError(t, s.BroadcastUpdate(&starting))
	_, err = s.BroadcastActive()
	require.ErrorIs(t, err, ErrNotFound)
}

func TestBroadcastList(t *testing.T) {
	s := testStore(t)

	list, err := s.BroadcastList(10)
	require.NoError(t, err)
	require.Empty(t, list)

	var ids []int64
	for _, status := range []string{models.BroadcastEnded, models.BroadcastLive, models.BroadcastFailed, models.BroadcastStarting} {
		b := models.Broadcast{Channel: "c", Title: status, Status: status}
		require.NoError(t, s.BroadcastCreate(&b))
		ids = append(ids, b.ID)
	}

	list, err = s.BroadcastList(2)
	require.NoError(t, err)
	require.Len(t, list, 2)
	require.Equal(t, ids[3], list[0].ID)
	require.Equal(t, ids[2], list[1].ID)

	list, err = s.BroadcastList(100)
	require.NoError(t, err)
	require.Len(t, list, 4)
	for i, b := range list {
		require.Equal(t, ids[len(ids)-1-i], b.ID)
	}

	list, err = s.BroadcastList(0)
	require.NoError(t, err)
	require.Empty(t, list)
}

func TestBroadcastRecentChannels(t *testing.T) {
	s := testStore(t)

	channels, err := s.BroadcastRecentChannels(5)
	require.NoError(t, err)
	require.Empty(t, channels)

	for _, ch := range []string{"alpha", "beta", "gamma", "alpha", "delta", "beta", "epsilon", ""} {
		b := models.Broadcast{Channel: ch, Title: ch, Status: models.BroadcastEnded}
		require.NoError(t, s.BroadcastCreate(&b))
	}

	channels, err = s.BroadcastRecentChannels(5)
	require.NoError(t, err)
	require.Equal(t, []string{"epsilon", "beta", "delta", "alpha", "gamma"}, channels)

	channels, err = s.BroadcastRecentChannels(2)
	require.NoError(t, err)
	require.Equal(t, []string{"epsilon", "beta"}, channels)
}
