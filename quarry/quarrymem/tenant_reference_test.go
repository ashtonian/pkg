//go:build unit

package quarrymem_test

import (
	"errors"
	"net/url"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
	"github.com/ashtonian/pkg/quarry/quarrymem"
)

// bin is a row of bins, one tenant's, unique by its tenant and code; binItem a
// row of items, one tenant's, naming its tenant's bin by code.
type bin struct {
	ID       string `json:"id"   db:"id"        quarry:"filter,sort"`
	TenantID string `json:"-"    db:"tenant_id"`
	Code     string `json:"code" db:"code"      quarry:"filter,patch,required"`
}

type binItem struct {
	ID       string  `json:"id"       db:"id"        quarry:"filter,sort"`
	TenantID string  `json:"-"        db:"tenant_id"`
	BinCode  *string `json:"bin_code" db:"bin_code"  quarry:"filter,patch"`
}

// bins is a fresh database of bins b1 (code x) and b3 (y) of tenant a and
// b2 (x) of tenant b, and items i1 of a and i2 of b, each naming code x:
// tenant a's bin b1 and tenant b's b2. relate declares the relations.
func bins(t *testing.T, relate func(bins, items quarry.AnyDefinition) []quarry.ModelRelation) (*quarry.Resource[bin], *quarry.Resource[binItem]) {
	t.Helper()
	db := open(t, 1_000)
	binsDef := quarry.MustDefine[bin]("bins", quarry.TenantColumn("tenant_id"), quarry.Unique("bins_tenant_code", "tenant_id", "code"))
	itemsDef := quarry.MustDefine[binItem]("items", quarry.TenantColumn("tenant_id"))
	model, err := quarry.NewModel(relate(binsDef, itemsDef)...)
	require.NoError(t, err)
	bound := quarrytest.BindModel(t, model, db.Provider())
	require.NoError(t, db.Put(t.Context(), "bins",
		quarrymem.Row{"id": "b1", "tenant_id": "a", "code": "x"},
		quarrymem.Row{"id": "b2", "tenant_id": "b", "code": "x"},
		quarrymem.Row{"id": "b3", "tenant_id": "a", "code": "y"},
	))
	require.NoError(t, db.Put(t.Context(), "items",
		quarrymem.Row{"id": "i1", "tenant_id": "a", "bin_code": "x"},
		quarrymem.Row{"id": "i2", "tenant_id": "b", "bin_code": "x"},
	))
	binsOf, itemsOf := quarry.Of(bound, binsDef), quarry.Of(bound, itemsDef)
	return binsOf, itemsOf
}

// itemIDs are the ids of tenant's items, sorted.
func itemIDs(t *testing.T, items *quarry.Resource[binItem], tenant string) []string {
	t.Helper()
	req, err := items.ParseList(url.Values{filter.ParamPageSize: {"100"}})
	require.NoError(t, err)
	page, err := items.List(t.Context(), req, quarry.Scope{Tenant: tenant})
	require.NoError(t, err)
	ids := make([]string, 0, len(page.Items))
	for _, it := range page.Items {
		ids = append(ids, it.ID)
	}
	slices.Sort(ids)
	return ids
}

// assertReferenceRefused asserts err is a reference's refusal.
func assertReferenceRefused(t *testing.T, err error, msgAndArgs ...any) {
	t.Helper()
	violation, ok := errors.AsType[*quarry.ConstraintError](err)
	require.True(t, ok, "a constraint violation: %v", err)
	assert.Equal(t, quarry.ConstraintReference, violation.Kind, msgAndArgs...)
}

// A belongs-to within one tenant may reference a unique constraint that
// holds the target's tenant column, whose other columns repeat across
// tenants: the row it names is its own tenant's, a write naming only
// another tenant's is refused, and only its own tenant's rows restrict a
// delete or a rewrite of what they name, as a foreign key pairing the
// tenants holds them.
func TestReferences_ByAUniqueHoldingTheTenant(t *testing.T) {
	binsOf, itemsOf := bins(t, func(bins, items quarry.AnyDefinition) []quarry.ModelRelation {
		rels := []quarry.ModelRelation{quarry.Related(items, "bin", quarry.BelongsTo(bins, "bin_code", quarry.References("code")))}
		return rels
	})
	ctx := t.Context()
	a, b := quarry.Scope{Tenant: "a"}, quarry.Scope{Tenant: "b"}

	rows, err := itemsOf.ParseCreateBatch([]byte(`[{"id":"i3","bin_code":"y"}]`))
	require.NoError(t, err)
	_, err = itemsOf.Create(ctx, rows, a)
	require.NoError(t, err, "a's bin y")
	rows, err = itemsOf.ParseCreateBatch([]byte(`[{"id":"i4","bin_code":"y"}]`))
	require.NoError(t, err)
	_, err = itemsOf.Create(ctx, rows, b)
	assertReferenceRefused(t, err, "only tenant a holds y")

	_, err = binsOf.Delete(ctx, quarry.ByID("b1"), a, quarry.Hard())
	assertReferenceRefused(t, err, "a's i1 names b1")
	_, err = itemsOf.Delete(ctx, quarry.ByID("i1"), a, quarry.Hard())
	require.NoError(t, err)
	rename, err := binsOf.ParseMergePatch([]byte(`{"code":"z"}`))
	require.NoError(t, err)
	_, err = binsOf.Update(ctx, rename, quarry.ByID("b1"), a)
	require.NoError(t, err, "b's i2 names b's own x, not a's")
	_, err = binsOf.Delete(ctx, quarry.ByID("b1"), a, quarry.Hard())
	require.NoError(t, err, "no row of a names b1")

	rename, err = binsOf.ParseMergePatch([]byte(`{"code":"w"}`))
	require.NoError(t, err)
	_, err = binsOf.Update(ctx, rename, quarry.ByID("b2"), b)
	assertReferenceRefused(t, err, "b's i2 names b2's x")
	assert.Equal(t, []string{"i2"}, itemIDs(t, itemsOf, "b"))
}

// A has-many over a unique constraint holding the tenant column carries
// out its OnDelete on the deleted row's tenant's rows alone: another
// tenant's rows holding the same values name their own tenant's row.
func TestDelete_ReachesTheTenantsRowsByAUniqueHoldingIt(t *testing.T) {
	for _, tt := range []struct {
		name     string
		onDelete quarry.DeleteRule
		want     []string
	}{
		{"cascade", quarry.Cascade, nil},
		{"set null", quarry.SetNull, []string{"i1"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			binsOf, itemsOf := bins(t, func(bins, items quarry.AnyDefinition) []quarry.ModelRelation {
				rels := []quarry.ModelRelation{quarry.Related(bins, "items", quarry.HasMany(items, "bin_code", quarry.References("code"), quarry.OnDelete(tt.onDelete)))}
				return rels
			})
			_, err := binsOf.Delete(t.Context(), quarry.ByID("b1"), quarry.Scope{Tenant: "a"}, quarry.Hard())
			require.NoError(t, err)
			assert.Equal(t, tt.want, nilIfEmpty(itemIDs(t, itemsOf, "a")), "a's item")
			assert.Equal(t, []string{"i2"}, itemIDs(t, itemsOf, "b"), "b's item names b's x")
		})
	}
}

// nilIfEmpty is ids, nil when it holds none.
func nilIfEmpty(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	return ids
}
