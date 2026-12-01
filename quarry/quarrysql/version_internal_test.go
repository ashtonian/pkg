//go:build unit

package quarrysql

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckVersion(t *testing.T) {
	for _, tt := range []struct {
		name, version string
		older         bool
		malformed     bool
	}{
		{name: "the minimum", version: MinSQLiteVersion},
		{name: "a later patch", version: "3.47.2"},
		{name: "a later minor, compared as a number", version: "3.100.0"},
		{name: "a later major", version: "4.0.0"},
		{name: "the release before the minimum", version: "3.46.1", older: true},
		{name: "decoded labels without escaped quotes", version: "3.45.0", older: true},
		{name: "an older major", version: "2.99.99", older: true},
		{name: "two numbers", version: "3.47", malformed: true},
		{name: "not numbers", version: "3.x.0", malformed: true},
		{name: "a negative number", version: "3.-1.0", malformed: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckVersion(tt.version)
			switch {
			case tt.older:
				var vErr *VersionError
				require.ErrorAs(t, err, &vErr)
				assert.Equal(t, VersionError{Have: tt.version, Need: MinSQLiteVersion}, *vErr)
			case tt.malformed:
				require.ErrorContains(t, err, "quarrysql: SQLite version")
				require.ErrorContains(t, err, "is not major.minor.patch")
			default:
				require.NoError(t, err)
			}
		})
	}
}

// A reader's library is named as the reader's when it is refused.
func TestCheckVersion_NamesTheReader(t *testing.T) {
	err := checkVersion("3.46.1", MinSQLiteVersion, true)
	require.EqualError(t, err, "quarrysql: reader: SQLite 3.46.1 is older than "+MinSQLiteVersion+", the oldest release quarry's plans run on")
	err = checkVersion("3.x.0", MinSQLiteVersion, true)
	require.EqualError(t, err, `quarrysql: reader: SQLite version "3.x.0" is not major.minor.patch`)
}

// TestNew_RefusesAnOlderSQLite opens the provider over the bundled SQLite
// with the release it needs raised past the bundled one, so the bundled
// library stands in for an older one.
func TestNew_RefusesAnOlderSQLite(t *testing.T) {
	db := MemoryDB(t)
	var bundled string
	require.NoError(t, db.QueryRowContext(t.Context(), "SELECT sqlite_version()").Scan(&bundled))

	for _, tt := range []struct {
		name, need string
		refused    bool
	}{
		{name: "the minimum", need: MinSQLiteVersion},
		{name: "the bundled release", need: bundled},
		{name: "a later release", need: "99.0.0", refused: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p, err := newProvider(t.Context(), db, tt.need, nil)
			if !tt.refused {
				require.NoError(t, err)
				assert.Equal(t, Name, p.Name())
				return
			}
			var vErr *VersionError
			require.ErrorAs(t, err, &vErr)
			assert.Equal(t, VersionError{Have: bundled, Need: tt.need}, *vErr)
			assert.Nil(t, p)
		})
	}
}

func TestNew_RefusesItsArguments(t *testing.T) {
	_, err := New(t.Context(), nil)
	require.ErrorContains(t, err, "quarrysql: nil database")
	db := MemoryDB(t)
	_, err = New(t.Context(), db, SettleTimeout(0))
	require.ErrorContains(t, err, "quarrysql: settle timeout 0s: must be positive")
	_, err = New(t.Context(), db, Reader(nil))
	require.EqualError(t, err, "quarrysql: reader: nil database")
	_, err = New(t.Context(), db, Reader(db))
	require.EqualError(t, err, "quarrysql: reader: the writer's database; pass a read-only pool of its file, or no reader")
}

// A reader reads the writer's file: New refuses one of another file, and
// any beside a writer in memory, which no other pool shares as a file,
// without quoting either's path.
func TestNew_RefusesAReaderOfAnotherDatabase(t *testing.T) {
	writer, reader := ReaderFileDB(t)
	_, other := ReaderFileDB(t)
	_, err := New(t.Context(), writer, Reader(reader))
	require.NoError(t, err)

	_, err = New(t.Context(), writer, Reader(other))
	require.EqualError(t, err, "quarrysql: reader: its main database is not the writer's file")
	_, err = New(t.Context(), MemoryDB(t), Reader(reader))
	require.EqualError(t, err, "quarrysql: reader: the writer's database is in memory, which no other pool shares as a file; open no reader")
}
