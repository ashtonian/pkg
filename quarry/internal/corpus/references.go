//go:build integration

package corpus

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

// The cases of a belongs-to's reference (quarry.BelongsTo): the row each
// row names is held as the schema's foreign key holds it, on every
// provider, the memory provider holding it itself; quarry.Unenforced
// declares one no key holds; and the catalog check holds the schema to
// the declaration.

// refSupplier is a row of rf_suppliers, each one tenant's; refProduct a
// row of rf_products, each one tenant's, naming its supplier, which it may
// leave NULL.
type refSupplier struct {
	ID        string     `json:"id"         db:"id"         quarry:"filter,sort"`
	TenantID  string     `json:"-"          db:"tenant_id"`
	Name      string     `json:"name"       db:"name"       quarry:"filter,patch,required"`
	DeletedAt *time.Time `json:"deleted_at" db:"deleted_at"`
}

type refProduct struct {
	ID         string  `json:"id"          db:"id"          quarry:"filter,sort"`
	TenantID   string  `json:"-"           db:"tenant_id"`
	SupplierID *string `json:"supplier_id" db:"supplier_id" quarry:"filter,patch"`
	Name       string  `json:"name"        db:"name"        quarry:"filter,patch,required"`
}

// referenceTables are rf_suppliers, unique over (tenant_id, id) as a key
// pairing the tenants references, and rf_products, whose foreign key is
// foreign: none, "tenant" for (tenant_id, supplier_id) referencing
// (tenant_id, id), or "column" for supplier_id alone referencing id, each
// ON DELETE onDelete.
func referenceTables(foreign, onDelete string) (sqlTable, sqlTable) {
	suppliers := sqlTable{name: "rf_suppliers", key: []string{"id"}, columns: []sqlColumn{
		column[string]("id"), column[string]("tenant_id").required(), column[string]("name").required(), column[time.Time]("deleted_at"),
	}, unique: []sqlUnique{{name: "rf_suppliers_tenant_id", columns: []string{"tenant_id", "id"}}}}
	products := sqlTable{name: "rf_products", key: []string{"id"}, columns: []sqlColumn{
		column[string]("id"), column[string]("tenant_id").required(), column[string]("supplier_id"), column[string]("name").required(),
	}}
	switch foreign {
	case "tenant":
		products.foreign = []sqlForeign{{name: "rf_products_supplier", columns: []string{"tenant_id", "supplier_id"}, references: "rf_suppliers", referenced: []string{"tenant_id", "id"}, onDelete: onDelete}}
	case "column":
		products.foreign = []sqlForeign{{name: "rf_products_supplier", columns: []string{"supplier_id"}, references: "rf_suppliers", referenced: []string{"id"}, onDelete: onDelete}}
	}
	return suppliers, products
}

// referenceFixture is a fresh database of rf_suppliers, s1 ("one") of
// tenant a, s2 ("two") of b, s3 ("three") of a, soft-deleted, and s4
// ("four") of a; and of rf_products, p1 of a naming s1. Its model relates
// each product to its supplier (supplier), opts declaring the relation.
type referenceFixture struct {
	db        *sql.DB
	suppliers *quarry.Resource[refSupplier]
	products  *quarry.Resource[refProduct]
}

// openReferences opens a reference fixture on b, rf_products' foreign key
// foreign (referenceTables) ON DELETE NO ACTION.
func openReferences(t *testing.T, b sqlBackend, foreign string, opts ...quarry.RelationOption) referenceFixture {
	t.Helper()
	p, db := b.open(t)
	suppliers, products := referenceTables(foreign, "NO ACTION")
	b.load(t, db, suppliers, [][]any{{"s1", "a", "one", nil}, {"s2", "b", "two", nil}, {"s3", "a", "three", createClock}, {"s4", "a", "four", nil}})
	b.load(t, db, products, [][]any{{"p1", "a", "s1", "first"}})
	suppliersDef := quarry.MustDefine[refSupplier]("rf_suppliers", quarry.TenantColumn("tenant_id"), quarry.DeletedColumn("deleted_at"))
	productsDef := quarry.MustDefine[refProduct]("rf_products", quarry.TenantColumn("tenant_id"))
	model := quarry.MustModel(quarry.Related(productsDef, "supplier", quarry.BelongsTo(suppliersDef, "supplier_id", opts...)))
	bound := quarrytest.BindModel(t, model, p)
	require.NoError(t, p.Check(t.Context()))
	f := referenceFixture{db: db, suppliers: quarry.Of(bound, suppliersDef), products: quarry.Of(bound, productsDef)}
	return f
}

// links are table's rows as "id:fk", fk the text of its column foreignKey,
// empty for NULL, sorted.
func (f referenceFixture) links(t *testing.T, b sqlBackend, table, foreignKey string) []string {
	t.Helper()
	links := deleteRules{db: f.db}.links(t, b, table, foreignKey)
	return links
}

// assertReferenceRefused asserts err is a reference's refusal: a
// *ConstraintError of kind ConstraintReference, coded E2099, which the
// memory provider names by the relation, its columns and the write's row
// index.
func assertReferenceRefused(t *testing.T, b sqlBackend, err error, index int) {
	t.Helper()
	violation, ok := errors.AsType[*quarry.ConstraintError](err)
	require.True(t, ok, "a reference's refusal is a constraint violation: %v", err)
	assert.Equal(t, quarry.ConstraintReference, violation.Kind)
	coded, ok := quarry.Coded(err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, quarry.ECodeReferenceViolated.String(), coded.Code)
	if b.engine != Memory {
		return
	}
	assert.Equal(t, "supplier", violation.Relation)
	assert.Equal(t, []string{"supplier_id"}, violation.Columns)
	assert.Equal(t, index, violation.Index)
}

// referencesHoldTheRowsTheyName: a create, a batch create, a replace, an
// update and a batch update whose row names no supplier, or another
// tenant's, are refused with E2099 on every provider, writing nothing of
// the batch; a row naming a supplier of its tenant, a soft-deleted one
// included, or none (NULL), is written. The SQL providers leave it to the
// schema's foreign key, which pairs the tenants; the memory provider holds
// it itself.
func referencesHoldTheRowsTheyName(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		f := openReferences(t, b, "tenant")
		ctx := t.Context()
		a := quarry.Scope{Tenant: "a"}
		products := func() []string {
			links := f.links(t, b, "rf_products", "supplier_id")
			return links
		}

		_, err := f.products.Create(ctx, batch(t, f.products, `[{"id":"p2","name":"two","supplier_id":"s1"},{"id":"p3","name":"three","supplier_id":"s3"},{"id":"p4","name":"four","supplier_id":null}]`), a)
		require.NoError(t, err, "a supplier of the tenant, a soft-deleted one, and none")
		for _, tc := range []struct {
			name, body string
			index      int
		}{
			{"another tenant's supplier", `[{"id":"p5","name":"five","supplier_id":"s2"}]`, 0},
			{"no supplier", `[{"id":"p5","name":"five","supplier_id":"s9"}]`, 0},
			{"a batch with one", `[{"id":"p5","name":"five","supplier_id":"s1"},{"id":"p6","name":"six","supplier_id":"s9"}]`, 1},
		} {
			_, err = f.products.Create(ctx, batch(t, f.products, tc.body), a)
			assertReferenceRefused(t, b, err, tc.index)
		}
		want := []string{"p1:s1", "p2:s1", "p3:s3", "p4:"}
		assert.Equal(t, want, products(), "nothing of a refused create is written")

		replace, err := f.products.ParseReplace([]byte(`{"name":"first","supplier_id":"s2"}`))
		require.NoError(t, err)
		_, err = f.products.Replace(ctx, replace, quarry.Key{"p1"}, a)
		assertReferenceRefused(t, b, err, -1)
		replace, err = f.products.ParseReplace([]byte(`{"name":"renamed","supplier_id":"s1"}`))
		require.NoError(t, err)
		_, err = f.products.Replace(ctx, replace, quarry.Key{"p1"}, a)
		require.NoError(t, err, "a replace naming the supplier it named")

		for _, body := range []string{`{"supplier_id":"s2"}`, `{"supplier_id":"s9"}`} {
			move, parseErr := f.products.ParseMergePatch([]byte(body))
			require.NoError(t, parseErr)
			_, err = f.products.Update(ctx, move, quarry.ByID("p1"), a)
			assertReferenceRefused(t, b, err, -1)
		}
		clear, err := f.products.ParseMergePatch([]byte(`{"supplier_id":null}`))
		require.NoError(t, err)
		_, err = f.products.Update(ctx, clear, quarry.ByID("p4"), a)
		require.NoError(t, err)
		rename, err := f.products.ParseMergePatch([]byte(`{"name":"renamed again"}`))
		require.NoError(t, err)
		_, err = f.products.Update(ctx, rename, quarry.ByID("p3"), a)
		require.NoError(t, err, "an update that leaves the supplier, a soft-deleted one")

		away, err := f.products.ParseMergePatch([]byte(`{"supplier_id":"s9"}`))
		require.NoError(t, err)
		_, err = f.products.UpdateBatch(ctx, []quarry.RowUpdate{{Key: quarry.Key{"p2"}, Patch: clear}, {Key: quarry.Key{"p4"}, Patch: away}}, a)
		assertReferenceRefused(t, b, err, 1)
		assert.Equal(t, want, products(), "nothing of a refused replace, update or batch is written")
	})
}

// referencesRestrictTheRowsTheyName: a hard delete of a supplier a product
// names is refused with E2099 on every provider, deleting nothing, as the
// foreign key's NO ACTION refuses it, while a soft delete of it, and a
// hard delete of a supplier no product names, go through. With the
// has-many over the key declared, its OnDelete carries the delete out:
// Cascade deletes the products, as the key's ON DELETE CASCADE does.
func referencesRestrictTheRowsTheyName(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		f := openReferences(t, b, "tenant")
		ctx := t.Context()
		a := quarry.Scope{Tenant: "a"}

		_, err := f.suppliers.Delete(ctx, quarry.ByKey(quarry.Key{"s1"}), a, quarry.Hard())
		violation, ok := errors.AsType[*quarry.ConstraintError](err)
		require.True(t, ok, "a restricted delete is a constraint violation: %v", err)
		assert.Equal(t, quarry.ConstraintReference, violation.Kind)
		assert.Equal(t, []string{"p1:s1"}, f.links(t, b, "rf_products", "supplier_id"))
		_, err = f.suppliers.Delete(ctx, quarry.ByKey(quarry.Key{"s1"}), a)
		require.NoError(t, err, "a soft delete leaves the row its products name")
		_, err = f.suppliers.Delete(ctx, quarry.ByKey(quarry.Key{"s4"}), a, quarry.Hard())
		require.NoError(t, err, "a supplier no product names")

		p, db := b.open(t)
		makers, parts := referenceTables("tenant", "CASCADE")
		makers.name, parts.name = "rf_makers", "rf_parts"
		makers.unique[0].name = "rf_makers_tenant_id"
		parts.foreign[0].name, parts.foreign[0].references = "rf_parts_maker", "rf_makers"
		b.load(t, db, makers, [][]any{{"s1", "a", "one", nil}})
		b.load(t, db, parts, [][]any{{"p1", "a", "s1", "first"}, {"p2", "a", "s1", "second"}})
		makersDef := quarry.MustDefine[refSupplier]("rf_makers", quarry.TenantColumn("tenant_id"), quarry.DeletedColumn("deleted_at"))
		partsDef := quarry.MustDefine[refProduct]("rf_parts", quarry.TenantColumn("tenant_id"))
		model := quarry.MustModel(
			quarry.Related(partsDef, "supplier", quarry.BelongsTo(makersDef, "supplier_id")),
			quarry.Related(makersDef, "parts", quarry.HasMany(partsDef, "supplier_id", quarry.OnDelete(quarry.Cascade))),
		)
		bound := quarrytest.BindModel(t, model, p)
		require.NoError(t, p.Check(t.Context()), "the has-many's Cascade holds the key, which pairs the tenants")
		_, err = quarry.Of(bound, makersDef).Delete(ctx, quarry.ByKey(quarry.Key{"s1"}), a, quarry.Hard())
		require.NoError(t, err)
		parted := referenceFixture{db: db}.links(t, b, "rf_parts", "supplier_id")
		assert.Empty(t, parted, "the has-many cascades the delete")
	})
}

// referencesPolicyScopedNamesAnyTenantsRow: a PolicyScoped belongs-to
// names a row the server's policy shares, which may be another tenant's,
// so its foreign key pairs no tenant: a row naming another tenant's
// supplier is written on every provider, and one naming none refused.
func referencesPolicyScopedNamesAnyTenantsRow(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		f := openReferences(t, b, "column", quarry.PolicyScoped())
		ctx := t.Context()
		a := quarry.Scope{Tenant: "a"}
		_, err := f.products.Create(ctx, batch(t, f.products, `[{"id":"p2","name":"two","supplier_id":"s2"}]`), a)
		require.NoError(t, err, "another tenant's supplier")
		_, err = f.products.Create(ctx, batch(t, f.products, `[{"id":"p3","name":"three","supplier_id":"s9"}]`), a)
		assertReferenceRefused(t, b, err, 0)
		assert.Equal(t, []string{"p1:s1", "p2:s2"}, f.links(t, b, "rf_products", "supplier_id"))
	})
}

// referencesUnenforcedWritesAnyRow: an Unenforced belongs-to, over a
// schema with no foreign key, writes a row naming no supplier, or another
// tenant's, and deletes a supplier its products name, on every provider.
func referencesUnenforcedWritesAnyRow(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		f := openReferences(t, b, "", quarry.Unenforced())
		ctx := t.Context()
		a := quarry.Scope{Tenant: "a"}
		_, err := f.suppliers.Delete(ctx, quarry.ByKey(quarry.Key{"s1"}), a, quarry.Hard())
		require.NoError(t, err, "a supplier a product names")
		_, err = f.products.Create(ctx, batch(t, f.products, `[{"id":"p2","name":"two","supplier_id":"s2"},{"id":"p3","name":"three","supplier_id":"s9"}]`), a)
		require.NoError(t, err)
		move, err := f.products.ParseMergePatch([]byte(`{"supplier_id":"s8"}`))
		require.NoError(t, err)
		_, err = f.products.Update(ctx, move, quarry.ByID("p1"), a)
		require.NoError(t, err)
		assert.Equal(t, []string{"p1:s8", "p2:s2", "p3:s9"}, f.links(t, b, "rf_products", "supplier_id"))
	})
}

// catalogHoldsTheReferences: the catalog check holds a belongs-to to the
// schema's foreign key from its table: an enforced one needs a key from
// its column to the target's key that pairs the tenant columns too, both
// tables being tenant-scoped, unless it is PolicyScoped, and an Unenforced
// one none from its column.
// A refusal names the foreign key where the database keeps its name (not
// SQLite).
func catalogHoldsTheReferences(t *testing.T, engine Engine) {
	enforced := `declares BelongsTo(rf_suppliers, "supplier_id") of relation "supplier", which table rf_products does not hold: `
	unenforced := `declares BelongsTo(rf_suppliers, "supplier_id", Unenforced()) of relation "supplier", which table rf_products does not hold: `
	for _, tc := range []struct {
		name    string
		foreign string
		opts    []quarry.RelationOption
		// want is the refusal, %s where it names the foreign key; empty
		// for none.
		want string
	}{
		{"enforced, a key that pairs the tenants", "tenant", nil, ""},
		{"enforced, a key of the column alone", "column", nil, enforced + "no foreign key of it references rf_suppliers (id, tenant_id) from (supplier_id, tenant_id); its foreign key %s(supplier_id) REFERENCES rf_suppliers (id) ON DELETE NO ACTION"},
		{"enforced, no key", "", nil, enforced + "no foreign key of it references rf_suppliers (id, tenant_id) from (supplier_id, tenant_id)"},
		{"PolicyScoped, a key of the column alone", "column", []quarry.RelationOption{quarry.PolicyScoped()}, ""},
		{"PolicyScoped, a key that pairs the tenants", "tenant", []quarry.RelationOption{quarry.PolicyScoped()}, enforced + "no foreign key of it references rf_suppliers (id) from (supplier_id); its foreign key %s(tenant_id, supplier_id) REFERENCES rf_suppliers (tenant_id, id) ON DELETE NO ACTION"},
		{"Unenforced, no key", "", []quarry.RelationOption{quarry.Unenforced()}, ""},
		{"Unenforced, a key that pairs the tenants", "tenant", []quarry.RelationOption{quarry.Unenforced()}, unenforced + "its foreign key %s(tenant_id, supplier_id) REFERENCES rf_suppliers (tenant_id, id) ON DELETE NO ACTION; Unenforced declares a relation the schema enforces no foreign key of"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runOn(t, engine, func(t *testing.T, b sqlBackend) {
				p, db := b.open(t)
				suppliers, products := referenceTables(tc.foreign, "NO ACTION")
				b.load(t, db, suppliers, nil)
				b.load(t, db, products, nil)
				suppliersDef := quarry.MustDefine[refSupplier]("rf_suppliers", quarry.TenantColumn("tenant_id"), quarry.DeletedColumn("deleted_at"))
				productsDef := quarry.MustDefine[refProduct]("rf_products", quarry.TenantColumn("tenant_id"))
				model := quarry.MustModel(quarry.Related(productsDef, "supplier", quarry.BelongsTo(suppliersDef, "supplier_id", tc.opts...)))
				quarrytest.BindModel(t, model, p)
				err := p.Check(t.Context())
				if tc.want == "" {
					require.NoError(t, err)
					return
				}
				refusal, ok := errors.AsType[*quarry.DeclarationError](err)
				require.True(t, ok, "%v", err)
				assert.Equal(t, "rf_products", refusal.Table)
				named := "rf_products_supplier "
				if b.engine == SQLite {
					named = ""
				}
				want := strings.ReplaceAll(tc.want, "%s", named)
				assert.ErrorContains(t, err, want)
			})
		})
	}
}

// refBin is a row of rf_bins, one tenant's, unique by its tenant and code,
// which repeats across tenants; refItem a row of rf_items, naming its
// tenant's bin by code.
type refBin struct {
	ID        string     `json:"id"         db:"id"         quarry:"filter,sort"`
	TenantID  string     `json:"-"          db:"tenant_id"`
	Code      string     `json:"code"       db:"code"       quarry:"filter,patch,required"`
	DeletedAt *time.Time `json:"deleted_at" db:"deleted_at"`
}

type refItem struct {
	ID       string  `json:"id"       db:"id"       quarry:"filter,sort"`
	TenantID string  `json:"-"        db:"tenant_id"`
	BinCode  *string `json:"bin_code" db:"bin_code" quarry:"filter,patch"`
}

// referencesByAUniqueHoldingTheTenant: a belongs-to within one tenant
// references a unique constraint holding the target's tenant column, its
// foreign key (tenant_id, bin_code) REFERENCES rf_bins (tenant_id, code),
// which the catalog check accepts. The row it names is the writer's
// tenant's: a row naming a code only another tenant holds is refused, and
// only the tenant's own rows restrict a hard delete, on every provider.
func referencesByAUniqueHoldingTheTenant(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, db := b.open(t)
		bins := sqlTable{name: "rf_bins", key: []string{"id"}, columns: []sqlColumn{
			column[string]("id"), column[string]("tenant_id").required(), column[string]("code").required(), column[time.Time]("deleted_at"),
		}, unique: []sqlUnique{{name: "rf_bins_tenant_code", columns: []string{"tenant_id", "code"}}}}
		items := sqlTable{name: "rf_items", key: []string{"id"}, columns: []sqlColumn{
			column[string]("id"), column[string]("tenant_id").required(), column[string]("bin_code"),
		}, foreign: []sqlForeign{{name: "rf_items_bin", columns: []string{"tenant_id", "bin_code"}, references: "rf_bins", referenced: []string{"tenant_id", "code"}, onDelete: "NO ACTION"}}}
		b.load(t, db, bins, [][]any{{"b1", "a", "x", nil}, {"b2", "b", "x", nil}, {"b3", "a", "y", nil}})
		b.load(t, db, items, [][]any{{"i1", "a", "x"}, {"i2", "b", "x"}})
		binsDef := quarry.MustDefine[refBin]("rf_bins", quarry.TenantColumn("tenant_id"), quarry.DeletedColumn("deleted_at"), quarry.Unique("rf_bins_tenant_code", "tenant_id", "code"))
		itemsDef := quarry.MustDefine[refItem]("rf_items", quarry.TenantColumn("tenant_id"))
		model := quarry.MustModel(quarry.Related(itemsDef, "bin", quarry.BelongsTo(binsDef, "bin_code", quarry.References("code"))))
		bound := quarrytest.BindModel(t, model, p)
		require.NoError(t, p.Check(t.Context()), "the key pairs the tenants and references the unique constraint holding the tenant")
		binsOf, itemsOf := quarry.Of(bound, binsDef), quarry.Of(bound, itemsDef)
		ctx := t.Context()
		a, other := quarry.Scope{Tenant: "a"}, quarry.Scope{Tenant: "b"}

		_, err := itemsOf.Create(ctx, batch(t, itemsOf, `[{"id":"i3","bin_code":"y"}]`), a)
		require.NoError(t, err, "a's bin y")
		_, err = itemsOf.Create(ctx, batch(t, itemsOf, `[{"id":"i4","bin_code":"y"}]`), other)
		violation, ok := errors.AsType[*quarry.ConstraintError](err)
		require.True(t, ok, "only tenant a holds y: %v", err)
		assert.Equal(t, quarry.ConstraintReference, violation.Kind)

		_, err = binsOf.Delete(ctx, quarry.ByID("b1"), a, quarry.Hard())
		violation, ok = errors.AsType[*quarry.ConstraintError](err)
		require.True(t, ok, "a's i1 names b1: %v", err)
		assert.Equal(t, quarry.ConstraintReference, violation.Kind)
		_, err = itemsOf.Delete(ctx, quarry.ByID("i1"), a, quarry.Hard())
		require.NoError(t, err)
		_, err = binsOf.Delete(ctx, quarry.ByID("b1"), a, quarry.Hard())
		require.NoError(t, err, "b's i2 names b's own x")
		links := referenceFixture{db: db}.links(t, b, "rf_items", "bin_code")
		assert.Equal(t, []string{"i2:x", "i3:y"}, links)
	})
}
