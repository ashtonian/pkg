package main

import (
	"database/sql"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/examples/cookbook/internal/dbtest"
	"github.com/ashtonian/pkg/config/inspect"
)

// The table loads, reloads and is refused alike on each database the recipe
// opens.
func TestSettingsTable(t *testing.T) {
	dbtest.Each(t, testSettingsTable)
}

func testSettingsTable(t *testing.T, b dbtest.Backend) {
	db, err := sql.Open(b.Driver, b.DSN(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.ExecContext(t.Context(), `CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
		INSERT INTO settings VALUES ('rate_limit', '200'), ('features.export', 'true');`)
	require.NoError(t, err)

	r, err := newReloader(t.Context(), db, &BootConfig{QueryTimeout: time.Second, PollInterval: time.Hour}, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Stop(t.Context()) })
	assert.Equal(t, 200, r.Config().RateLimit)
	assert.Equal(t, map[string]bool{"export": true}, r.Config().Features)

	_, err = db.ExecContext(t.Context(), `UPDATE settings SET value = '50' WHERE key = 'rate_limit'`)
	require.NoError(t, err)
	res, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 50, r.Config().RateLimit)
	require.Len(t, res.Changes, 1)
	assert.Equal(t, "rate_limit", res.Changes[0].Key)

	// A row naming no key, or a value out of range, keeps the last valid
	// settings.
	_, err = db.ExecContext(t.Context(), `INSERT INTO settings VALUES ('rate_limt', '10')`)
	require.NoError(t, err)
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, config.ErrValidation)
	assert.Contains(t, err.Error(), "rate_limt")
	_, err = db.ExecContext(t.Context(), `DELETE FROM settings WHERE key = 'rate_limt'; UPDATE settings SET value = '0' WHERE key = 'rate_limit'`)
	require.NoError(t, err)
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, config.ErrValidation)
	assert.Equal(t, 50, r.Config().RateLimit)
}

// Every variable BootConfig reads is in the README's Run table.
func TestREADMENamesEveryBootVariable(t *testing.T) {
	readme, err := os.ReadFile("../README.md")
	require.NoError(t, err)
	usage, err := inspect.Usage[BootConfig]("BOOT")
	require.NoError(t, err)
	require.NotEmpty(t, usage)
	for _, u := range usage {
		assert.Contains(t, string(readme), "`"+u.Env+"`", "the README's table names no %s", u.Env)
	}
}
