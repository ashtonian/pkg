package parsecrdb

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ashtonian/pkg/parse"
	"github.com/ashtonian/pkg/parse/filter"
	"github.com/ashtonian/pkg/parse/internal/backend"
	"github.com/ashtonian/pkg/parse/internal/pgxconn"
	"github.com/ashtonian/pkg/parse/internal/sqlexec"
)

// followerReadCapability names what a follower read refuses
// (parse.UnsupportedError.Capability).
const followerReadCapability = "updates in a follower read"

// FollowerRead begins a read-only transaction on pool that reads the
// database as it stood staleness ago (AS OF SYSTEM TIME), for resources to
// list, count, facet and include in (parse.Resource.In): every statement in
// it reads that one snapshot, and the replica nearest the client serves it
// without a round trip to the range's leaseholder once the snapshot is
// older than the cluster's closed timestamp (kv.closed_timestamp.target_duration,
// 3s by default). A staleness of 0 reads at follower_read_timestamp(), the
// newest time CockroachDB expects every replica to serve, 4.2s ago
// at the default settings; a positive staleness reads exactly that long
// ago, and one shorter than the closed timestamp goes to the leaseholder.
// Rows written since are not seen. An update or update batch in it is
// refused before anything is sent, with a *parse.UnsupportedError
// (parse.ErrUnsupported); CockroachDB refuses any write and locking read in
// it (25006). The transaction is not bound to ctx's cancellation: roll it
// back, or commit it, when the reads are done.
func FollowerRead(ctx context.Context, pool *pgxpool.Pool, staleness time.Duration) (*parse.Tx, error) {
	if staleness < 0 {
		return nil, fmt.Errorf("parsecrdb: follower read staleness %s: must not be negative", staleness)
	}
	begin := "BEGIN TRANSACTION AS OF SYSTEM TIME follower_read_timestamp()"
	if staleness > 0 {
		// CockroachDB reads an interval of whole microseconds.
		begin = "BEGIN TRANSACTION AS OF SYSTEM TIME '-" + strconv.FormatInt(max(1, staleness.Microseconds()), 10) + "us'"
	}
	tx, err := pgxconn.NewDB(pool, savepoint).BeginTx(ctx, pgx.TxOptions{BeginQuery: begin})
	if err != nil {
		return nil, fmt.Errorf("parsecrdb: follower read: %w", err)
	}
	follower := followerTx{Tx: sqlexec.NewTx(tx, filter.CockroachDialect{}, parse.DefaultSettleTimeout)}
	return parse.NewTx(backend.Transaction{Provider: Name, Tx: follower}), nil
}

// followerTx is a follower read's transaction, which a resource joins
// read-only (database.Join).
type followerTx struct {
	backend.Tx
}

func (followerTx) Update(context.Context, backend.UpdateRequest, backend.UpdateSink) error {
	return refused("")
}

func (followerTx) UpdateBatch(context.Context, backend.UpdateBatchRequest, backend.BatchSink) error {
	return refused("")
}

// readOnly is the executor of a follower read: its reads run, its writes
// are refused.
type readOnly struct {
	backend.Executor
}

func (readOnly) Update(_ context.Context, req backend.UpdateRequest, _ backend.UpdateSink) error {
	return refused(req.Resource.Table)
}

func (readOnly) UpdateBatch(_ context.Context, req backend.UpdateBatchRequest, _ backend.BatchSink) error {
	return refused(req.Resource.Table)
}

// refused is a write in a follower read, refused as the capability it
// lacks, for table's resource ("" for none).
func refused(table string) error {
	unsupported := &parse.UnsupportedError{Provider: Name, Capability: followerReadCapability}
	if table == "" {
		return unsupported
	}
	return fmt.Errorf("parse: %s: %w", table, unsupported)
}
