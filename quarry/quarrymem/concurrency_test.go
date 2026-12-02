//go:build unit || concurrency

package quarrymem_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/patch"
	"github.com/ashtonian/pkg/quarry/quarrymem"
)

// member is a row of a table whose rows come in pairs, 2k and 2k+1, one
// in group a and the other in b: every batch that writes a pair writes
// both, so a state any read sees holds as many a as b.
type member struct {
	ID    int64             `json:"id"    db:"id"    quarry:"filter,sort"`
	Group string            `json:"group" db:"group" quarry:"filter,patch,facet" facet:"terms"`
	Attrs map[string]string `json:"attrs" db:"attrs" quarry:"patch"`
}

const (
	memberPairs   = 32
	memberWriters = 4
	memberReaders = 4
	memberRounds  = 200
)

// openMembers opens a database holding the pairs, and the resource on it,
// whose patches may write members of attrs.
func openMembers(t *testing.T) (*quarrymem.Database, *quarry.Resource[member]) {
	t.Helper()
	db, err := quarrymem.Open(t.Context(), quarrymem.Config{MaxRows: 1000})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	r, err := quarry.New[member](db.Provider(), "members", quarry.PageSize(2*memberPairs, 2*memberPairs),
		quarry.CustomizeSchemas(func(s quarry.Schemas) error {
			addPathErr := s.Patch.AddPath("/attrs/*", &patch.PathSchema{
				AllowedOps: []patch.PatchOp{patch.PatchOpReplace, patch.PatchOpRemove},
				DataType:   core.FieldTypeString, SQLColumn: "attrs",
			})
			return addPathErr
		}))
	require.NoError(t, err)
	rows := make([]quarrymem.Row, 0, 2*memberPairs)
	for k := range memberPairs {
		rows = append(rows,
			quarrymem.Row{"id": int64(2 * k), "group": "a", "attrs": map[string]string{}},
			quarrymem.Row{"id": int64(2*k + 1), "group": "b", "attrs": map[string]string{}})
	}
	require.NoError(t, db.Put(t.Context(), "members", rows...))
	return db, r
}

// groupPatches are the patches that move a row to group a and to b.
func groupPatches(t *testing.T, r *quarry.Resource[member]) map[string]*patch.ParsedPatch {
	t.Helper()
	patches := map[string]*patch.ParsedPatch{}
	for _, group := range []string{"a", "b"} {
		p, err := r.ParseMergePatch([]byte(`{"group":"` + group + `"}`))
		require.NoError(t, err)
		patches[group] = p
	}
	return patches
}

// swap is the batch that moves pair k's rows: 2k to first, 2k+1 to the
// other group.
func swap(patches map[string]*patch.ParsedPatch, k int, first string) []quarry.RowUpdate {
	second := map[string]string{"a": "b", "b": "a"}[first]
	updates := []quarry.RowUpdate{
		{Key: quarry.Key{int64(2 * k)}, Patch: patches[first]},
		{Key: quarry.Key{int64(2*k + 1)}, Patch: patches[second]},
	}
	return updates
}

// checkOneState lists every row with its count and facets, under opts, and
// reports whether they read one state that holds the invariant: as many
// rows in a as in b, by the page, the facet and the count alike.
func checkOneState(ctx context.Context, r *quarry.Resource[member], opts ...quarry.ListOption) error {
	req, err := r.ParseListInput(quarry.ListInput{PageSize: 2 * memberPairs, IncludeTotal: true, Facets: []string{"group"}})
	if err != nil {
		return err
	}
	page, err := r.List(ctx, req, quarry.Scope{}, opts...)
	if err != nil {
		return err
	}
	tally := map[string]int64{}
	for _, m := range page.Items {
		tally[m.Group]++
	}
	faceted := map[string]int64{}
	for _, b := range page.Facets["group"] {
		faceted[b.Key] = b.Count
	}
	want := map[string]int64{"a": memberPairs, "b": memberPairs}
	switch {
	case page.PageInfo.TotalCount == nil || *page.PageInfo.TotalCount != 2*memberPairs:
		err = fmt.Errorf("count %v, want %d", page.PageInfo.TotalCount, 2*memberPairs)
		return err
	case !maps.Equal(tally, want):
		err = fmt.Errorf("page holds %v, want %v", tally, want)
		return err
	case !maps.Equal(faceted, want):
		err = fmt.Errorf("facets hold %v, want %v", faceted, want)
		return err
	}
	return nil
}

// A list's page, count and facets read one published state, whatever
// commits meanwhile, whether or not it asks for one (quarry.OneSnapshot):
// batches that each move both rows of a pair are seen whole or not at all.
func TestConcurrentUpdates_ListsReadOneState(t *testing.T) {
	_, r := openMembers(t)
	ctx := t.Context()
	patches := groupPatches(t, r)
	var workers sync.WaitGroup
	for w := range memberWriters {
		workers.Go(func() {
			for i := range memberRounds {
				first := []string{"a", "b"}[(w+i)%2]
				_, err := r.UpdateBatch(ctx, swap(patches, (w*memberRounds+i)%memberPairs, first), quarry.Scope{}, quarry.UpdateBatchLimits{})
				if err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	for reader := range memberReaders {
		var opts []quarry.ListOption
		if reader%2 == 1 {
			opts = append(opts, quarry.OneSnapshot())
		}
		workers.Go(func() {
			for range memberRounds {
				err := checkOneState(ctx, r, opts...)
				if err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	workers.Wait()
	require.NoError(t, checkOneState(ctx, r))
}

// An update that fails leaves the store as it was, while other updates
// commit around it: no read ever sees a row it would have written, and
// every update that succeeded is kept.
func TestConcurrentUpdates_AFailedUpdateWritesNothing(t *testing.T) {
	_, r := openMembers(t)
	ctx := t.Context()
	patches := groupPatches(t, r)
	// Every row's attrs lacks "missing", so the remove fails on the first
	// target, after the replace of group would have written it.
	failing, err := r.ParsePatch([]byte(`[{"op":"replace","path":"/group","value":"never"},{"op":"remove","path":"/attrs/missing"}]`))
	require.NoError(t, err)
	var workers sync.WaitGroup
	for w := range memberWriters {
		workers.Go(func() {
			for i := range memberRounds {
				_, err := r.Update(ctx, failing, quarry.ByIDs(int64(2*w), int64(2*w+1)), quarry.Scope{})
				if err == nil {
					t.Error("the update that removes a missing member succeeded")
					return
				}
				_, err = r.UpdateBatch(ctx, swap(patches, w, []string{"a", "b"}[i%2]), quarry.Scope{}, quarry.UpdateBatchLimits{})
				if err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	never, err := r.ParseListInput(quarry.ListInput{Filter: `{"group":"never"}`, IncludeTotal: true})
	require.NoError(t, err)
	workers.Go(func() {
		for range memberRounds {
			page, err := r.List(ctx, never, quarry.Scope{})
			if err != nil {
				t.Error(err)
				return
			}
			if *page.PageInfo.TotalCount != 0 {
				t.Errorf("a read saw %d rows the failed update would have written", *page.PageInfo.TotalCount)
				return
			}
		}
	})
	workers.Wait()
	require.NoError(t, checkOneState(ctx, r))
	last := []string{"a", "b"}[(memberRounds-1)%2]
	for w := range memberWriters {
		assert.Equal(t, last, groupOf(t, r, int64(2*w)), "the last swap of pair %d is kept", w)
	}
}

// groupOf is the group of row id.
func groupOf(t *testing.T, r *quarry.Resource[member], id int64) string {
	t.Helper()
	req, err := r.ParseListInput(quarry.ListInput{Filter: `{"id":` + strconv.FormatInt(id, 10) + `}`})
	require.NoError(t, err)
	page, err := r.List(t.Context(), req, quarry.Scope{})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	group := page.Items[0].Group
	return group
}

// A write waits for the writer under its own context: cancelled while a
// transaction holds the writer, it returns the cancellation and writes
// nothing, and the transaction goes on to commit.
func TestWriterWait_EndsWithItsContext(t *testing.T) {
	db, r := openMembers(t)
	txn, err := db.Begin(t.Context())
	require.NoError(t, err)
	require.NoError(t, txn.Put(t.Context(), "members", quarrymem.Row{"id": int64(0), "group": "b", "attrs": map[string]string{}},
		quarrymem.Row{"id": int64(1), "group": "a", "attrs": map[string]string{}}))

	p, err := r.ParseMergePatch([]byte(`{"group":"c"}`))
	require.NoError(t, err)
	waiting, cancel := context.WithCancel(t.Context())
	var workers sync.WaitGroup
	results := make(chan error, memberWriters+1)
	for w := range memberWriters {
		workers.Go(func() {
			_, err := r.Update(waiting, p, quarry.ByID(int64(2*w)), quarry.Scope{})
			results <- err
		})
	}
	workers.Go(func() { results <- db.Put(waiting, "members", quarrymem.Row{"id": int64(99), "group": "c"}) })
	cancel()
	workers.Wait()
	close(results)
	for err := range results {
		require.ErrorIs(t, err, context.Canceled)
		require.ErrorContains(t, err, "quarrymem: waiting for the writer")
	}

	require.NoError(t, txn.Commit(t.Context()))
	require.NoError(t, checkOneState(t.Context(), r), "no waiter wrote")
	assert.Equal(t, "b", groupOf(t, r, 0), "the transaction's swap is kept")
}

// putSwapped puts pair k's rows into the transaction with row 2k in group
// first: the transaction's own write of the pair, which keeps as many rows
// in a as in b.
func putSwapped(ctx context.Context, txn *quarrymem.Txn, k int, first string) error {
	second := map[string]string{"a": "b", "b": "a"}[first]
	err := txn.Put(ctx, "members",
		quarrymem.Row{"id": int64(2 * k), "group": first, "attrs": map[string]string{}},
		quarrymem.Row{"id": int64(2*k + 1), "group": second, "attrs": map[string]string{}})
	return err
}

// A transaction is safe for concurrent use: its Put, the batches and lists
// resources run in it, and its Commit or Rollback run one at a time, each
// operation seeing the state the one before left. Settling it waits for
// the operation in flight, and every operation after it is ErrTxnDone.
func TestTxn_RunsConcurrentOperationsOneAtATime(t *testing.T) {
	for _, tc := range []struct {
		name   string
		settle func(*quarrymem.Txn, context.Context) error
		group  string
	}{
		{"commit", (*quarrymem.Txn).Commit, "b"},
		{"rollback", (*quarrymem.Txn).Rollback, "a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, r := openMembers(t)
			ctx := t.Context()
			patches := groupPatches(t, r)
			txn, err := db.Begin(ctx)
			require.NoError(t, err)
			require.NoError(t, putSwapped(ctx, txn, 0, "b"))
			scoped, err := r.In(quarrymem.Tx(txn))
			require.NoError(t, err)

			// Each worker runs a bounded number of rounds and the settle
			// waits for half of them, never for a worker to yield: wasip1
			// has no preemption, so a worker may run all its rounds before
			// another goroutine runs.
			var rounds atomic.Int64
			halfway := make(chan struct{})
			var workers sync.WaitGroup
			for w := range memberWriters {
				workers.Go(func() {
					for i := range memberRounds {
						// Pair 0 is the transaction's first write, which no
						// worker moves.
						k := 1 + (w*memberRounds+i)%(memberPairs-1)
						first := []string{"a", "b"}[(w+i)%2]
						_, err := scoped.UpdateBatch(ctx, swap(patches, k, first), quarry.Scope{}, quarry.UpdateBatchLimits{})
						if err == nil {
							err = putSwapped(ctx, txn, k, first)
						}
						if err == nil {
							err = checkOneState(ctx, scoped)
						}
						if errors.Is(err, quarrymem.ErrTxnDone) {
							return
						}
						if err != nil {
							t.Error(err)
							return
						}
						roundCount := rounds.Add(1)
						if roundCount == memberWriters*memberRounds/2 {
							close(halfway)
						}
					}
				})
			}
			finished := make(chan struct{})
			go func() {
				workers.Wait()
				close(finished)
			}()
			select {
			case <-halfway:
			case <-finished:
			}
			require.NoError(t, tc.settle(txn, ctx))
			<-finished

			require.ErrorIs(t, putSwapped(ctx, txn, 1, "a"), quarrymem.ErrTxnDone)
			_, err = scoped.UpdateBatch(ctx, swap(patches, 1, "a"), quarry.Scope{}, quarry.UpdateBatchLimits{})
			require.ErrorIs(t, err, quarrymem.ErrTxnDone)
			require.ErrorIs(t, checkOneState(ctx, scoped), quarrymem.ErrTxnDone)
			require.NoError(t, checkOneState(ctx, r))
			assert.Equal(t, tc.group, groupOf(t, r, 0), "the transaction's first write is kept by a commit alone")
			require.NoError(t, db.Put(ctx, "members", quarrymem.Row{"id": int64(0), "group": "a", "attrs": map[string]string{}},
				quarrymem.Row{"id": int64(1), "group": "b", "attrs": map[string]string{}}), "the writer is free")
		})
	}
}

// Database.Begin binds the transaction to its context, as database/sql
// binds a Tx: once the context ends, the transaction rolls back and
// releases the writer, and every later operation is ErrTxnDone with the
// context's cause. quarry.Provider.Begin's transaction is bound to no
// context, as its contract says for every provider.
func TestTxn_ItsContextBoundsIt(t *testing.T) {
	db, r := openMembers(t)
	bound, cancel := context.WithCancel(t.Context())
	txn, err := db.Begin(bound)
	require.NoError(t, err)
	require.NoError(t, putSwapped(t.Context(), txn, 0, "b"))
	cancel()

	require.NoError(t, db.Put(t.Context(), "members", quarrymem.Row{"id": int64(2), "group": "a", "attrs": map[string]string{}}),
		"the rollback released the writer")
	assert.Equal(t, "a", groupOf(t, r, 0), "the transaction's write is gone")
	err = putSwapped(t.Context(), txn, 0, "b")
	require.ErrorIs(t, err, quarrymem.ErrTxnDone)
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorIs(t, txn.Commit(t.Context()), quarrymem.ErrTxnDone)
	require.NoError(t, txn.Rollback(t.Context()))

	unbound, cancel := context.WithCancel(t.Context())
	tx, err := db.Provider().Begin(unbound)
	require.NoError(t, err)
	cancel()
	scoped, err := r.In(tx)
	require.NoError(t, err)
	_, err = scoped.UpdateBatch(t.Context(), swap(groupPatches(t, r), 0, "b"), quarry.Scope{}, quarry.UpdateBatchLimits{})
	require.NoError(t, err)
	require.NoError(t, tx.Commit(t.Context()))
	assert.Equal(t, "b", groupOf(t, r, 0))
}
