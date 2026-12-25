package store

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/ofstudio/twux/internal/models"
)

// BroadcastCreate inserts a new broadcast and sets its ID.
func (s *SQLiteStore) BroadcastCreate(b *models.Broadcast) error {
	res, err := s.db.Exec(
		`INSERT INTO broadcasts (channel, title, description, wall_post, vk_owner_id, status, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		b.Channel, b.Title, b.Description, b.WallPost, b.VKOwnerID, b.Status, b.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("failed to create broadcast: %w", err)
	}
	b.ID, err = res.LastInsertId()
	if err != nil {
		return fmt.Errorf("failed to get broadcast ID: %w", err)
	}
	return nil
}

// BroadcastUpdate updates the mutable fields of a broadcast by ID.
func (s *SQLiteStore) BroadcastUpdate(b *models.Broadcast) error {
	_, err := s.db.Exec(
		`UPDATE broadcasts SET
		    vk_owner_id = ?, vk_video_id = ?, vk_url = ?, vk_closed = ?, rtmp_server = ?,
		    status = ?, error = ?, started_at = ?, ended_at = ?
		 WHERE id = ?`,
		b.VKOwnerID, b.VKVideoID, b.VKURL, b.VKClosed, b.RTMPServer,
		b.Status, b.Error, b.StartedAt, b.EndedAt, b.ID,
	)
	if err != nil {
		return fmt.Errorf("failed to update broadcast: %w", err)
	}
	return nil
}

// BroadcastFinish preserves concurrent VK closure confirmations.
func (s *SQLiteStore) BroadcastFinish(id int64, status, message string, endedAt int64) error {
	_, err := s.db.Exec(`UPDATE broadcasts SET status = ?, error = ?, ended_at = ? WHERE id = ?`,
		status, message, endedAt, id)
	return err
}

// BroadcastMarkVKClosed marks a broadcast's VK live as closed via Bridge.
func (s *SQLiteStore) BroadcastMarkVKClosed(id int64) error {
	if _, err := s.db.Exec(`UPDATE broadcasts SET vk_closed = 1 WHERE id = ?`, id); err != nil {
		return fmt.Errorf("failed to mark vk live closed: %w", err)
	}
	return nil
}

// BroadcastGet returns a broadcast by ID.
func (s *SQLiteStore) BroadcastGet(id int64) (models.Broadcast, error) {
	var b models.Broadcast
	if err := s.db.Get(&b, `SELECT * FROM broadcasts WHERE id = ?`, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return models.Broadcast{}, ErrNotFound
		}
		return models.Broadcast{}, fmt.Errorf("failed to get broadcast: %w", err)
	}
	return b, nil
}

// BroadcastActive returns the currently active broadcast, or ErrNotFound.
func (s *SQLiteStore) BroadcastActive() (models.Broadcast, error) {
	var b models.Broadcast
	err := s.db.Get(
		&b,
		`SELECT * FROM broadcasts WHERE status IN (?, ?, ?) ORDER BY id DESC LIMIT 1`,
		models.BroadcastStarting, models.BroadcastLive, models.BroadcastStopping,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return models.Broadcast{}, ErrNotFound
		}
		return models.Broadcast{}, fmt.Errorf("failed to get active broadcast: %w", err)
	}
	return b, nil
}

// BroadcastList returns the most recent broadcasts, newest first.
func (s *SQLiteStore) BroadcastList(limit int) ([]models.Broadcast, error) {
	var list []models.Broadcast
	if err := s.db.Select(
		&list,
		`SELECT * FROM broadcasts ORDER BY id DESC LIMIT ?`,
		limit,
	); err != nil {
		return nil, fmt.Errorf("failed to list broadcasts: %w", err)
	}
	return list, nil
}

// BroadcastRecentChannels returns distinct channel names ordered by most recent broadcast, newest first.
func (s *SQLiteStore) BroadcastRecentChannels(limit int) ([]string, error) {
	var channels []string
	if err := s.db.Select(
		&channels,
		`SELECT channel FROM broadcasts
		 WHERE channel <> ''
		 GROUP BY channel
		 ORDER BY MAX(id) DESC
		 LIMIT ?`,
		limit,
	); err != nil {
		return nil, fmt.Errorf("failed to list recent channels: %w", err)
	}
	return channels, nil
}
