package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ofstudio/twux/internal/models"
)

// testStore opens a new SQLite store in a temporary directory.
func testStore(t *testing.T) Store {
	t.Helper()
	db, err := NewSQLite(filepath.Join(t.TempDir(), "test.db"), SchemaVersion)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return NewSQLiteStore(db)
}

func TestUserUpsert(t *testing.T) {
	s := testStore(t)

	// Create a new user
	user, err := s.UserUpsert("alice")
	require.NoError(t, err)
	require.Equal(t, "alice", user.Login)
	require.NotZero(t, user.ID)

	// Upsert the same login returns the same user
	same, err := s.UserUpsert("alice")
	require.NoError(t, err)
	require.Equal(t, user.ID, same.ID)

	// Another login creates another user
	other, err := s.UserUpsert("bob")
	require.NoError(t, err)
	require.NotEqual(t, user.ID, other.ID)
	require.Positive(t, user.CreatedAt)

	// Same login after changes still returns one user; logins are case-sensitive.
	sameAgain, err := s.UserUpsert("alice")
	require.NoError(t, err)
	require.Equal(t, user.ID, sameAgain.ID)
	upper, err := s.UserUpsert("Alice")
	require.NoError(t, err)
	require.NotEqual(t, user.ID, upper.ID)
}

func TestConcurrentFirstLogin(t *testing.T) {
	s := testStore(t)
	type result struct {
		user models.User
		err  error
	}
	start := make(chan struct{})
	results := make(chan result, 16)
	for range cap(results) {
		go func() {
			<-start
			u, err := s.UserUpsert("alice")
			results <- result{u, err}
		}()
	}
	close(start)
	var first models.User
	for i := range cap(results) {
		got := <-results
		require.NoError(t, got.err)
		if i == 0 {
			first = got.user
			require.Positive(t, first.ID)
		}
		require.Equal(t, first, got.user)
	}
}

func TestUserGet(t *testing.T) {
	s := testStore(t)

	user, err := s.UserUpsert("alice")
	require.NoError(t, err)

	got, err := s.UserGet(user.ID)
	require.NoError(t, err)
	require.Equal(t, user, got)

	_, err = s.UserGet(9999)
	require.ErrorIs(t, err, ErrNotFound)
}

func TestSession(t *testing.T) {
	s := testStore(t)

	user, err := s.UserUpsert("alice")
	require.NoError(t, err)

	now := time.Now().Unix()
	session := models.Session{
		TokenHash: "hash1",
		UserID:    user.ID,
		CSRFToken: "csrf1",
		CreatedAt: now - 100,
		ExpiresAt: now + 100,
	}
	require.NoError(t, s.SessionCreate(session))

	got, err := s.SessionGet("hash1")
	require.NoError(t, err)
	require.Equal(t, session.TokenHash, got.TokenHash)
	require.Equal(t, session.UserID, got.UserID)
	require.Equal(t, session.CSRFToken, got.CSRFToken)

	// Unknown token
	_, err = s.SessionGet("unknown")
	require.ErrorIs(t, err, ErrNotFound)

	// Expired session is not returned
	expired := models.Session{
		TokenHash: "hash2",
		UserID:    user.ID,
		CSRFToken: "csrf2",
		CreatedAt: now - 200,
		ExpiresAt: now - 100,
	}
	require.NoError(t, s.SessionCreate(expired))
	_, err = s.SessionGet("hash2")
	require.ErrorIs(t, err, ErrNotFound)

	// Full session fields round-trip
	require.Equal(t, session.CSRFToken, got.CSRFToken)
	require.Equal(t, session.CreatedAt, got.CreatedAt)
	require.Equal(t, session.ExpiresAt, got.ExpiresAt)

	// Duplicate token hash is rejected by primary key
	require.Error(t, s.SessionCreate(session))

	// User can have several sessions
	second := models.Session{
		TokenHash: "hash3",
		UserID:    user.ID,
		CSRFToken: "csrf3",
		CreatedAt: now,
		ExpiresAt: now + 200,
	}
	require.NoError(t, s.SessionCreate(second))
	_, err = s.SessionGet("hash3")
	require.NoError(t, err)

	// SessionDeleteExpired removes only expired rows.
	require.NoError(t, s.SessionDeleteExpired())
	_, err = s.SessionGet("hash3")
	require.NoError(t, err)
	var expiredCount int
	require.NoError(t, s.(*SQLiteStore).db.Get(&expiredCount, `SELECT COUNT(*) FROM sessions WHERE token_hash = ?`, "hash2"))
	require.Zero(t, expiredCount)
}
