//go:build unit

package quarrymem_test

import (
	"errors"
	"fmt"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
	"github.com/ashtonian/pkg/quarry/quarrymem"
)

type crate struct {
	ID string `json:"id" db:"id" quarry:"filter,sort"`
}

type parcel struct {
	ID      string  `json:"id"       db:"id"       quarry:"filter,sort"`
	CrateID *string `json:"crate_id" db:"crate_id" quarry:"filter,patch"`
}

// crates is a fresh database of crates c0 to c9 and parcels: parcel p0
// in c0, and the rest of parcels, up to n, spread over c1 to c9. relate
// declares the relations between them.
func crates(t *testing.T, parcels int, relate func(crates, parcels quarry.AnyDefinition) []quarry.ModelRelation) (*quarrymem.Database, *quarry.Resource[crate], *quarry.Resource[parcel]) {
	t.Helper()
	db := open(t, 100_000)
	cratesDef := quarry.MustDefine[crate]("crates")
	parcelsDef := quarry.MustDefine[parcel]("parcels")
	model, err := quarry.NewModel(relate(cratesDef, parcelsDef)...)
	require.NoError(t, err)
	bound := quarrytest.BindModel(t, model, db.Provider())
	rows := make([]quarrymem.Row, 10)
	for i := range rows {
		rows[i] = quarrymem.Row{"id": fmt.Sprintf("c%d", i)}
	}
	require.NoError(t, db.Put(t.Context(), "crates", rows...))
	rows = make([]quarrymem.Row, parcels)
	for i := range rows {
		rows[i] = quarrymem.Row{"id": fmt.Sprintf("p%05d", i), "crate_id": fmt.Sprintf("c%d", 1+i%9)}
	}
	rows[0]["crate_id"] = "c0"
	require.NoError(t, db.Put(t.Context(), "parcels", rows...))
	cratesOf, parcelsOf := quarry.Of(bound, cratesDef), quarry.Of(bound, parcelsDef)
	return db, cratesOf, parcelsOf
}

// parcelsIn are the parcels r lists, by id, each in its crate, empty for
// none.
func parcelsIn(t *testing.T, r *quarry.Resource[parcel]) map[string]string {
	t.Helper()
	req, err := r.ParseList(url.Values{filter.ParamPageSize: {"100"}})
	require.NoError(t, err)
	page, err := r.List(t.Context(), req, quarry.Scope{})
	require.NoError(t, err)
	in := make(map[string]string, len(page.Items))
	for _, p := range page.Items {
		in[p.ID] = ""
		if p.CrateID != nil {
			in[p.ID] = *p.CrateID
		}
	}
	return in
}

// A hard delete finds the rows that name the rows it deletes through an
// index of their foreign key: what a restricted delete allocates does not
// grow with the rows of the referencing table that name other rows, for a
// has-many's Restrict and for a belongs-to's foreign key alike.
func TestDelete_FindsTheRowsNamingItByIndex(t *testing.T) {
	for _, tt := range []struct {
		name   string
		relate func(crates, parcels quarry.AnyDefinition) []quarry.ModelRelation
	}{
		{"a has-many's Restrict", func(crates, parcels quarry.AnyDefinition) []quarry.ModelRelation {
			rels := []quarry.ModelRelation{quarry.Related(crates, "parcels", quarry.HasMany(parcels, "crate_id"))}
			return rels
		}},
		{"a belongs-to's foreign key", func(crates, parcels quarry.AnyDefinition) []quarry.ModelRelation {
			rels := []quarry.ModelRelation{quarry.Related(parcels, "crate", quarry.BelongsTo(crates, "crate_id"))}
			return rels
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			restricted := func(t *testing.T, parcels int) float64 {
				t.Helper()
				_, cratesOf, _ := crates(t, parcels, tt.relate)
				_, err := cratesOf.Delete(t.Context(), quarry.ByID("c0"), quarry.Scope{}, quarry.Hard())
				violation, ok := errors.AsType[*quarry.ConstraintError](err)
				require.True(t, ok, "%v", err)
				require.Equal(t, quarry.ConstraintReference, violation.Kind)
				allocs := testing.AllocsPerRun(20, func() {
					_, err := cratesOf.Delete(t.Context(), quarry.ByID("c0"), quarry.Scope{}, quarry.Hard())
					if err == nil {
						panic("the delete was not restricted")
					}
				})
				return allocs
			}
			few := restricted(t, 10)
			many := restricted(t, 10_000)
			t.Logf("allocations: %.0f with 10 parcels, %.0f with 10,000", few, many)
			// A scan of the parcels allocates about one value a parcel; the
			// index costs a path of its tree. The delta leaves room for the
			// pooled buffers the race detector drops at random.
			assert.InDelta(t, few, many, 25, "allocations with 10 parcels and with 10,000")
		})
	}
}

// The index of a foreign key follows every write of the referencing rows:
// a cascade reaches the rows naming the deleted row now, not those that
// named it once, and a SetNull the same; an index declared after the rows
// were written is built from them.
func TestDelete_FollowsTheRowsNamingIt(t *testing.T) {
	cascade := func(crates, parcels quarry.AnyDefinition) []quarry.ModelRelation {
		rels := []quarry.ModelRelation{quarry.Related(crates, "parcels", quarry.HasMany(parcels, "crate_id", quarry.OnDelete(quarry.Cascade)))}
		return rels
	}
	db, cratesOf, parcelsOf := crates(t, 30, cascade)
	ctx := t.Context()
	move, err := parcelsOf.ParseMergePatch([]byte(`{"crate_id":"c0"}`))
	require.NoError(t, err)
	_, err = parcelsOf.Update(ctx, move, quarry.ByID("p00001"), quarry.Scope{})
	require.NoError(t, err)
	away, err := parcelsOf.ParseMergePatch([]byte(`{"crate_id":"c2"}`))
	require.NoError(t, err)
	_, err = parcelsOf.Update(ctx, away, quarry.ByID("p00000"), quarry.Scope{})
	require.NoError(t, err)
	require.NoError(t, db.Delete(ctx, "parcels", quarry.Key{"p00002"}))
	_, err = cratesOf.Delete(ctx, quarry.ByID("c0"), quarry.Scope{}, quarry.Hard())
	require.NoError(t, err)
	_, err = cratesOf.Delete(ctx, quarry.ByID("c3"), quarry.Scope{}, quarry.Hard())
	require.NoError(t, err)
	left := parcelsIn(t, parcelsOf)
	assert.Equal(t, "c2", left["p00000"], "moved out of c0 before its delete")
	assert.NotContains(t, left, "p00001", "moved into c0 before its delete")
	for _, id := range []string{"p00011", "p00020", "p00029"} {
		assert.NotContains(t, left, id, "c3's parcels cascade")
	}
	assert.Len(t, left, 30-1-1-3, "one moved into c0, one deleted alone, c3's other three")

	later := open(t, 100_000)
	_, err = quarry.New[crate](later.Provider(), "crates")
	require.NoError(t, err)
	_, err = quarry.New[parcel](later.Provider(), "parcels")
	require.NoError(t, err)
	require.NoError(t, later.Put(ctx, "crates", quarrymem.Row{"id": "c1"}))
	require.NoError(t, later.Put(ctx, "parcels", quarrymem.Row{"id": "p1", "crate_id": "c1"}, quarrymem.Row{"id": "p2", "crate_id": nil}))
	cratesDef := quarry.MustDefine[crate]("crates")
	parcelsDef := quarry.MustDefine[parcel]("parcels")
	model, err := quarry.NewModel(quarry.Related(cratesDef, "parcels", quarry.HasMany(parcelsDef, "crate_id", quarry.OnDelete(quarry.SetNull))))
	require.NoError(t, err)
	bound := quarrytest.BindModel(t, model, later.Provider())
	_, err = quarry.Of(bound, cratesDef).Delete(ctx, quarry.ByID("c1"), quarry.Scope{}, quarry.Hard())
	require.NoError(t, err)
	nulled := parcelsIn(t, quarry.Of(bound, parcelsDef))
	assert.Equal(t, map[string]string{"p1": "", "p2": ""}, nulled, "the rows written before the relation was declared are found")
}
