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
// Rows written since are not seen. Every write in it, from any of a
// resource's write verbs, is refused before anything is sent, with a
// *quarry.UnsupportedError (quarry.ErrUnsupported); CockroachDB refuses any
// write and locking read in it (25006). The transaction is not bound to
// ctx's cancellation: roll it back, or commit it, when the reads are done.
func FollowerRead(ctx context.Context, pool *pgxpool.Pool, staleness time.Duration) (*quarry.Tx, error) {
	tx, err := beginFollowerRead(ctx, pool, staleness)
	if err != nil {
		return nil, err
	}
	follower := followerRead(tx)
	return follower, nil
}

// beginFollowerRead begins FollowerRead's transaction.
func beginFollowerRead(ctx context.Context, pool *pgxpool.Pool, staleness time.Duration) (sqlexec.Tx, error) {
	if staleness < 0 {
		err := fmt.Errorf("quarrycrdb: follower read staleness %s: must not be negative", staleness)
		return nil, err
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
		return nil, err
	}
	return tx, nil
}

// followerRead is tx, a follower read's transaction, as the transaction a
// resource runs in (quarry.Resource.In), its writes refused (readOnly).
func followerRead(tx sqlexec.Tx) *quarry.Tx {
	refusing := sqlexec.NewTx(readOnly{Tx: tx})
	follower := quarry.NewTx(backend.Transaction{Provider: Name, Tx: refusing})
	return follower
}

// readOnly is a follower read's transaction: its reads run, and its writes
// are refused before anything is sent. Every write the SQL executor runs,
// a composition of several (Atomic) included, enters through Transact
// (sqlexec.Conn), so refusing it there refuses them all.
type readOnly struct {
	sqlexec.Tx
}

func (readOnly) Transact(_ context.Context, op backend.Request, _ time.Duration, _ func(sqlexec.Conn, backend.Request) error) error {
	unsupported := &quarry.UnsupportedError{Provider: Name, Capability: followerReadCapability}
	err := fmt.Errorf("quarry: %s: %w", op.Table, unsupported)
	return err
}
