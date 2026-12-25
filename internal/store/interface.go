package store

import "github.com/ofstudio/twux/internal/models"

// Store is the application data storage interface.
type Store interface {
	// UserUpsert creates a user or updates the existing one with the given login.
	UserUpsert(login string) (models.User, error)
	// UserGet returns the user by ID.
	UserGet(id int64) (models.User, error)

	// SessionCreate creates a new session.
	SessionCreate(session models.Session) error
	// SessionGet returns a valid (not expired) session by token hash.
	SessionGet(tokenHash string) (models.Session, error)
	// SessionDeleteExpired deletes all expired sessions.
	SessionDeleteExpired() error

	// VKAccountGet returns the connected VK account of the user.
	VKAccountGet(userID int64) (models.VKAccount, error)
	// VKAccountUpsert creates or updates the connected VK account of the user.
	VKAccountUpsert(account models.VKAccount) error

	// BroadcastCreate inserts a new broadcast and sets its ID.
	BroadcastCreate(b *models.Broadcast) error
	// BroadcastUpdate updates the mutable fields of a broadcast by ID.
	BroadcastUpdate(b *models.Broadcast) error
	// BroadcastFinish saves the pipeline outcome without changing VK state.
	BroadcastFinish(id int64, status, message string, endedAt int64) error
	// BroadcastMarkVKClosed marks a broadcast's VK live as closed via Bridge.
	BroadcastMarkVKClosed(id int64) error
	// BroadcastGet returns a broadcast by ID.
	BroadcastGet(id int64) (models.Broadcast, error)
	// BroadcastActive returns the currently active broadcast, or ErrNotFound.
	BroadcastActive() (models.Broadcast, error)
	// BroadcastList returns the most recent broadcasts, newest first.
	BroadcastList(limit int) ([]models.Broadcast, error)
	// BroadcastRecentChannels returns distinct channel names ordered by most recent use, newest first.
	BroadcastRecentChannels(limit int) ([]string, error)

	// Close closes the underlying database connection.
	Close() error
}
