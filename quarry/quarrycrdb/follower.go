package quarrycrdb

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/pgxconn"
	"github.com/ashtonian/pkg/quarry/internal/sqlexec"
)

// followerReadCapability names what a follower read refuses
// (quarry.UnsupportedError.Capability).
const followerReadCapability = "writes in a follower read"

// FollowerRead begins a read-only transaction on pool that reads the
// database as it stood staleness ago (AS OF SYSTEM TIME), for resources to
// list, count, facet and include in (quarry.Resource.In): every statement in
// it reads that one snapshot, and the replica nearest the client serves it
// without a round trip to the range's leaseholder once the snapshot is
// older than the cluster's closed timestamp (kv.closed_timestamp.target_duration,
// 3s by default). A staleness of 0 reads at follower_read_timestamp(), the
// newest time CockroachDB expects every replica to serve, 4.2s ago
// at the default settings; a positive staleness reads that long ago,
// truncated to whole microseconds and 1µs at least, and one shorter than
// the closed timestamp goes to the leaseholder.
// Rows written since are not seen. A write in it, an update, update
// batch, insert or delete, is refused before anything is sent, with a
// *quarry.UnsupportedError (quarry.ErrUnsupported); CockroachDB refuses any write and locking read in
// it (25006). The transaction is not bound to ctx's cancellation: roll it
// back, or commit it, when the reads are done.
func FollowerRead(ctx context.Context, pool *pgxpool.Pool, staleness time.Duration) (*quarry.Tx, error) {
	follower, err := beginFollowerRead(ctx, pool, staleness)
	if err != nil {
		return nil, err
	}
	followerRead := quarry.NewTx(backend.Transaction{Provider: Name, Tx: follower})
	return followerRead, nil
}

// beginFollowerRead begins FollowerRead's transaction.
func beginFollowerRead(ctx context.Context, pool *pgxpool.Pool, staleness time.Duration) (followerTx, error) {
	if staleness < 0 {
		err := fmt.Errorf("quarrycrdb: follower read staleness %s: must not be negative", staleness)
		return followerTx{}, err
	}
	begin := "BEGIN TRANSACTION AS OF SYSTEM TIME follower_read_timestamp()"
	if staleness > 0 {
		// CockroachDB reads an interval of whole microseconds.
		begin = "BEGIN TRANSACTION AS OF SYSTEM TIME '-" + strconv.FormatInt(max(1, staleness.Microseconds()), 10) + "us'"
	}
	// The read is the application's, begun without the provider: no
	// observer is told of its begin, commit or rollback.
	unobserved := (*backend.Observing)(nil).Request("", core.OperationTransaction)
	db := pgxconn.NewDB(pool, pgxconn.Config{Provider: Name, Savepoint: savepoint})
	tx, err := db.BeginTx(ctx, unobserved, pgx.TxOptions{BeginQuery: begin})
	if err != nil {
		err = fmt.Errorf("quarrycrdb: follower read: %w", err)
		return followerTx{}, err
	}
	follower := followerTx{Tx: sqlexec.NewTx(tx)}
	return follower, nil
}

// followerTx is a follower read's transaction, which a resource joins
// read-only (database.Join).
type followerTx struct {
	backend.Tx
}

// readOnly is the executor of a follower read: its reads run, its writes
// are refused before anything is sent.
type readOnly struct {
	backend.Executor
}

func (readOnly) Update(_ context.Context, req backend.UpdateRequest, _ backend.UpdateSink) error {
	err := refused(req.Resource.Table)
	return err
}

func (readOnly) UpdateBatch(_ context.Context, req backend.UpdateBatchRequest, _ backend.BatchSink) error {
	err := refused(req.Resource.Table)
	return err
}

func (readOnly) Insert(_ context.Context, req backend.InsertRequest, _ backend.InsertSink) error {
	err := refused(req.Resource.Table)
	return err
}

func (readOnly) Delete(_ context.Context, req backend.DeleteRequest, _ backend.DeleteSink) error {
	err := refused(req.Resource.Table)
	return err
}

// refused is a write in a follower read to table's resource, refused as the
// capability the read lacks.
func refused(table string) error {
	unsupported := &quarry.UnsupportedError{Provider: Name, Capability: followerReadCapability}
	err := fmt.Errorf("quarry: %s: %w", table, unsupported)
	return err
}
