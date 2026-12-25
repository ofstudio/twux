package models

// User is an application user.
type User struct {
	ID        int64  `db:"id"`
	Login     string `db:"login"`
	CreatedAt int64  `db:"created_at"` // Unix seconds
}

// Session is an authenticated user session.
type Session struct {
	TokenHash string `db:"token_hash"` // SHA-256 hex of the session token
	UserID    int64  `db:"user_id"`
	CSRFToken string `db:"csrf_token"`
	CreatedAt int64  `db:"created_at"` // Unix seconds
	ExpiresAt int64  `db:"expires_at"` // Unix seconds
}
