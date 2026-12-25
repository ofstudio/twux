package store

import (
	"path/filepath"
	"testing"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database/sqlite"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jmoiron/sqlx"
	"github.com/stretchr/testify/require"
)

func TestNewSQLiteCreatesFinalSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := NewSQLite(path, SchemaVersion)
	require.NoError(t, err)

	var version uint
	require.NoError(t, db.Get(&version, `SELECT version FROM schema_migrations`))
	require.Equal(t, SchemaVersion, version)
	var dirty bool
	require.NoError(t, db.Get(&dirty, `SELECT dirty FROM schema_migrations`))
	require.False(t, dirty)

	var tables []string
	require.NoError(t, db.Select(&tables,
		`SELECT name FROM sqlite_master
		 WHERE type = 'table' AND name NOT LIKE 'sqlite_%' AND name != 'schema_migrations'
		 ORDER BY name`))
	require.Equal(t, []string{"broadcasts", "sessions", "users", "vk_accounts"}, tables)

	require.Equal(t, []string{"id", "login", "created_at"}, tableColumns(t, db, "users"))
	require.Equal(t, []string{"token_hash", "user_id", "csrf_token", "created_at", "expires_at"}, tableColumns(t, db, "sessions"))
	require.Equal(t, []string{"user_id", "vk_user_id", "name", "groups_json", "owner_id", "created_at", "updated_at"}, tableColumns(t, db, "vk_accounts"))
	require.Equal(t, []string{
		"id", "channel", "title", "description", "wall_post", "vk_owner_id", "vk_video_id",
		"vk_url", "vk_closed", "rtmp_server", "status", "error", "started_at", "ended_at", "created_at",
	}, tableColumns(t, db, "broadcasts"))

	var indexes []string
	require.NoError(t, db.Select(&indexes,
		`SELECT name FROM sqlite_master WHERE type = 'index' AND name LIKE 'idx_%' ORDER BY name`))
	require.Equal(t, []string{"idx_broadcasts_status"}, indexes)
	require.NoError(t, db.Close())

	// Reopening an already migrated database applies no migrations and succeeds.
	db, err = NewSQLite(path, SchemaVersion)
	require.NoError(t, err)
	require.NoError(t, db.Close())
}

func TestNewSQLiteRejectsInvalidDatabaseState(t *testing.T) {
	t.Run("unknown target version", func(t *testing.T) {
		db, err := NewSQLite(filepath.Join(t.TempDir(), "test.db"), SchemaVersion+1)
		require.Error(t, err)
		require.Nil(t, db)
	})

	t.Run("dirty database", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "test.db")
		db, err := NewSQLite(path, SchemaVersion)
		require.NoError(t, err)
		_, err = db.Exec(`UPDATE schema_migrations SET dirty = 1`)
		require.NoError(t, err)
		require.NoError(t, db.Close())

		reopened, err := NewSQLite(path, SchemaVersion)
		require.Error(t, err)
		require.Nil(t, reopened)
	})

	t.Run("unopenable file", func(t *testing.T) {
		db, err := NewSQLite(filepath.Join(t.TempDir(), "missing", "test.db"), SchemaVersion)
		require.Error(t, err)
		require.Nil(t, db)
	})
}

func TestSingleMigrationRollsBackAndReapplies(t *testing.T) {
	db, err := NewSQLite(filepath.Join(t.TempDir(), "test.db"), SchemaVersion)
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()

	data, err := iofs.New(migrationFS, "migration")
	require.NoError(t, err)
	instance, err := sqlite.WithInstance(db.DB, &sqlite.Config{})
	require.NoError(t, err)
	m, err := migrate.NewWithInstance("iofs", data, "sqlite", instance)
	require.NoError(t, err)

	require.NoError(t, m.Down())
	var count int
	require.NoError(t, db.Get(&count,
		`SELECT count(*) FROM sqlite_master
		 WHERE type = 'table' AND name IN ('users', 'sessions', 'vk_accounts', 'broadcasts')`))
	require.Zero(t, count)

	require.NoError(t, m.Migrate(SchemaVersion))
	require.NoError(t, db.Get(&count,
		`SELECT count(*) FROM sqlite_master
		 WHERE type = 'table' AND name IN ('users', 'sessions', 'vk_accounts', 'broadcasts')`))
	require.Equal(t, 4, count)
}

func tableColumns(t *testing.T, db *sqlx.DB, table string) []string {
	t.Helper()
	var columns []string
	require.NoError(t, db.Select(&columns, `SELECT name FROM pragma_table_info(?) ORDER BY cid`, table))
	return columns
}
