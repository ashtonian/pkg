//go:build integration

package quarrycrdb_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
	"github.com/ashtonian/pkg/quarry/quarrycrdb"
	"github.com/ashtonian/pkg/quarry/quarrycrdb/internal/crdbtest"
)

type account struct {
	ID      string `json:"id"      db:"id"      quarry:"filter,sort"`
	Balance int64  `json:"balance" db:"balance" quarry:"filter,patch"`
	Version int64  `json:"version" db:"version"`
}

type label struct {
	ID   string `json:"id"   db:"id"   quarry:"filter,sort"`
	Name string `json:"name" db:"name" quarry:"filter"`
}

// ledger is an accounts table on a fresh schema, and the labels its
// accounts may carry: a pool for the test's own statements, and the config
// a pool of the provider's takes a copy of.
type ledger struct {
	config *pgxpool.Config
	pool   *pgxpool.Pool
}

func newLedger(t *testing.T) *ledger {
	t.Helper()
	config := crdbtest.PoolConfig(t)
	pool, err := pgxpool.NewWithConfig(crdbtest.Context(t), config.Copy())
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	for _, stmt := range []string{
		`CREATE TABLE accounts (id STRING PRIMARY KEY, balance INT8 NOT NULL, version INT8 NOT NULL DEFAULT 1)`,
		`INSERT INTO accounts (id, balance) VALUES ('a', 10), ('b', 20)`,
		`CREATE TABLE labels (id STRING PRIMARY KEY, name STRING NOT NULL)`,
		`INSERT INTO labels VALUES ('red', 'Red'), ('blue', 'Blue')`,
		`CREATE TABLE account_labels (account_id STRING NOT NULL, label_id STRING NOT NULL, PRIMARY KEY (account_id, label_id))`,
		`INSERT INTO account_labels VALUES ('a', 'red')`,
	} {
		_, err = pool.Exec(crdbtest.Context(t), stmt)
		require.NoError(t, err)
	}
	l := &ledger{config: config, pool: pool}
	return l
}

// statements counts the BEGIN and SAVEPOINT statements sent on its pool:
// one BEGIN per attempt of an update in a transaction of its own, one
// SAVEPOINT per run of an update in a caller's.
type statements struct{ begins, savepoints atomic.Int64 }

func (s *statements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	sql := strings.ToUpper(data.SQL)
	switch {
	case strings.HasPrefix(sql, "BEGIN"):
		s.begins.Add(1)
	case strings.HasPrefix(sql, "SAVEPOINT "):
		s.savepoints.Add(1)
	}
	return ctx
}

func (*statements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// reset counts from zero.
func (s *statements) reset() {
	s.begins.Store(0)
	s.savepoints.Store(0)
}

// injector sets one of CockroachDB's retry-error injections on each
// connection its pool hands out while armed for the next failing
// acquisitions, and clears it on every other. An update in a transaction
// of its own acquires a connection once per attempt.
type injector struct {
	setting   string
	armed     atomic.Bool
	remaining atomic.Int64
	sent      *statements
}

// arm injects into the next failing acquisitions, and counts statements
// from zero.
func (i *injector) arm(failing int64) {
	i.remaining.Store(failing)
	i.sent.reset()
	i.armed.Store(true)
}

func (i *injector) prepare(ctx context.Context, conn *pgx.Conn) (bool, error) {
	inject := i.armed.Load() && i.remaining.Add(-1) >= 0
	_, err := conn.Exec(ctx, "SET "+i.setting+" = "+strconv.FormatBool(inject))
	prepare := err == nil
	return prepare, err
}

// injecting is a pool on l's schema whose connections inj prepares, and
// whose statements it counts.
func (l *ledger) injecting(t *testing.T, setting string) (*pgxpool.Pool, *injector) {
	t.Helper()
	inj := &injector{setting: setting, sent: &statements{}}
	config := l.config.Copy()
	config.PrepareConn = inj.prepare
	config.ConnConfig.Tracer = inj.sent
	pool, err := pgxpool.NewWithConfig(crdbtest.Context(t), config)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool, inj
}

func (l *ledger) balance(t *testing.T, id string) (balance, version int64) {
	t.Helper()
	err := l.pool.QueryRow(crdbtest.Context(t), `SELECT balance, version FROM accounts WHERE id = $1`, id).Scan(&balance, &version)
	require.NoError(t, err)
	return balance, version
}

// ids are the accounts' keys, in key order.
func (l *ledger) ids(t *testing.T) []string {
	t.Helper()
	rows, err := l.pool.Query(crdbtest.Context(t), `SELECT id FROM accounts ORDER BY id`)
	require.NoError(t, err)
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return ids
}

// labelsOf are the labels account id carries, in key order.
func (l *ledger) labelsOf(t *testing.T, id string) []string {
	t.Helper()
	rows, err := l.pool.Query(crdbtest.Context(t), `SELECT label_id FROM account_labels WHERE account_id = $1 ORDER BY label_id`, id)
	require.NoError(t, err)
	labels, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return labels
}

// accounts is the accounts resource on a provider over pool, checked
// against the catalog (Provider.Check) before it is returned, so its
// requests' stages and connections are their own: an observer sees the
// check first (trail.checked).
func accounts(t *testing.T, pool *pgxpool.Pool, opts ...quarrycrdb.Option) *quarry.Resource[account] {
	t.Helper()
	r := uncheckedAccounts(t, pool, opts...)
	checked(t, r)
	return r
}

// labelledAccounts is accounts with their labels, a writable, includable
// relation over the account_labels pairs.
func labelledAccounts(t *testing.T, pool *pgxpool.Pool, opts ...quarrycrdb.Option) *quarry.Resource[account] {
	t.Helper()
	p := accountsProvider(t, pool, opts...)
	r := bindLabelledAccounts(t, p, nil, quarry.Writable(), quarry.Includable())
	checked(t, r)
	return r
}

// bindLabelledAccounts binds accounts, declared with opts, and their labels
// over the account_labels pairs, related with relOpts, on p.
func bindLabelledAccounts(t *testing.T, p *quarry.Provider, opts []quarry.ResourceOption, relOpts ...quarry.RelationOption) *quarry.Resource[account] {
	t.Helper()
	accountsDef := quarry.MustDefine[account]("accounts", opts...)
	labels := quarry.MustDefine[label]("labels")
	pairs := quarry.Junction{Table: "account_labels", Source: []string{"account_id"}, Target: []string{"label_id"}}
	model := quarry.MustModel(quarry.Related(accountsDef, "labels", quarry.ManyToMany(labels, pairs, relOpts...)))
	bound := quarrytest.BindModel(t, model, p)
	r := quarry.Of(bound, accountsDef)
	return r
}

// declaredAccounts is the accounts resource on a provider over pool,
// checked against the catalog, with the database its provider runs
// requests on and the descriptor the root package declared to it, for a
// test of a write no resource sends yet.
func declaredAccounts(t *testing.T, pool *pgxpool.Pool, opts ...quarrycrdb.Option) (*quarry.Resource[account], backend.DB, *backend.Resource) {
	t.Helper()
	bp, err := quarrycrdb.NewBackend(crdbtest.Context(t), pool, opts...)
	require.NoError(t, err)
	declared := &declaredOn{DB: bp.DB}
	bp.DB = declared
	p, err := quarry.NewProvider(bp)
	require.NoError(t, err)
	r := quarry.MustNew[account](p, "accounts")
	checked(t, r)
	require.NotNil(t, declared.res, "the root package declares each resource it binds")
	return r, declared.DB, declared.res
}

// declaredOn is a provider's database that keeps the descriptor the root
// package last declared to it (backend.Declarer).
type declaredOn struct {
	backend.DB
	res *backend.Resource
}

func (d *declaredOn) Declare(res *backend.Resource) {
	d.res = res
}

// keptKeys is a write's sink: the keys of the rows handed it since it was
// last reset, and how many times it was.
type keptKeys struct {
	keys   []string
	resets int
	locked []core.Key
}

func (k *keptKeys) Inserted(_ int, rows backend.Rows) error {
	err := k.scan(rows)
	return err
}

func (k *keptKeys) Deleted(rows backend.Rows) error {
	k.keys = nil
	err := k.scan(rows)
	return err
}

func (k *keptKeys) Judge() error { return nil }

// Locked keeps the keys of the rows a delete's Lock returned, each row the
// text id alone.
func (k *keptKeys) Locked(rows backend.Rows) error {
	k.locked = nil
	for rows.Next() {
		var id string
		err := rows.Scan(&id)
		if err != nil {
			return err
		}
		k.locked = append(k.locked, core.Key{id})
	}
	err := rows.Err()
	return err
}

func (k *keptKeys) LockedKeys() ([]core.Key, error) {
	return k.locked, nil
}

func (k *keptKeys) Reset() {
	k.keys, k.locked = nil, nil
	k.resets++
}

// Keys refuses: the sink keeps its keys as text, and the inserts that
// drive it write no pairs.
func (k *keptKeys) Keys() ([]core.Key, error) {
	err := errors.New("keptKeys: the retried inserts write no pairs")
	return nil, err
}

func (k *keptKeys) RelationRows(int64) {}

// Reread refuses, as Keys does.
func (k *keptKeys) Reread(backend.Rows) error {
	err := errors.New("keptKeys: the retried inserts write no pairs")
	return err
}

func (k *keptKeys) Admitted() error {
	err := errors.New("keptKeys: the retried inserts run under no policy")
	return err
}

// scan keeps the key of each of an account's rows.
func (k *keptKeys) scan(rows backend.Rows) error {
	for rows.Next() {
		var row account
		err := rows.Scan(&row.ID, &row.Balance, &row.Version)
		if err != nil {
			return err
		}
		k.keys = append(k.keys, row.ID)
	}
	err := rows.Err()
	return err
}

func uncheckedAccounts(t *testing.T, pool *pgxpool.Pool, opts ...quarrycrdb.Option) *quarry.Resource[account] {
	t.Helper()
	p := accountsProvider(t, pool, opts...)
	accounts := quarry.MustNew[account](p, "accounts")
	return accounts
}

// accountsProvider is a provider over pool configured by opts.
func accountsProvider(t *testing.T, pool *pgxpool.Pool, opts ...quarrycrdb.Option) *quarry.Provider {
	t.Helper()
	p, err := quarrycrdb.New(crdbtest.Context(t), pool, opts...)
	require.NoError(t, err)
	return p
}

// checked checks the resources on r's provider against the catalog.
func checked(t *testing.T, r *quarry.Resource[account]) {
	t.Helper()
	err := r.Provider().Check(crdbtest.Context(t))
	require.NoError(t, err)
}

// trail is an observer that keeps each stage as it ends, in the order the
// stages end, and holds the provider to the Observer contract: each stage
// ends once, with the context its start returned, as the attempt and
// statement it started as. ended, when set, runs first, on the request's
// goroutine.
type trail struct {
	ended  func(ctx context.Context, s quarry.Stage, end quarry.StageEnd)
	mu     sync.Mutex
	stages []trailed
	starts []*started
	// faults are the ends the contract does not allow.
	faults []string
}

// trailed is a stage as it ended.
type trailed struct {
	quarry.Stage
	quarry.StageEnd
}

// started is a stage as it started, and how many times it ended.
type started struct {
	step string
	ends int
}

// startedKey keys the started stage in the context StageStart returns.
type startedKey struct{}

// step is a stage as its attempt and its statement ("2 include labels").
func step(s quarry.Stage) string {
	text := strconv.Itoa(s.Attempt) + " " + s.Statement()
	return text
}

func (tr *trail) StageStart(ctx context.Context, s quarry.Stage) context.Context {
	st := &started{step: step(s)}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.starts = append(tr.starts, st)
	stageStart := context.WithValue(ctx, startedKey{}, st)
	return stageStart
}

func (tr *trail) StageEnd(ctx context.Context, s quarry.Stage, end quarry.StageEnd) {
	if tr.ended != nil {
		tr.ended(ctx, s, end)
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	st, ok := ctx.Value(startedKey{}).(*started)
	switch {
	case !ok:
		tr.faults = append(tr.faults, step(s)+" ended without a start")
	case st.step != step(s):
		tr.faults = append(tr.faults, step(s)+" ended a stage started as "+st.step)
	default:
		st.ends++
	}
	tr.stages = append(tr.stages, trailed{Stage: s, StageEnd: end})
}

// take is every stage kept since the last take, each as its attempt and
// its statement ("2 include labels"), and the stages themselves. It holds
// every stage started since the last take to one end, and every end to a
// start.
func (tr *trail) take(t *testing.T) ([]string, []trailed) {
	t.Helper()
	tr.mu.Lock()
	defer tr.mu.Unlock()
	faults := tr.faults
	for _, st := range tr.starts {
		if st.ends != 1 {
			faults = append(faults, st.step+" ended "+strconv.Itoa(st.ends)+" times")
		}
	}
	assert.Empty(t, faults, "each stage ends once, as it started")
	stages := tr.stages
	tr.stages, tr.starts, tr.faults = nil, nil, nil
	steps := make([]string, len(stages))
	for i, s := range stages {
		steps[i] = step(s.Stage)
	}
	return steps, stages
}

// checked takes the stages of the check accounts and labelledAccounts run
// before they return: one read of the catalog, its columns and its
// constraints in one round trip, on a connection of its own.
func (tr *trail) checked(t *testing.T) {
	t.Helper()
	steps, stages := tr.take(t)
	assert.Equal(t, []string{"1 acquire", "1 catalog", "1 constraints"}, steps, "the resources' check reads once")
	for _, s := range stages {
		assert.Equal(t, quarry.OperationCheck, s.Operation, "stage %s", step(s.Stage))
	}
}

func balancePatch(t *testing.T, r *quarry.Resource[account], balance int64) quarry.RowUpdate {
	t.Helper()
	p, err := r.ParseMergePatch([]byte(`{"balance":` + strconv.FormatInt(balance, 10) + `}`))
	require.NoError(t, err)
	update := quarry.RowUpdate{Patch: p}
	return update
}

// retries is a policy of attempts attempts that waits a millisecond at most.
func retries(attempts int) quarrycrdb.Option {
	option := quarrycrdb.Retries(quarry.RetryPolicy{MaxAttempts: attempts, Backoff: time.Millisecond, MaxBackoff: time.Millisecond})
	return option
}

// injections are the two places CockroachDB reports 40001 to an update in
// a transaction of its own, a statement and the COMMIT that refuses the
// transaction, as the session settings that inject one.
func injections() []struct{ name, setting string } {
	settings := []struct{ name, setting string }{
		{"at a statement", "inject_retry_errors_enabled"},
		{"at the commit", "inject_retry_errors_on_commit_enabled"},
	}
	return settings
}

// An update in a transaction of its own that CockroachDB aborts with 40001
// runs again from its start and succeeds within its attempts, keeping
// nothing of the aborted attempts: the counter moves once.
func TestUpdate_RetriesSerializationFailuresToSuccess(t *testing.T) {
	for _, inj := range injections() {
		t.Run(inj.name, func(t *testing.T) {
			l := newLedger(t)
			pool, injected := l.injecting(t, inj.setting)
			r := accounts(t, pool, retries(3))
			injected.arm(2)

			res, err := r.Update(t.Context(), balancePatch(t, r, 5).Patch, quarry.ByID("a"), quarry.Scope{}, quarry.Increment("version"))
			require.NoError(t, err)
			require.Len(t, res.Changed, 1)
			assert.Equal(t, account{ID: "a", Balance: 5, Version: 2}, res.Changed[0], "the result is the attempt that committed")
			assert.Equal(t, int64(3), injected.sent.begins.Load(), "two aborted attempts, then the one that committed")
			balance, version := l.balance(t, "a")
			assert.Equal(t, int64(5), balance)
			assert.Equal(t, int64(2), version, "the aborted attempts kept nothing")
		})
	}
}

// An insert and a delete in a transaction of their own that CockroachDB
// aborts with 40001 run again from their start, as an update does, and
// succeed within their attempts: each attempt run again starts from an
// empty sink, so it holds the committed attempt's rows alone, and the
// aborted attempts kept nothing.
func TestInsertAndDelete_RetrySerializationFailuresToSuccess(t *testing.T) {
	for _, inj := range injections() {
		t.Run(inj.name, func(t *testing.T) {
			l := newLedger(t)
			ctx := crdbtest.Context(t)
			pool, injected := l.injecting(t, inj.setting)
			r, db, res := declaredAccounts(t, pool, retries(3))
			catalog, err := quarrycrdb.ReadCatalog(ctx, l.pool, "accounts")
			require.NoError(t, err)

			insert := backend.InsertRequest{Resource: res, Columns: []string{"id", "balance"}, Rows: [][]any{{"c", int64(30)}, {"d", int64(40)}}, Catalog: catalog}
			inserted := &keptKeys{}
			injected.arm(2)
			err = db.Insert(ctx, insert, inserted)
			require.NoError(t, err)
			assert.Equal(t, int64(3), injected.sent.begins.Load(), "two aborted attempts, then the one that committed")
			assert.Equal(t, 2, inserted.resets)
			assert.ElementsMatch(t, []string{"c", "d"}, inserted.keys)
			assert.Equal(t, []string{"a", "b", "c", "d"}, l.ids(t))

			target, err := r.ParseFilterMap(map[string]any{"id": map[string]any{"$in": []string{"c", "d"}}})
			require.NoError(t, err)
			remove := backend.DeleteRequest{Resource: res, Where: target.AST(), Keys: []core.Key{{"c"}, {"d"}}, Catalog: catalog}
			deleted := &keptKeys{}
			injected.arm(2)
			err = db.Delete(ctx, remove, deleted)
			require.NoError(t, err)
			assert.Equal(t, int64(3), injected.sent.begins.Load(), "two aborted attempts, then the one that committed")
			assert.Equal(t, 2, deleted.resets)
			assert.ElementsMatch(t, []string{"c", "d"}, deleted.keys)
			assert.Equal(t, []string{"a", "b"}, l.ids(t))
		})
	}
}

// An update that changes relation memberships runs again from its start
// too: the pairs are the committed attempt's alone, and RelationRows counts
// that attempt's deletes and inserts, not the aborted attempts'.
func TestUpdate_RetriesRelationMembershipPatches(t *testing.T) {
	for _, inj := range injections() {
		t.Run(inj.name, func(t *testing.T) {
			l := newLedger(t)
			pool, injected := l.injecting(t, inj.setting)
			r := labelledAccounts(t, pool, retries(3))
			p, err := r.ParsePatch([]byte(`[{"op":"replace","path":"/balance","value":7},{"op":"replace","path":"/labels","value":["blue"]}]`))
			require.NoError(t, err)
			injected.arm(2)

			res, err := r.Update(t.Context(), p, quarry.ByID("a"), quarry.Scope{}, quarry.Increment("version"))
			require.NoError(t, err)
			assert.Equal(t, int64(3), injected.sent.begins.Load(), "two aborted attempts, then the one that committed")
			assert.Equal(t, []account{{ID: "a", Balance: 7, Version: 2}}, res.Changed)
			assert.Equal(t, int64(2), res.RelationRows, "the committed attempt's delete of red and insert of blue")
			assert.Equal(t, []string{"blue"}, l.labelsOf(t, "a"))
			_, version := l.balance(t, "a")
			assert.Equal(t, int64(2), version)
		})
	}
}

// A create runs again from its start as an update does: each attempt
// starts from an empty result, so Create returns the committed attempt's
// rows, and RelationRows counts that attempt's pairs alone.
func TestCreate_RetriesSerializationFailuresToSuccess(t *testing.T) {
	for _, inj := range injections() {
		t.Run(inj.name, func(t *testing.T) {
			l := newLedger(t)
			pool, injected := l.injecting(t, inj.setting)
			p, err := quarrycrdb.New(crdbtest.Context(t), pool, retries(3))
			require.NoError(t, err)
			r := bindLabelledAccounts(t, p, []quarry.ResourceOption{quarry.DatabaseDefault("version")}, quarry.Writable())
			checked(t, r)
			rows, err := r.ParseCreateBatch([]byte(`[{"id":"c","balance":30,"labels":["blue","red"]},{"id":"d","balance":40}]`))
			require.NoError(t, err)
			injected.arm(2)

			res, err := r.Create(t.Context(), rows, quarry.Scope{})
			require.NoError(t, err)
			assert.Equal(t, int64(3), injected.sent.begins.Load(), "two aborted attempts, then the one that committed")
			assert.Equal(t, []account{{ID: "c", Balance: 30, Version: 1}, {ID: "d", Balance: 40, Version: 1}}, res.Created)
			assert.Equal(t, int64(2), res.RelationRows, "the committed attempt's pairs")
			assert.Equal(t, []string{"blue", "red"}, l.labelsOf(t, "c"))
			assert.Equal(t, []string{"a", "b", "c", "d"}, l.ids(t))
		})
	}
}

// An update batch retries as an update does.
func TestUpdateBatch_RetriesSerializationFailuresToSuccess(t *testing.T) {
	for _, inj := range injections() {
		t.Run(inj.name, func(t *testing.T) {
			l := newLedger(t)
			pool, injected := l.injecting(t, inj.setting)
			r := accounts(t, pool, retries(2))
			a, b := balancePatch(t, r, 1), balancePatch(t, r, 2)
			a.Key, b.Key = quarry.Key{"a"}, quarry.Key{"b"}
			injected.arm(1)

			res, err := r.UpdateBatch(t.Context(), []quarry.RowUpdate{a, b}, quarry.Scope{}, quarry.Increment("version"))
			require.NoError(t, err)
			assert.Len(t, res.Changed, 2)
			assert.Equal(t, int64(2), injected.sent.begins.Load(), "an aborted attempt, then the one that committed")
			for id, want := range map[string]int64{"a": 1, "b": 2} {
				balance, version := l.balance(t, id)
				assert.Equal(t, want, balance)
				assert.Equal(t, int64(2), version)
			}
		})
	}
}

// An observer sees each attempt of a retried update under its number, from
// its acquire to its end: the aborted attempt's stages end with its
// failure, quarry.ErrSerialization, and the next attempt's start afresh on a
// connection and in a transaction of its own.
func TestUpdate_RetriesReportEachAttemptsStages(t *testing.T) {
	for _, tc := range []struct {
		name, setting string
		steps         []string
		failed        string
	}{
		{
			name:    "at a statement",
			setting: "inject_retry_errors_enabled",
			steps:   []string{"1 acquire", "1 begin", "1 owner", "1 rollback", "2 acquire", "2 begin", "2 owner", "2 commit"},
			failed:  "1 owner",
		},
		{
			name:    "at the commit",
			setting: "inject_retry_errors_on_commit_enabled",
			steps:   []string{"1 acquire", "1 begin", "1 owner", "1 commit", "2 acquire", "2 begin", "2 owner", "2 commit"},
			failed:  "1 commit",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLedger(t)
			pool, injected := l.injecting(t, tc.setting)
			tr := &trail{}
			r := accounts(t, pool, retries(2), quarrycrdb.Observer(tr))
			tr.checked(t)
			injected.arm(1)

			res, err := r.Update(t.Context(), balancePatch(t, r, 5).Patch, quarry.ByID("a"), quarry.Scope{}, quarry.Increment("version"))
			require.NoError(t, err)
			assert.Equal(t, []account{{ID: "a", Balance: 5, Version: 2}}, res.Changed)
			steps, stages := tr.take(t)
			assert.Equal(t, tc.steps, steps)
			for i, s := range stages {
				assert.Equal(t, quarry.OperationUpdate, s.Operation)
				assert.Equal(t, "accounts", s.Table)
				if steps[i] != tc.failed {
					require.NoError(t, s.Err, "stage %s", steps[i])
					continue
				}
				require.ErrorIs(t, s.Err, quarry.ErrSerialization)
				_, named := errors.AsType[*quarry.StatementError](s.Err)
				assert.False(t, named, "a stage's end is its cause")
			}
		})
	}
}

// requireExhausted checks err is the last of attempts aborted attempts:
// quarry.ErrSerialization, saying how many ran, CockroachDB's 40001 under
// it.
func requireExhausted(t *testing.T, err error, attempts int) {
	t.Helper()
	require.ErrorIs(t, err, quarry.ErrSerialization)
	require.ErrorContains(t, err, "quarrycrdb: "+strconv.Itoa(attempts)+" attempts: quarry: accounts: ")
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	require.True(t, ok, "the database's error is under the sentinel: %v", err)
	assert.Equal(t, "40001", pgErr.Code)
}

// An update whose every attempt CockroachDB aborts fails after its last
// attempt, and writes nothing.
func TestUpdate_StopsAtItsAttempts(t *testing.T) {
	l := newLedger(t)
	pool, injected := l.injecting(t, "inject_retry_errors_enabled")
	r := accounts(t, pool, retries(3))
	injected.arm(1000)

	_, err := r.Update(t.Context(), balancePatch(t, r, 5).Patch, quarry.ByID("a"), quarry.Scope{}, quarry.Increment("version"))
	requireExhausted(t, err, 3)
	assert.Equal(t, int64(3), injected.sent.begins.Load())
	balance, version := l.balance(t, "a")
	assert.Equal(t, int64(10), balance)
	assert.Equal(t, int64(1), version)
}

// An update batch whose every attempt CockroachDB aborts fails as an
// update does, and writes none of its rows.
func TestUpdateBatch_StopsAtItsAttempts(t *testing.T) {
	l := newLedger(t)
	pool, injected := l.injecting(t, "inject_retry_errors_on_commit_enabled")
	r := accounts(t, pool, retries(2))
	a, b := balancePatch(t, r, 1), balancePatch(t, r, 2)
	a.Key, b.Key = quarry.Key{"a"}, quarry.Key{"b"}
	injected.arm(1000)

	_, err := r.UpdateBatch(t.Context(), []quarry.RowUpdate{a, b}, quarry.Scope{}, quarry.Increment("version"))
	requireExhausted(t, err, 2)
	assert.Equal(t, int64(2), injected.sent.begins.Load())
	for id, want := range map[string]int64{"a": 10, "b": 20} {
		balance, version := l.balance(t, id)
		assert.Equal(t, want, balance)
		assert.Equal(t, int64(1), version)
	}
}

// An update in a caller's transaction that has already read, which
// CockroachDB aborts with 40001, is run once and returns
// quarry.ErrSerialization. The savepoint recovers nothing: CockroachDB
// refuses ROLLBACK TO SAVEPOINT after a transaction restart, the error says
// so, and the transaction is aborted, its COMMIT a rollback. The caller
// runs the whole transaction again, which succeeds.
func TestUpdate_InTheCallersTransactionReturnsTheSentinel(t *testing.T) {
	l := newLedger(t)
	config := l.config.Copy()
	sent := &statements{}
	config.ConnConfig.Tracer = sent
	pool, err := pgxpool.NewWithConfig(crdbtest.Context(t), config)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	r := accounts(t, pool)
	ctx := crdbtest.Context(t)

	// The caller reads the row, another transaction writes it and commits,
	// and the caller's update of it can no longer serialize after its read.
	transfer := func(conflict bool) (*quarry.UpdateResult[account], pgx.Tx, error) {
		tx, err := pool.Begin(ctx)
		require.NoError(t, err)
		var before int64
		require.NoError(t, tx.QueryRow(ctx, `SELECT balance FROM accounts WHERE id = 'a'`).Scan(&before))
		if conflict {
			_, err = l.pool.Exec(ctx, `UPDATE accounts SET balance = 99 WHERE id = 'a'`)
			require.NoError(t, err)
		}
		scoped, err := r.In(quarrycrdb.Tx(tx))
		require.NoError(t, err)
		res, err := scoped.Update(ctx, balancePatch(t, scoped, before+1).Patch, quarry.ByID("a"), quarry.Scope{}, quarry.Increment("version"))
		updateResult := &res
		return updateResult, tx, err
	}

	_, tx, err := transfer(true)
	require.ErrorIs(t, err, quarry.ErrSerialization)
	require.ErrorContains(t, err, "quarry: accounts: rollback to savepoint: ")
	require.ErrorContains(t, err, "cannot rollback to savepoint after a transaction restart")
	assert.Equal(t, int64(1), sent.savepoints.Load(), "the update ran once")
	_, err = tx.Exec(ctx, `SELECT 1`)
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, "25P02", pgErr.Code, "the caller's transaction is aborted")
	require.ErrorIs(t, tx.Commit(ctx), pgx.ErrTxCommitRollback)

	res, tx, err := transfer(false)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
	require.Len(t, res.Changed, 1)
	balance, version := l.balance(t, "a")
	assert.Equal(t, int64(100), balance, "the run again read the other transaction's write")
	assert.Equal(t, int64(2), version)
}

// An update that is the first statement of a caller's transaction, which
// CockroachDB aborts with 40001, is run once and returns
// quarry.ErrSerialization, but the savepoint it took before anything was
// read or written recovers the transaction: CockroachDB restarts it there,
// the rollback to the savepoint succeeds, the error joins no refusal, and
// the transaction stays usable. The caller may run the update again in it,
// and commit.
func TestUpdate_FirstInTheCallersTransactionRecoversAtItsSavepoint(t *testing.T) {
	l := newLedger(t)
	pool, injected := l.injecting(t, "inject_retry_errors_enabled")
	r := accounts(t, pool)
	ctx := crdbtest.Context(t)
	injected.arm(1)
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	scoped, err := r.In(quarrycrdb.Tx(tx))
	require.NoError(t, err)

	_, err = scoped.Update(ctx, balancePatch(t, scoped, 5).Patch, quarry.ByID("a"), quarry.Scope{}, quarry.Increment("version"))
	require.ErrorIs(t, err, quarry.ErrSerialization)
	assert.NotContains(t, err.Error(), "rollback to savepoint", "the rollback to the savepoint succeeded")
	assert.Equal(t, int64(1), injected.sent.savepoints.Load(), "the update ran once")

	// The injection is the session's, so the transaction turns it off before
	// it runs anything else.
	_, err = tx.Exec(ctx, `SET inject_retry_errors_enabled = false`)
	require.NoError(t, err)
	res, err := scoped.Update(ctx, balancePatch(t, scoped, 6).Patch, quarry.ByID("a"), quarry.Scope{}, quarry.Increment("version"))
	require.NoError(t, err, "the transaction is usable")
	assert.Equal(t, []account{{ID: "a", Balance: 6, Version: 2}}, res.Changed, "the aborted run kept nothing")
	require.NoError(t, tx.Commit(ctx))
	balance, version := l.balance(t, "a")
	assert.Equal(t, int64(6), balance)
	assert.Equal(t, int64(2), version)
}
