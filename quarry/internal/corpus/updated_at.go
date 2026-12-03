//go:build integration

package corpus

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/dbtest"
	"github.com/ashtonian/pkg/quarry/patch"
)

// stampedRow is a row of st_rows, whose UpdatedAt column quarry stamps.
type stampedRow struct {
	ID        string     `json:"id"         db:"id"         quarry:"filter,sort"`
	TenantID  string     `json:"-"          db:"tenant_id"`
	Name      string     `json:"name"       db:"name"       quarry:"filter,patch,required"`
	UpdatedAt *time.Time `json:"updated_at" db:"updated_at"`
	DeletedAt *time.Time `json:"deleted_at" db:"deleted_at"`
}

// stampedStart is the instant the UpdatedAt cases start their clocks at.
func stampedStart() time.Time {
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	return start
}

// openStamped opens st_rows on b, after setup's statements: s1 and s2 of
// tenant t1, live and never stamped. It returns a resource over it that
// declares UpdatedAt and reads clock, checked against the catalog, so a
// column coarser than a microsecond steps by its resolution.
func openStamped(t *testing.T, b sqlBackend, clock func() time.Time, setup ...string) (*quarry.Resource[stampedRow], *quarry.Provider, *sql.DB) {
	t.Helper()
	p, db := b.open(t)
	dbtest.Exec(t, db, setup...)
	rows := sqlTable{name: "st_rows", key: []string{"id"}, columns: []sqlColumn{
		column[string]("id"), column[string]("tenant_id").required(), column[string]("name").required(),
		column[time.Time]("updated_at"), column[time.Time]("deleted_at"),
	}}
	b.load(t, db, rows, [][]any{{"s1", "t1", "one", nil, nil}, {"s2", "t1", "two", nil, nil}})
	r := stampedResource(t, p, clock)
	require.NoError(t, p.Check(t.Context()))
	return r, p, db
}

// stampedResource is a resource over st_rows on p that reads clock.
func stampedResource(t *testing.T, p *quarry.Provider, clock func() time.Time) *quarry.Resource[stampedRow] {
	t.Helper()
	r, err := quarry.New[stampedRow](p, "st_rows", quarry.TenantColumn("tenant_id"), quarry.DeletedColumn("deleted_at"),
		quarry.UpdatedAt("updated_at"), quarry.WithClock(clock))
	require.NoError(t, err)
	return r
}

// stampedRename is r's patch renaming a row to name.
func stampedRename(t *testing.T, r *quarry.Resource[stampedRow], name string) *patch.ParsedPatch {
	t.Helper()
	p, err := r.ParseMergePatch([]byte(`{"name":"` + name + `"}`))
	require.NoError(t, err)
	return p
}

// assertStamped asserts the row carries the stamp want.
func assertStamped(t *testing.T, want time.Time, row stampedRow, what string) {
	t.Helper()
	require.NotNil(t, row.UpdatedAt, "%s: %s carries no stamp", what, row.ID)
	assert.True(t, want.Equal(*row.UpdatedAt), "%s: %s stamped %v, not %v", what, row.ID, row.UpdatedAt.UTC(), want)
}

// updatedAtStepsPastTheStoredStamp holds #519's rule on every verb that
// writes a row: a create stamps the clock, and an update, a replace, a
// soft delete and a restore stamp the later of the clock and a microsecond
// past the stamp the row holds, a batch each row from its own. A frozen
// clock still moves the stamp, a clock behind it steps past it, and a
// clock ahead stamps itself. The row a write returns carries the stamp it
// wrote, and every provider writes the same. A call's Stamp, and a
// StampSQL where the database evaluates one, stamps the column instead,
// earlier than the stored stamp included.
func updatedAtStepsPastTheStoredStamp(t *testing.T, engine Engine) {
	stampedAt := stampedStart()
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		now := stampedAt
		r, _, _ := openStamped(t, b, func() time.Time { return now })
		ctx := t.Context()
		t1 := quarry.Scope{Tenant: "t1"}
		rename := func(t *testing.T, id string, opts ...quarry.UpdateOption) stampedRow {
			t.Helper()
			res, err := r.Update(ctx, stampedRename(t, r, id+" renamed"), quarry.ByID(id), t1, opts...)
			require.NoError(t, err)
			require.Len(t, res.Changed, 1)
			row := res.Changed[0]
			return row
		}

		created, err := r.ParseCreate([]byte(`{"id":"s3","name":"three"}`))
		require.NoError(t, err)
		res, err := r.Create(ctx, []*quarry.CreateRequest{created}, t1)
		require.NoError(t, err)
		require.Len(t, res.Created, 1)
		assertStamped(t, stampedAt, res.Created[0], "a create")
		for i := 1; i <= 3; i++ {
			assertStamped(t, stampedAt.Add(time.Duration(i)*time.Microsecond), rename(t, "s3"), "an update at a frozen clock")
		}
		now = stampedAt.Add(-time.Hour)
		assertStamped(t, stampedAt.Add(4*time.Microsecond), rename(t, "s3"), "an update at a clock behind the stamp")
		now = stampedAt.Add(time.Hour)
		assertStamped(t, now, rename(t, "s3"), "an update at a clock ahead of the stamp")
		assertStamped(t, stampedAt, rename(t, "s3", quarry.Stamp("updated_at", stampedAt)), "a call's Stamp, behind the stored stamp")
		ahead := stampedAt.Add(3 * time.Hour)
		assertStamped(t, ahead, rename(t, "s2", quarry.Stamp("updated_at", ahead)), "a call's Stamp, ahead of the clock")

		// s1 holds no stamp, s2 one ahead of the clock and s3 one behind.
		rows := make([]quarry.RowUpdate, 0, 3)
		for _, id := range []string{"s1", "s2", "s3"} {
			rows = append(rows, quarry.RowUpdate{Key: quarry.Key{id}, Patch: stampedRename(t, r, id+" batched")})
		}
		batch, err := r.UpdateBatch(ctx, rows, t1)
		require.NoError(t, err)
		require.Len(t, batch.Changed, 3)
		want := map[string]time.Time{"s1": now, "s2": ahead.Add(time.Microsecond), "s3": now}
		for _, row := range batch.Changed {
			assertStamped(t, want[row.ID], row, "a batch, each row from its own stamp")
		}

		body, err := r.ParseReplace([]byte(`{"name":"two replaced"}`))
		require.NoError(t, err)
		replaced, err := r.Replace(ctx, body, quarry.Key{"s2"}, t1)
		require.NoError(t, err)
		require.Len(t, replaced.Changed, 1)
		assertStamped(t, ahead.Add(2*time.Microsecond), replaced.Changed[0], "a replace")
		deleted, err := r.Delete(ctx, quarry.ByID("s2"), t1)
		require.NoError(t, err)
		require.Len(t, deleted.Deleted, 1)
		assertStamped(t, ahead.Add(3*time.Microsecond), deleted.Deleted[0], "a soft delete")
		restored, err := r.Restore(ctx, quarry.ByID("s2"), t1)
		require.NoError(t, err)
		require.Len(t, restored.Changed, 1)
		assertStamped(t, ahead.Add(4*time.Microsecond), restored.Changed[0], "a restore")

		if b.supports(DatabaseStamps) {
			// A literal every SQL database assigns to its timestamp column.
			assertStamped(t, stampedAt, rename(t, "s2", quarry.StampSQL("updated_at", "'2026-12-01T12:00:00.000000000Z'")), "a call's StampSQL")
		}
	})
}

// updatedAtOrdersWritersByTheRow: two writers that read their clocks in
// one order and write the row in the other leave the later writer's stamp
// the greater (#519). The writer whose clock read earlier writes second:
// on PostgreSQL and CockroachDB its UPDATE waits for the row the first
// holds locked in an open transaction and evaluates the stamp on the
// version it then locks; SQLite and memory hold every other writer off
// for a write transaction's life, so it writes once the first commits.
func updatedAtOrdersWritersByTheRow(t *testing.T, engine Engine) {
	stampedAt := stampedStart()
	early := stampedAt.Add(3 * time.Second)
	late := stampedAt.Add(10 * time.Second)
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		first, p, db := openStamped(t, b, func() time.Time { return late })
		second := stampedResource(t, p, func() time.Time { return early })
		ctx := t.Context()
		t1 := quarry.Scope{Tenant: "t1"}

		tx, err := p.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		in, err := first.In(tx)
		require.NoError(t, err)
		held, err := in.Update(ctx, stampedRename(t, first, "first"), quarry.ByID("s1"), t1)
		require.NoError(t, err)
		require.Len(t, held.Changed, 1)
		assertStamped(t, late, held.Changed[0], "the first writer")

		type outcome struct {
			res quarry.UpdateResult[stampedRow]
			err error
		}
		done := make(chan outcome, 1)
		rename := stampedRename(t, second, "second")
		write := func() {
			written, writeErr := second.Update(ctx, rename, quarry.ByID("s1"), t1)
			done <- outcome{res: written, err: writeErr}
		}
		rowLocks := b.engine == Postgres || b.engine == Cockroach
		if rowLocks {
			go write()
			awaitRowLockWaiter(t, b, db, "st_rows")
		}
		require.NoError(t, tx.Commit(ctx))
		if !rowLocks {
			go write()
		}
		got := <-done
		require.NoError(t, got.err)
		require.Len(t, got.res.Changed, 1)
		assertStamped(t, late.Add(time.Microsecond), got.res.Changed[0], "the second writer, its clock read first")
	})
}

// awaitRowLockWaiter returns once a statement on db's database waits for a
// row lock: on PostgreSQL a backend waiting on a lock (pg_stat_activity),
// on CockroachDB a lock of table not yet granted
// (crdb_internal.cluster_locks).
func awaitRowLockWaiter(t *testing.T, b sqlBackend, db *sql.DB, table string) {
	t.Helper()
	query := `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`
	var args []any
	if b.engine == Cockroach {
		query = `SELECT count(*) FROM crdb_internal.cluster_locks WHERE database_name = current_database() AND table_name = $1 AND NOT granted`
		args = append(args, table)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	for {
		var waiting int
		err := db.QueryRowContext(ctx, query, args...).Scan(&waiting)
		require.NoError(t, err)
		if waiting > 0 {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("no statement waits for a row lock of %s: %v", table, ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// stampDeclaration is a column type st_rows declares its timestamps with,
// after setup's statements.
type stampDeclaration struct {
	name, columnType string
	setup            []string
}

// updatedAtStepsByTheColumnsResolution holds #519's decision for a column
// coarser than a microsecond: it steps by its resolution, which the
// catalog check reads, through a domain too, since a microsecond step
// rounds back to the stamp the row holds. On a TIMESTAMPTZ(3) column a
// frozen clock stamps t, t+1ms and t+2ms, and a clock ahead stamps itself
// as the column rounds it.
func updatedAtStepsByTheColumnsResolution(t *testing.T, engine Engine) {
	stampedAt := stampedStart()
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		declarations := []stampDeclaration{{name: "TIMESTAMPTZ(3)", columnType: "TIMESTAMPTZ(3)"}}
		if b.engine == Postgres {
			declarations = append(declarations, stampDeclaration{name: "a domain over a domain over TIMESTAMPTZ(3)", columnType: "st_stamp",
				setup: []string{"CREATE DOMAIN st_millis AS TIMESTAMPTZ(3)", "CREATE DOMAIN st_stamp AS st_millis"}})
		}
		for _, declared := range declarations {
			t.Run(declared.name, func(t *testing.T) {
				now := stampedAt
				r, _, _ := openStamped(t, b.with(storing(core.FieldTypeTimestamp, declared.columnType)), func() time.Time { return now }, declared.setup...)
				ctx := t.Context()
				t1 := quarry.Scope{Tenant: "t1"}
				rename := func(t *testing.T) stampedRow {
					t.Helper()
					res, err := r.Update(ctx, stampedRename(t, r, "renamed"), quarry.ByID("s1"), t1)
					require.NoError(t, err)
					require.Len(t, res.Changed, 1)
					row := res.Changed[0]
					return row
				}
				assertStamped(t, stampedAt, rename(t), "the first stamp")
				assertStamped(t, stampedAt.Add(time.Millisecond), rename(t), "a millisecond step")
				assertStamped(t, stampedAt.Add(2*time.Millisecond), rename(t), "a millisecond step")
				now = stampedAt.Add(time.Hour + 400*time.Microsecond)
				assertStamped(t, stampedAt.Add(time.Hour), rename(t), "a clock ahead, rounded to the column")
			})
		}
	})
}
