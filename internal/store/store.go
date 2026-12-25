package store

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/jmoiron/sqlx"

	"github.com/ofstudio/twux/internal/models"
)

// SQLiteStore is a SQLite implementation of the [Store] interface.
type SQLiteStore struct {
	db *sqlx.DB
}

var _ Store = (*SQLiteStore)(nil)

// NewSQLiteStore creates a new SQLite store.
func NewSQLiteStore(db *sqlx.DB) *SQLiteStore {
	return &SQLiteStore{db: db}
}

// Close closes the underlying database connection.
func (s *SQLiteStore) Close() error {
	return s.db.Close()
}

// UserUpsert creates a user or returns the existing one with the given login.
func (s *SQLiteStore) UserUpsert(login string) (models.User, error) {
	var user models.User
	err := s.db.Get(&user, `SELECT * FROM users WHERE login = ?`, login)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		res, err := s.db.Exec(`INSERT INTO users (login) VALUES (?)`, login)
		if err != nil {
			return models.User{}, fmt.Errorf("failed to create user: %w", err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			return models.User{}, fmt.Errorf("failed to get user ID: %w", err)
		}
		return s.UserGet(id)
	case err != nil:
		return models.User{}, fmt.Errorf("failed to get user: %w", err)
	default:
		return user, nil
	}
}

// UserGet returns the user by ID.
func (s *SQLiteStore) UserGet(id int64) (models.User, error) {
	var user models.User
	if err := s.db.Get(&user, `SELECT * FROM users WHERE id = ?`, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return models.User{}, ErrNotFound
		}
		return models.User{}, fmt.Errorf("failed to get user: %w", err)
	}
	return user, nil
}

// SessionCreate creates a new session.
func (s *SQLiteStore) SessionCreate(session models.Session) error {
	_, err := s.db.Exec(
		`INSERT INTO sessions (token_hash, user_id, csrf_token, created_at, expires_at)
		 VALUES (?, ?, ?, ?, ?)`,
		session.TokenHash, session.UserID, session.CSRFToken, session.CreatedAt, session.ExpiresAt,
	)
	if err != nil {
		return fmt.Errorf("failed to create session: %w", err)
	}
	return nil
}

// SessionGet returns a valid (not expired) session by token hash.
func (s *SQLiteStore) SessionGet(tokenHash string) (models.Session, error) {
	var session models.Session
	err := s.db.Get(
		&session,
		`SELECT * FROM sessions WHERE token_hash = ? AND expires_at > unixepoch()`,
		tokenHash,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return models.Session{}, ErrNotFound
		}
		return models.Session{}, fmt.Errorf("failed to get session: %w", err)
	}
	return session, nil
}

// SessionDeleteExpired deletes all expired sessions.
func (s *SQLiteStore) SessionDeleteExpired() error {
	if _, err := s.db.Exec(`DELETE FROM sessions WHERE expires_at <= unixepoch()`); err != nil {
		return fmt.Errorf("failed to delete expired sessions: %w", err)
	}
	return nil
}

// VKAccountGet returns the connected VK account of the user.
func (s *SQLiteStore) VKAccountGet(userID int64) (models.VKAccount, error) {
	var account models.VKAccount
	if err := s.db.Get(&account, `SELECT * FROM vk_accounts WHERE user_id = ?`, userID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return models.VKAccount{}, ErrNotFound
		}
		return models.VKAccount{}, fmt.Errorf("failed to get vk account: %w", err)
	}
	return account, nil
}

// VKAccountUpsert creates or updates the connected VK account of the user.
func (s *SQLiteStore) VKAccountUpsert(account models.VKAccount) error {
	if account.GroupsJSON == "" {
		account.GroupsJSON = "[]"
	}
	_, err := s.db.Exec(
		`INSERT INTO vk_accounts (user_id, vk_user_id, name, groups_json, owner_id, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (user_id) DO UPDATE SET
		     vk_user_id  = excluded.vk_user_id,
		     name        = excluded.name,
		     groups_json = excluded.groups_json,
		     owner_id    = excluded.owner_id,
		     updated_at  = excluded.updated_at`,
		account.UserID, account.VKUserID, account.Name, account.GroupsJSON, account.OwnerID,
		account.CreatedAt, account.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("failed to upsert vk account: %w", err)
	}
	return nil
}
