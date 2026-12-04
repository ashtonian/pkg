package fleet

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/examples/sqlc/internal/litedb"
	"github.com/ashtonian/pkg/quarry/quarrysql"
)

// NewSQLite is a Fleet on db, which quarry's provider and sqlc's queries
// share. Open db with the "sqlite" driver after quarrysql.Register, with
// _txlock=immediate in its DSN, so a transaction the application begins
// holds the write lock from its first statement, as quarry's own do, and
// _pragma=foreign_keys(1). now is the clock quarry stamps devices and
// Update stamps audit entries with.
func NewSQLite(ctx context.Context, db *sql.DB, now func() time.Time) (*Fleet, error) {
	provider, err := quarrysql.New(ctx, db)
	if err != nil {
		err = fmt.Errorf("opening quarry's SQLite provider: %w", err)
		return nil, err
	}
	devices, err := bindDevices(provider, now)
	if err != nil {
		return nil, err
	}
	store := &sqliteStore{db: db, queries: litedb.New(db)}
	fleet := &Fleet{devices: devices, store: store, now: now}
	return fleet, nil
}

// sqliteStore runs sqlc's queries on the database, outside a transaction,
// and begins the transactions quarry and sqlc share on it.
type sqliteStore struct {
	db      *sql.DB
	queries *litedb.Queries
}

// begin begins a database/sql transaction: quarry runs in it through
// quarrysql.Tx, and sqlc's queries through litedb.New on the same *sql.Tx.
// SQLite stores timestamps as quarry's canonical text, which the entry's
// time is written in.
func (s *sqliteStore) begin(ctx context.Context) (txn, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return txn{}, err
	}
	queries := litedb.New(tx)
	audit := func(ctx context.Context, tenant string, entry AuditEntry) error {
		at := core.FormatTimestamp(entry.At)
		params := litedb.InsertAuditParams{TenantID: tenant, DeviceID: entry.DeviceID, Action: entry.Action, Actor: entry.Actor, At: at}
		err := queries.InsertAudit(ctx, params)
		return err
	}
	shared := txn{quarry: quarrysql.Tx(tx), audit: audit}
	return shared, nil
}

func (s *sqliteStore) auditTrail(ctx context.Context, tenant, deviceID string) ([]AuditEntry, error) {
	rows, err := s.queries.AuditTrail(ctx, litedb.AuditTrailParams{TenantID: tenant, DeviceID: deviceID})
	if err != nil {
		return nil, err
	}
	entries := make([]AuditEntry, len(rows))
	for i, row := range rows {
		at, err := parseTimestamp(row.At)
		if err != nil {
			err = fmt.Errorf("audit entry %d: %w", row.ID, err)
			return nil, err
		}
		entries[i] = AuditEntry{ID: row.ID, DeviceID: deviceID, Action: row.Action, Actor: row.Actor, At: at}
	}
	return entries, nil
}

func (s *sqliteStore) activity(ctx context.Context, tenant string) ([]Activity, error) {
	rows, err := s.queries.ActivityByActor(ctx, tenant)
	if err != nil {
		return nil, err
	}
	activity := make([]Activity, len(rows))
	for i, row := range rows {
		last, err := parseTimestamp(row.LastChange)
		if err != nil {
			err = fmt.Errorf("activity of %s: %w", row.Actor, err)
			return nil, err
		}
		activity[i] = Activity{Actor: row.Actor, Changes: row.Changes, LastChange: last}
	}
	return activity, nil
}

func (s *sqliteStore) unchangedDevices(ctx context.Context, tenant string) ([]Device, error) {
	rows, err := s.queries.UnchangedDevices(ctx, tenant)
	if err != nil {
		return nil, err
	}
	devices := make([]Device, len(rows))
	for i, row := range rows {
		device, err := deviceFromSQLite(row)
		if err != nil {
			return nil, err
		}
		devices[i] = device
	}
	return devices, nil
}

// deviceFromSQLite maps sqlc's model of a devices row to the resource's
// type, reading the columns SQLite stores as quarry stores them: a boolean
// as an INTEGER, a timestamp as its canonical text.
func deviceFromSQLite(row litedb.Device) (Device, error) {
	created, err := parseTimestamp(row.CreatedAt)
	if err != nil {
		err = fmt.Errorf("device %s: %w", row.ID, err)
		return Device{}, err
	}
	device := Device{
		ID: row.ID, TenantID: row.TenantID, Name: row.Name, Kind: row.Kind, Firmware: row.Firmware,
		Online: row.Online != 0, CreatedAt: created, Version: row.Version,
	}
	return device, nil
}

// parseTimestamp reads a timestamp SQLite holds as quarry's canonical text
// (core.TimestampLayout).
func parseTimestamp(text string) (time.Time, error) {
	at, err := time.Parse(core.TimestampLayout, text)
	if err != nil {
		err = fmt.Errorf("reading timestamp %q: %w", text, err)
		return time.Time{}, err
	}
	return at, nil
}
