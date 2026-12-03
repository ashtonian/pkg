//go:build integration

package corpus

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

// gadgetDefinition declares the gadgets resource as quarrytest.Gadgets
// builds it, with opts.
func gadgetDefinition(opts ...quarry.ResourceOption) *quarry.Definition[quarrytest.Gadget] {
	opts = append([]quarry.ResourceOption{quarry.TenantColumn("tenant_id"), quarry.DeletedColumn("deleted_at")}, opts...)
	def := quarry.MustDefine[quarrytest.Gadget]("gadgets", opts...)
	return def
}

// The lifecycle columns a resource declares are quarry's to write: an
// update that writes a row's columns stamps UpdatedAt at the later of the
// resource clock and a microsecond past the row's stamp, an update batch
// alike (updatedAtStepsPastTheStoredStamp holds the rule). A row a
// SkipUnchanged update leaves keeps its stamp, and a call's Stamp of
// UpdatedAt stamps it instead; no Increment of it is taken. A counter
// column is data: no update moves it unless the call increments it.
func lifecycleColumnsOnUpdate(t *testing.T, engine Engine) {
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	clock := func() time.Time { return at }
	def := gadgetDefinition(quarry.UpdatedAt("updated_at"))
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		provider, _ := loadGadgets(t, b)
		r, err := def.Bind(provider, quarry.WithClock(clock))
		require.NoError(t, err)
		scope := quarry.Scope{Tenant: "t1"}
		rename, err := r.ParseMergePatch([]byte(`{"name":"renamed"}`))
		require.NoError(t, err)
		stamped := func(t *testing.T, g quarrytest.Gadget, version int64, want time.Time) {
			t.Helper()
			assert.Equal(t, version, g.Version, g.ID)
			require.NotNil(t, g.UpdatedAt, g.ID)
			assert.True(t, want.Equal(*g.UpdatedAt), "%s stamped %v", g.ID, *g.UpdatedAt)
		}

		res, err := applyUpdate(t, r, false, rename, quarry.ByID("g1"), scope)
		require.NoError(t, err)
		require.Len(t, res.Changed, 1)
		stamped(t, res.Changed[0], 1, at)

		later := at.Add(time.Hour)
		res, err = applyUpdate(t, r, false, rename, quarry.ByIDs("g1", "g2"), scope, quarry.SkipUnchanged(), quarry.Stamp("updated_at", later))
		require.NoError(t, err)
		require.Len(t, res.Changed, 1)
		stamped(t, res.Changed[0], 1, later)
		require.Len(t, res.Unchanged, 1)
		stamped(t, res.Unchanged[0], 1, at)

		seven, err := r.ParseMergePatch([]byte(`{"rank":7}`))
		require.NoError(t, err)
		batch, err := r.UpdateBatch(t.Context(), []quarry.RowUpdate{{Key: quarry.Key{"g1"}, Patch: seven}, {Key: quarry.Key{"g2"}, Patch: seven}}, scope)
		require.NoError(t, err)
		require.Len(t, batch.Changed, 2)
		batched := map[string]time.Time{"g1": at.Add(time.Microsecond), "g2": later.Add(time.Microsecond)}
		for _, g := range batch.Changed {
			stamped(t, g, 1, batched[g.ID])
		}

		res, err = applyUpdate(t, r, false, rename, quarry.ByID("g1"), scope, quarry.Increment("version"))
		require.NoError(t, err)
		require.Len(t, res.Changed, 1)
		stamped(t, res.Changed[0], 2, at.Add(2*time.Microsecond))
		_, err = r.Update(t.Context(), rename, quarry.ByID("g1"), scope, quarry.Increment("updated_at"))
		assert.ErrorContains(t, err, `writes the UpdatedAt column "updated_at", which quarry writes`)
	})
}

// A multi-row update reaches at most its MaxRows. A filter that matches
// more fails it with ErrTooManyRows on every plan a filter update takes
// (an UPDATE after Lock, one Current guards, a relation change's locking
// Owner) and writes nothing; a target naming more keys and a batch of more
// rows are refused before anything runs. A call's WithLimits raises the
// resource's WriteLimits.
func writeLimitsBoundUpdates(t *testing.T, engine Engine) {
	def := gadgetDefinition(quarry.WriteLimits(quarry.Limits{MaxRows: 1}))
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		provider, db := loadGadgets(t, b)
		r, err := def.Bind(provider)
		require.NoError(t, err)
		scope := quarry.Scope{Tenant: "t1"}
		names := gadgetNames(t, b, db)
		pairs := tagPairs(t, b, db)
		live := byFilter(t, r, `{"rank":1}`)
		rename, err := r.ParseMergePatch([]byte(`{"name":"renamed"}`))
		require.NoError(t, err)
		retag, err := r.ParseMergePatch([]byte(`{"tags":["blue"]}`))
		require.NoError(t, err)

		for _, tc := range []struct {
			name string
			run  func() error
		}{
			{"an update", func() error {
				_, err := r.Update(t.Context(), rename, live, scope)
				return err
			}},
			{"a guarded update", func() error {
				_, err := r.Update(t.Context(), rename, live, scope, quarry.SkipUnchanged())
				return err
			}},
			{"a relation change", func() error {
				_, err := r.Update(t.Context(), retag, live, scope)
				return err
			}},
			{"keys", func() error {
				_, err := r.Update(t.Context(), rename, quarry.ByIDs("g1", "g2"), scope)
				return err
			}},
			{"a batch", func() error {
				_, err := r.UpdateBatch(t.Context(), []quarry.RowUpdate{{Key: quarry.Key{"g1"}, Patch: rename}, {Key: quarry.Key{"g2"}, Patch: rename}}, scope)
				return err
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				require.ErrorIs(t, tc.run(), quarry.ErrTooManyRows)
				assert.Equal(t, names, gadgetNames(t, b, db), "nothing is written")
				assert.Equal(t, pairs, tagPairs(t, b, db), "nothing is written")
			})
		}

		res, err := r.Update(t.Context(), rename, live, scope, quarry.WithLimits(quarry.Limits{MaxRows: 2}))
		require.NoError(t, err)
		assert.Equal(t, []string{"g1", "g2"}, sortedIDs(res.Changed, gadgetID), "the call's limit over the resource's")
		_, err = r.Update(t.Context(), rename, live, scope, quarry.WithLimits(quarry.Limits{MaxRows: -1}))
		assert.ErrorContains(t, err, "must not be negative")
	})
}

// One definition binds a resource on each provider it is bound to, each
// reading and writing its own database through schemas of its own.
func definitionBindsEachProvider(t *testing.T, engine Engine) {
	def := gadgetDefinition()
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		firstProvider, firstDB := loadGadgets(t, b)
		secondProvider, secondDB := loadGadgets(t, b)
		first, err := def.Bind(firstProvider)
		require.NoError(t, err)
		second, err := def.Bind(secondProvider)
		require.NoError(t, err)
		rename, err := first.ParseMergePatch([]byte(`{"name":"renamed"}`))
		require.NoError(t, err)
		_, err = first.Update(t.Context(), rename, quarry.ByID("g1"), quarry.Scope{Tenant: "t1"})
		require.NoError(t, err)
		assert.Equal(t, "renamed", gadgetNames(t, b, firstDB)["g1"])
		assert.Equal(t, "one", gadgetNames(t, b, secondDB)["g1"], "the other provider's database is its own")
		_, err = second.Update(t.Context(), rename, quarry.ByID("g1"), quarry.Scope{Tenant: "t1"})
		assert.ErrorIs(t, err, quarry.ErrForeign, "a patch is its resource's: another bound from the definition holds schemas, and relations, of its own")
	})
}

// databaseDefaultCalls binds a resource whose keys the database fills and
// one with a column the database defaults.
func databaseDefaultCalls(t *testing.T, b sqlBackend) []call {
	provider, _ := loadGadgets(t, b)
	_, keysErr := gadgetDefinition(quarry.DatabaseKeys()).Bind(provider)
	_, defaultErr := gadgetDefinition(quarry.DatabaseDefault("version")).Bind(provider)
	calls := []call{{"DatabaseKeys", keysErr}, {"DatabaseDefault", defaultErr}}
	return calls
}
