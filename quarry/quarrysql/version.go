package quarrysql

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/ashtonian/pkg/quarry/internal/dialect"
)

// MinSQLiteVersion is the oldest SQLite release quarry's plans run on: the
// first whose JSON functions read every member name a plan's path quotes
// as itself. From 3.45.0 they compare a label with a member's name as
// decoded, and from 3.47.0 they read an escaped double quote inside a
// quoted label, where an older release ends the label there and json_set
// writes other members.
const MinSQLiteVersion = dialect.SQLiteMinVersion

// VersionError is a SQLite library older than the release quarry's plans
// need: Have is the release the database reports (sqlite_version()), Need
// the oldest they run on (MinSQLiteVersion). Reader is set when the
// library is the reader handle's (Reader), not the writer's.
type VersionError struct {
	Have, Need string
	Reader     bool
}

func (e *VersionError) Error() string {
	msg := handlePrefix(e.Reader) + "SQLite " + e.Have + " is older than " + e.Need + ", the oldest release quarry's plans run on"
	return msg
}

// handlePrefix starts a refusal of the writer's database, or of the reader
// handle's (Reader) when reader is set.
func handlePrefix(reader bool) string {
	if reader {
		return "quarrysql: reader: "
	}
	return "quarrysql: "
}

// CheckVersion refuses version, a SQLite release as sqlite_version()
// reports it, with a *VersionError when it is older than MinSQLiteVersion.
// New checks the database it opens a provider on.
func CheckVersion(version string) error {
	err := checkVersion(version, MinSQLiteVersion, false)
	return err
}

// checkVersion refuses have, the release a library reports, when it is
// older than need, the writer's library's or, when reader is set, the
// reader handle's (handlePrefix).
func checkVersion(have, need string, reader bool) error {
	h, err := releaseNumbers(have)
	if err != nil {
		err = fmt.Errorf("%s%w", handlePrefix(reader), err)
		return err
	}
	n, err := releaseNumbers(need)
	if err != nil {
		err = fmt.Errorf("%s%w", handlePrefix(reader), err)
		return err
	}
	compare := slices.Compare(h, n)
	if compare < 0 {
		vErr := &VersionError{Have: have, Need: need, Reader: reader}
		return vErr
	}
	return nil
}

// releaseNumbers is a SQLite release, major.minor.patch, as its numbers.
func releaseNumbers(version string) ([]int, error) {
	fields := strings.Split(version, ".")
	if len(fields) != 3 {
		err := fmt.Errorf("SQLite version %q is not major.minor.patch", version)
		return nil, err
	}
	numbers := make([]int, len(fields))
	for i, f := range fields {
		n, err := strconv.Atoi(f)
		if err != nil || n < 0 {
			err = fmt.Errorf("SQLite version %q is not major.minor.patch", version)
			return nil, err
		}
		numbers[i] = n
	}
	return numbers, nil
}

// libraryVersion is the release sqlite_version() reports on db. Every
// connection a *sql.DB opens comes from one driver, and so from one
// library, so one connection's answer is every connection's. reader marks
// the reader handle's database (handlePrefix).
func libraryVersion(ctx context.Context, db *sql.DB, reader bool) (string, error) {
	var version string
	err := db.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&version)
	if err != nil {
		err = fmt.Errorf("%sreading sqlite_version(): %w", handlePrefix(reader), err)
		return "", err
	}
	return version, nil
}
