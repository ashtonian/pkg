package fleet

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/examples/sqlc/internal/pgdb"
	"github.com/ashtonian/pkg/quarry/quarrypgx"
)

// ErrLocalTimestamps is a pool that decodes timestamptz in time.Local,
// pgx's default, which NewPostgres refuses: quarry reads a timestamp in
// UTC on every provider, so sqlc's reads on that pool would encode the
// same instant with the host's offset where quarry's encode Z.
var ErrLocalTimestamps = errors.New("fleet: the pool decodes timestamptz in time.Local; open it with DecodeTimestamptzInUTC as its AfterConnect")

// DecodeTimestamptzInUTC is a pgxpool.Config.AfterConnect hook that makes
// conn decode timestamptz in UTC, as quarry reads it, so a device sqlc
// reads encodes as the one quarry reads does.
func DecodeTimestamptzInUTC(_ context.Context, conn *pgx.Conn) error {
	codec := &pgtype.TimestamptzCodec{ScanLocation: time.UTC}
	conn.TypeMap().RegisterType(&pgtype.Type{Name: "timestamptz", OID: pgtype.TimestamptzOID, Codec: codec})
	return nil
}

// NewPostgres is a Fleet on pool, which quarry's provider and sqlc's
// queries share: the application opens the pool once, with
// DecodeTimestamptzInUTC as its AfterConnect, and owns it. A pool without
// it is ErrLocalTimestamps. now is the clock quarry stamps devices and
// Update stamps audit entries with.
func NewPostgres(ctx context.Context, pool *pgxpool.Pool, now func() time.Time) (*Fleet, error) {
	err := checkTimestamptzInUTC(ctx, pool)
	if err != nil {
		return nil, err
	}
	provider, err := quarrypgx.New(ctx, pool)
	if err != nil {
		err = fmt.Errorf("opening quarry's PostgreSQL provider: %w", err)
		return nil, err
	}
	devices, err := bindDevices(provider, now)
	if err != nil {
		return nil, err
	}
	store := &postgresStore{pool: pool, queries: pgdb.New(pool)}
	fleet := &Fleet{devices: devices, store: store, now: now}
	return fleet, nil
}

// checkTimestamptzInUTC reads a timestamptz through pool and refuses the
// pool unless it comes back in UTC. A host whose zone is UTC does not pass
// without the hook either: time.Local is not time.UTC, and the pool would
// diverge on the next host whose zone is not.
func checkTimestamptzInUTC(ctx context.Context, pool *pgxpool.Pool) error {
	var probe time.Time
	err := pool.QueryRow(ctx, "SELECT timestamptz '2000-01-01 00:00:00Z'").Scan(&probe)
	if err != nil {
		err = fmt.Errorf("reading a timestamptz: %w", err)
		return err
	}
	location := probe.Location()
	if location != time.UTC {
		return ErrLocalTimestamps
	}
	return nil
}

// bindDevices is the devices resource on provider, stamped by now.
func bindDevices(provider *quarry.Provider, now func() time.Time) (*quarry.Resource[Device], error) {
	definition, err := Define()
	if err != nil {
		return nil, err
	}
	devices, err := definition.Bind(provider, quarry.WithClock(now))
	if err != nil {
		err = fmt.Errorf("binding the devices resource: %w", err)
		return nil, err
	}
	return devices, nil
}

// postgresStore runs sqlc's queries on the pool, outside a transaction,
// and begins the transactions quarry and sqlc share on it.
type postgresStore struct {
	pool    *pgxpool.Pool
	queries *pgdb.Queries
}

// begin begins a pgx transaction on the pool: quarry runs in it through
// quarrypgx.Tx, and sqlc's queries through pgdb.New on the same pgx.Tx.
func (s *postgresStore) begin(ctx context.Context) (txn, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return txn{}, err
	}
	queries := pgdb.New(tx)
	audit := func(ctx context.Context, tenant string, entry AuditEntry) error {
		params := pgdb.InsertAuditParams{TenantID: tenant, DeviceID: entry.DeviceID, Action: entry.Action, Actor: entry.Actor, At: entry.At}
		err := queries.InsertAudit(ctx, params)
		return err
	}
	shared := txn{quarry: quarrypgx.Tx(tx), audit: audit}
	return shared, nil
}

func (s *postgresStore) auditTrail(ctx context.Context, tenant, deviceID string) ([]AuditEntry, error) {
	rows, err := s.queries.AuditTrail(ctx, pgdb.AuditTrailParams{TenantID: tenant, DeviceID: deviceID})
	if err != nil {
		return nil, err
	}
	entries := make([]AuditEntry, len(rows))
	for i, row := range rows {
		entries[i] = AuditEntry{ID: row.ID, DeviceID: deviceID, Action: row.Action, Actor: row.Actor, At: row.At}
	}
	return entries, nil
}

func (s *postgresStore) activity(ctx context.Context, tenant string) ([]Activity, error) {
	rows, err := s.queries.ActivityByActor(ctx, tenant)
	if err != nil {
		return nil, err
	}
	activity := make([]Activity, len(rows))
	for i, row := range rows {
		activity[i] = Activity{Actor: row.Actor, Changes: row.Changes, LastChange: row.LastChange}
	}
	return activity, nil
}

func (s *postgresStore) unchangedDevices(ctx context.Context, tenant string) ([]Device, error) {
	rows, err := s.queries.UnchangedDevices(ctx, tenant)
	if err != nil {
		return nil, err
	}
	devices := make([]Device, len(rows))
	for i, row := range rows {
		devices[i] = deviceFromPostgres(row)
	}
	return devices, nil
}

// deviceFromPostgres maps sqlc's model of a devices row to the resource's
// type: the one place the two structs meet.
func deviceFromPostgres(row pgdb.Device) Device {
	device := Device{
		ID: row.ID, TenantID: row.TenantID, Name: row.Name, Kind: row.Kind, Firmware: row.Firmware,
		Online: row.Online, CreatedAt: row.CreatedAt, Version: row.Version,
	}
	return device
}
