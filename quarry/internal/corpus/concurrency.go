//go:build integration

package corpus

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
	"github.com/ashtonian/pkg/quarry/patch"
)

// The cases of optimistic and pessimistic concurrency: a version column
// every write moves (quarry.VersionColumn), a get that locks its rows
// (quarry.ForUpdate), and a transaction run again when the database aborts
// it to keep transactions serializable (Provider.Transact).

// gadgetsOf binds gadgets, declared with opts, to a fresh gadgets database
// on b.
func gadgetsOf(t *testing.T, b sqlBackend, opts ...quarry.ResourceOption) (*quarry.Resource[quarrytest.Gadget], *quarry.Provider) {
	t.Helper()
	provider, _ := loadGadgets(t, b)
	r, err := gadgetDefinition(opts...).Bind(provider)
	require.NoError(t, err)
	return r, provider
}

// gadgetPatch is body, a merge patch of gadgets.
func gadgetPatch(t *testing.T, r *quarry.Resource[quarrytest.Gadget], body string) *patch.ParsedPatch {
	t.Helper()
	parsed, err := r.ParseMergePatch([]byte(body))
	require.NoError(t, err)
	return parsed
}

// gadget is the row of id as t1 reads it.
func gadget(t *testing.T, r *quarry.Resource[quarrytest.Gadget], id string) quarrytest.Gadget {
	t.Helper()
	row, err := r.Get(t.Context(), nil, quarry.Key{id}, quarry.Scope{Tenant: "t1"})
	require.NoError(t, err)
	return row.Item
}

// versionMovesWithEachWrite: a created row's version is 1, and each write
// that changes a row moves it one up: an update or replace that writes its
// columns, a batch's row, and a membership change on its own, which moves
// only the owners whose pairs it changed; a write that changes both moves
// it once. A row a SkipUnchanged write leaves, and a membership change
// that changes no pair, keep their version. No call increments or stamps
// the column: it is quarry's.
func versionMovesWithEachWrite(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		r, _ := gadgetsOf(t, b, quarry.VersionColumn("version"))
		ctx := t.Context()
		t1 := quarry.Scope{Tenant: "t1"}
		version := func(t *testing.T, id string) int64 {
			t.Helper()
			v := gadget(t, r, id).Version
			return v
		}

		row, err := r.ParseCreate([]byte(`{"id":"g9","name":"nine","rank":1}`))
		require.NoError(t, err)
		created, err := r.Create(ctx, []*quarry.CreateRequest{row}, t1)
		require.NoError(t, err)
		require.Len(t, created.Created, 1)
		assert.Equal(t, int64(1), created.Created[0].Version, "a created row's version is 1")

		res, err := r.Update(ctx, gadgetPatch(t, r, `{"name":"renamed"}`), quarry.ByID("g1"), t1)
		require.NoError(t, err)
		require.Len(t, res.Changed, 1)
		assert.Equal(t, int64(2), res.Changed[0].Version, "an update that writes a column")

		res, err = r.Update(ctx, gadgetPatch(t, r, `{"name":"renamed"}`), quarry.ByID("g1"), t1, quarry.SkipUnchanged())
		require.NoError(t, err)
		require.Len(t, res.Unchanged, 1)
		assert.Equal(t, int64(2), res.Unchanged[0].Version, "a row SkipUnchanged leaves")

		res, err = r.Update(ctx, gadgetPatch(t, r, `{"tags":["red","blue"]}`), quarry.ByID("g1"), t1)
		require.NoError(t, err)
		require.Len(t, res.Changed, 1, "a membership change changes the row")
		assert.Empty(t, res.Unchanged)
		assert.Equal(t, int64(3), res.Changed[0].Version, "a membership change on its own")

		res, err = r.Update(ctx, gadgetPatch(t, r, `{"tags":["red","blue"]}`), quarry.ByIDs("g1", "g2"), t1)
		require.NoError(t, err)
		assert.Equal(t, []string{"g2"}, sortedIDs(res.Changed, gadgetID), "only the owner whose pairs changed")
		assert.Equal(t, []string{"g1"}, sortedIDs(res.Unchanged, gadgetID))
		assert.Equal(t, int64(3), version(t, "g1"), "no pair changed")
		assert.Equal(t, int64(2), version(t, "g2"))

		res, err = r.Update(ctx, gadgetPatch(t, r, `{"name":"both","tags":["red"]}`), quarry.ByID("g1"), t1)
		require.NoError(t, err)
		require.Len(t, res.Changed, 1)
		assert.Equal(t, int64(4), res.Changed[0].Version, "columns and pairs move it once")

		batch, err := r.UpdateBatch(ctx, []quarry.RowUpdate{
			{Key: quarry.Key{"g1"}, Patch: gadgetPatch(t, r, `{"name":"batched"}`)},
			{Key: quarry.Key{"g2"}, Patch: gadgetPatch(t, r, `{"name":"batched"}`)},
		}, t1)
		require.NoError(t, err)
		assert.Equal(t, []string{"g1", "g2"}, sortedIDs(batch.Changed, gadgetID))
		assert.Equal(t, int64(5), version(t, "g1"))
		assert.Equal(t, int64(3), version(t, "g2"))

		put, err := r.ParseReplace([]byte(`{"name":"replaced","rank":1,"tags":["red"]}`))
		require.NoError(t, err)
		replaced, err := r.Replace(ctx, put, quarry.Key{"g1"}, t1)
		require.NoError(t, err)
		require.Len(t, replaced.Changed, 1)
		assert.Equal(t, int64(6), replaced.Changed[0].Version, "a replace")
		replaced, err = r.Replace(ctx, put, quarry.Key{"g1"}, t1, quarry.SkipUnchanged())
		require.NoError(t, err)
		require.Len(t, replaced.Unchanged, 1)
		assert.Equal(t, int64(6), replaced.Unchanged[0].Version, "a replace that changes nothing")

		for _, opt := range []quarry.UpdateOption{quarry.Increment("version"), quarry.Stamp("version", createClock)} {
			_, err = r.Update(ctx, gadgetPatch(t, r, `{"name":"forced"}`), quarry.ByID("g1"), t1, opt)
			require.ErrorContains(t, err, "version")
		}
		assert.Equal(t, int64(6), version(t, "g1"))
	})
}

// forUpdateLocksTheRows: a get with ForUpdate is a locking read, served
// only in a transaction (Resource.In): outside one it is ErrNoTransaction,
// and nothing is read.
func forUpdateLocksTheRows(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		r, p := gadgetsOf(t, b)
		ctx := t.Context()
		t1 := quarry.Scope{Tenant: "t1"}
		_, err := r.Get(ctx, nil, quarry.Key{"g1"}, t1, quarry.ForUpdate())
		require.ErrorIs(t, err, quarry.ErrNoTransaction)

		tx, err := p.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		in, err := r.In(tx)
		require.NoError(t, err)
		row, err := in.Get(ctx, nil, quarry.Key{"g1"}, t1, quarry.ForUpdate())
		require.NoError(t, err)
		assert.Equal(t, "one", row.Item.Name)
	})
}

// forUpdateHoldsOtherWriters: on PostgreSQL and CockroachDB, where a
// plain read takes no lock, a row a transaction read with ForUpdate holds
// another transaction's write of it until the first ends: a write of its
// columns, and a change of its memberships alone, since the owner row is
// the lock unit of its pairs. A row it read without ForUpdate holds
// neither. (SQLite and memory hold every other writer off for a write
// transaction's life.)
func forUpdateHoldsOtherWriters(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, db := loadGadgets(t, b)
		r, err := gadgetDefinition().Bind(p)
		require.NoError(t, err)
		ctx := t.Context()
		t1 := quarry.Scope{Tenant: "t1"}
		stored := func() string {
			row := gadget(t, r, "g1")
			pairs := fmt.Sprint(tagPairs(t, b, db))
			state := row.Name + " " + pairs
			return state
		}
		writes := []struct {
			name  string
			patch *patch.ParsedPatch
		}{
			{"columns", gadgetPatch(t, r, `{"name":"concurrent"}`)},
			{"memberships", gadgetPatch(t, r, `{"tags":["blue"]}`)},
		}
		for _, write := range writes {
			for _, locks := range []bool{true, false} {
				before := stored()
				tx, err := p.Begin(ctx)
				require.NoError(t, err)
				in, err := r.In(tx)
				require.NoError(t, err)
				var opts []quarry.GetOption
				if locks {
					opts = append(opts, quarry.ForUpdate())
				}
				_, err = in.Get(ctx, nil, quarry.Key{"g1"}, t1, opts...)
				require.NoError(t, err)
				bounded, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
				_, err = r.Update(bounded, write.patch, quarry.ByID("g1"), t1)
				waited := bounded.Err()
				cancel()
				require.NoError(t, tx.Rollback(ctx))
				if locks {
					require.Error(t, err, "the %s write waits for the lock", write.name)
					require.ErrorIs(t, waited, context.DeadlineExceeded, "the %s write waits for the lock: %v", write.name, err)
					assert.Equal(t, before, stored(), "the %s write kept nothing", write.name)
					continue
				}
				require.NoError(t, err, "a plain read holds no %s writer", write.name)
				assert.NotEqual(t, before, stored(), "the %s write changed the row", write.name)
			}
		}
	})
}

// transactCommitsOrRollsBack: Provider.Transact commits what fn writes in
// its transaction; fn's error rolls it back and is Transact's; a panic in
// fn rolls it back and panics on, and the provider serves the next write.
func transactCommitsOrRollsBack(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		r, p := gadgetsOf(t, b)
		ctx := t.Context()
		t1 := quarry.Scope{Tenant: "t1"}
		renameIn := func(ctx context.Context, tx *quarry.Tx, name string) error {
			in, err := r.In(tx)
			if err != nil {
				return err
			}
			row, err := in.Get(ctx, nil, quarry.Key{"g1"}, t1, quarry.ForUpdate())
			if err != nil {
				return err
			}
			body := fmt.Sprintf(`{"name":%q}`, row.Item.Name+" "+name)
			_, err = in.Update(ctx, gadgetPatch(t, r, body), quarry.ByID("g1"), t1)
			return err
		}

		err := p.Transact(ctx, func(ctx context.Context, tx *quarry.Tx) error {
			err := renameIn(ctx, tx, "committed")
			return err
		})
		require.NoError(t, err)
		assert.Equal(t, "one committed", gadget(t, r, "g1").Name)

		errStop := errors.New("stop")
		err = p.Transact(ctx, func(ctx context.Context, tx *quarry.Tx) error {
			err := renameIn(ctx, tx, "rolled back")
			require.NoError(t, err)
			return errStop
		})
		require.ErrorIs(t, err, errStop)
		assert.Equal(t, "one committed", gadget(t, r, "g1").Name, "fn's error rolls back")

		assert.PanicsWithValue(t, "boom", func() {
			_ = p.Transact(ctx, func(ctx context.Context, tx *quarry.Tx) error {
				err := renameIn(ctx, tx, "panicked")
				require.NoError(t, err)
				panic("boom")
			})
		})
		assert.Equal(t, "one committed", gadget(t, r, "g1").Name, "a panic rolls back")
		_, err = r.Update(ctx, gadgetPatch(t, r, `{"name":"after"}`), quarry.ByID("g2"), t1)
		require.NoError(t, err, "the provider serves the next write")
	})
}

// transactRunsAgainOnlyWhereThePolicyDoes: an attempt that fails with
// ErrSerialization runs again from fn's start where the provider runs its
// own transactions again (CockroachDB's retry policy), and fails Transact
// everywhere else; one whose commit outcome is unknown (ErrCommitUnknown)
// is never run again.
func transactRunsAgainOnlyWhereThePolicyDoes(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		_, p := gadgetsOf(t, b)
		ctx := t.Context()
		retries := b.engine == Cockroach
		for _, tc := range []struct {
			name  string
			fail  error
			again bool
		}{
			{"a serialization failure", fmt.Errorf("aborted: %w", quarry.ErrSerialization), retries},
			{"an unknown commit", errors.Join(quarry.ErrSerialization, quarry.ErrCommitUnknown), false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				attempts := 0
				err := p.Transact(ctx, func(context.Context, *quarry.Tx) error {
					attempts++
					if attempts == 1 {
						return tc.fail
					}
					return nil
				})
				if tc.again {
					require.NoError(t, err)
					assert.Equal(t, 2, attempts)
					return
				}
				require.ErrorIs(t, err, quarry.ErrSerialization)
				assert.Equal(t, 1, attempts)
			})
		}
	})
}

// transactRunsAgainAfterALostRace: on CockroachDB a read-modify-write
// whose row another transaction wrote and committed between its read and
// its write is aborted (40001), and Transact runs it again from its read,
// so neither write is lost. Each run's stages, the begin and every request
// in it, report its attempt.
func transactRunsAgainAfterALostRace(t *testing.T, engine Engine) {
	recorder := &stageRecorder{}
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		r, p := gadgetsOf(t, b)
		ctx := t.Context()
		t1 := quarry.Scope{Tenant: "t1"}
		recorder.take(t)
		attempts := 0
		err := p.Transact(ctx, func(ctx context.Context, tx *quarry.Tx) error {
			attempts++
			in, err := r.In(tx)
			if err != nil {
				return err
			}
			row, err := in.Get(ctx, nil, quarry.Key{"g1"}, t1)
			if err != nil {
				return err
			}
			if attempts == 1 {
				_, err = r.Update(ctx, gadgetPatch(t, r, `{"rank":11}`), quarry.ByID("g1"), t1)
				require.NoError(t, err, "the other transaction")
			}
			body := fmt.Sprintf(`{"rank":%d}`, row.Item.Rank+1)
			_, err = in.Update(ctx, gadgetPatch(t, r, body), quarry.ByID("g1"), t1)
			return err
		})
		require.NoError(t, err)
		assert.Equal(t, 2, attempts, "the attempt that lost the race runs again")
		stages := recorder.take(t)
		var begins []int
		second := -1
		for i, s := range stages {
			if s.Operation != quarry.OperationTransaction || s.Name != quarry.StageBegin {
				continue
			}
			begins = append(begins, s.Attempt)
			if s.Attempt == 2 {
				second = i
			}
		}
		assert.Equal(t, []int{1, 2}, begins, "each run begins as its attempt")
		require.GreaterOrEqual(t, second, 0, "the second run began")
		for _, s := range stages[second:] {
			assert.Equal(t, 2, s.Attempt, "stage %s %s of the second run", s.Operation, s.Statement())
		}
		assert.Equal(t, int64(12), gadget(t, r, "g1").Rank, "neither write is lost")
	}, observing(recorder))
}
