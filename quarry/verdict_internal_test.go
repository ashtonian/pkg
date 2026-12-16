//go:build unit

package quarry

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// textColumn() is a catalog's text column.
func textColumn() core.CatalogColumn {
	column := core.CatalogColumn{Type: "text", Base: "text"}
	return column
}

// judged is the verdict read gives the check of the resource desc
// describes: its refusal, nil when the resource agrees with the catalog,
// or, when read gives none, why.
func judged(t *testing.T, desc *backend.Resource, read backend.CatalogRead) (refusal, pending error) {
	t.Helper()
	subject := checkSubjectOf(desc)
	verdict, pending := subject.judge(desc.Table, read)
	if pending != nil {
		require.Nil(t, verdict)
		return nil, pending
	}
	require.NotNil(t, verdict)
	return verdict.refusal, nil
}

// taggedItems is the items resource, whose label column it computes, with
// its many-to-many relation tags through item_tags to the tags table.
func taggedItems() *backend.Resource {
	tags := &core.RelationSchema{
		Kind: core.ManyToMany, JoinTable: "item_tags",
		SourceColumns: []string{"item_id"}, SourceTypes: []core.TypeInfo{{}},
		TargetColumns: []string{"tag_id"}, TargetTypes: []core.TypeInfo{{}},
		TargetTable: "tags", TargetKeys: []string{"id"},
	}
	desc := &backend.Resource{
		Table:          "items",
		TableColumns:   []backend.Column{{Name: "id"}, {Name: "name"}, {Name: "label"}},
		Schema:         &filter.ResourceSchema{Computed: []filter.ComputedColumn{{Column: "label", SQL: "upper(name)"}}},
		PatchRelations: map[string]*core.RelationSchema{"tags": tags},
	}
	return desc
}

// The check finds every table and column the resource's statements name:
// its own table's columns but for those it computes, and each relation's
// tables and key columns. What the catalog lacks gives no verdict, since a
// migration may yet create it: each table it lacks is named before any
// column, then each column.
func TestJudge_FindsWhatTheStatementsName(t *testing.T) {
	held := func() core.Catalog {
		catalog := core.Catalog{
			"items":     {"id": textColumn(), "name": textColumn()},
			"item_tags": {"item_id": textColumn(), "tag_id": textColumn()},
			"tags":      {"id": textColumn()},
		}
		return catalog
	}
	for _, tt := range []struct {
		name    string
		without func(core.Catalog)
		// pending is why the read gives no verdict; "" for a verdict.
		pending  string
		notFound error
	}{
		{name: "every table and column, the computed one unread", without: func(core.Catalog) {}},
		{
			name:     "the resource's table",
			without:  func(c core.Catalog) { delete(c, "items") },
			pending:  "quarry: items: table items: the database has no such table",
			notFound: ErrTableNotFound,
		},
		{
			name:     "a relation's tables, named before a column",
			without:  func(c core.Catalog) { delete(c, "tags"); delete(c, "item_tags"); delete(c["items"], "name") },
			pending:  "quarry: items: relation tags: table item_tags: the database has no such table\nquarry: items: relation tags: table tags: the database has no such table",
			notFound: ErrTableNotFound,
		},
		{
			name:     "the resource's column",
			without:  func(c core.Catalog) { delete(c["items"], "name") },
			pending:  "quarry: items: table items: column name: the table has no such column",
			notFound: ErrColumnNotFound,
		},
		{
			name:     "a relation's key column",
			without:  func(c core.Catalog) { delete(c["tags"], "id") },
			pending:  "quarry: items: relation tags: table tags: column id: the table has no such column",
			notFound: ErrColumnNotFound,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			catalog := held()
			tt.without(catalog)
			refusal, pending := judged(t, taggedItems(), backend.CatalogRead{Columns: catalog})
			require.NoError(t, refusal)
			if tt.pending == "" {
				assert.NoError(t, pending)
				return
			}
			require.EqualError(t, pending, tt.pending)
			assert.ErrorIs(t, pending, tt.notFound)
		})
	}
}

// A column whose values the catalog declares an enum, directly or through
// a domain, must be declared that enum, its labels in their order; a
// column declared an enum must be one. A column of no type a resource
// could contradict, as SQLite's are, agrees with any declaration.
func TestJudge_EnumColumns(t *testing.T) {
	declared, err := core.NewEnum([]string{"open", "closed"})
	require.NoError(t, err)
	enumColumn := func(labels ...string) core.CatalogColumn {
		column := core.CatalogColumn{Type: "status", Base: "status", Enum: true, Labels: labels}
		return column
	}
	domain := enumColumn("open", "closed", "archived")
	domain.Type, domain.Domain = "live_status", true
	for _, tt := range []struct {
		name     string
		enum     *core.Enum
		database core.CatalogColumn
		want     *EnumMismatchError
	}{
		{name: "a column of no type", enum: declared, database: core.CatalogColumn{}},
		{name: "text, declared no enum", database: textColumn()},
		{name: "the enum's labels in its order", enum: declared, database: enumColumn("open", "closed")},
		{
			name: "an enum the resource does not declare", database: enumColumn("open", "closed"),
			want: &EnumMismatchError{Resource: "items", Table: "items", Column: "status", Type: "status", Enum: true, Labels: []string{"open", "closed"}},
		},
		{
			name: "an enum the database's column is not", enum: declared, database: textColumn(),
			want: &EnumMismatchError{Resource: "items", Table: "items", Column: "status", Declared: []string{"open", "closed"}, Type: "text"},
		},
		{
			name: "its labels in another order", enum: declared, database: enumColumn("closed", "open"),
			want: &EnumMismatchError{Resource: "items", Table: "items", Column: "status", Declared: []string{"open", "closed"}, Type: "status", Enum: true, Labels: []string{"closed", "open"}},
		},
		{
			name: "a domain over an enum of other labels", enum: declared, database: domain,
			want: &EnumMismatchError{Resource: "items", Table: "items", Column: "status", Declared: []string{"open", "closed"}, Type: "status", Enum: true, Labels: []string{"open", "closed", "archived"}},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			desc := &backend.Resource{Table: "items", TableColumns: []backend.Column{{Name: "id"}, {Name: "status", Type: core.TypeInfo{Enum: tt.enum}}}}
			read := backend.CatalogRead{Columns: core.Catalog{"items": {"id": textColumn(), "status": tt.database}}}
			refusal, pending := judged(t, desc, read)
			require.NoError(t, pending)
			if tt.want == nil {
				assert.NoError(t, refusal)
				return
			}
			mismatch, ok := errors.AsType[*EnumMismatchError](refusal)
			require.True(t, ok, "%v", refusal)
			assert.Equal(t, tt.want, mismatch)
		})
	}
}

// A relation's columns are judged by the types the relation declares of
// them, in each table that holds them, and each refusal names the
// relation.
func TestJudge_EnumColumnsOfARelation(t *testing.T) {
	declared, err := core.NewEnum([]string{"open", "closed"})
	require.NoError(t, err)
	desc := taggedItems()
	desc.PatchRelations["tags"].TargetTypes = []core.TypeInfo{{Enum: declared}}
	read := backend.CatalogRead{Columns: core.Catalog{
		"items":     {"id": textColumn(), "name": textColumn()},
		"item_tags": {"item_id": textColumn(), "tag_id": textColumn()},
		"tags":      {"id": textColumn()},
	}}
	refusal, pending := judged(t, desc, read)
	require.NoError(t, pending)
	require.EqualError(t, refusal, strings.Join([]string{
		"quarry: items: relation tags: item_tags.tag_id: the resource declares enum labels (open, closed), and the database's column is text, not an enum",
		"quarry: items: relation tags: tags.id: the resource declares enum labels (open, closed), and the database's column is text, not an enum",
	}, "\n"))
}

// A key is held by the table's primary key, or by a valid unique index over
// every row whose columns all refuse NULL, whose columns are the key's or
// some of them, in any order, named as the database folds names. Any other
// is refused, naming each unique index the table holds and what keeps it
// from proving a key. A resource declared UnverifiedKey, and a read of no
// constraints, are judged by none.
func TestJudge_Key(t *testing.T) {
	const advice = "; declare a key it holds unique, or UnverifiedKey for a resource that only reads"
	for _, tt := range []struct {
		name string
		key  []string
		// indexes are the table's unique indexes; unread is a read of no
		// constraints.
		indexes    []backend.UniqueIndex
		unread     bool
		unverified bool
		fold       func(string) string
		// want is what the refusal says the table holds, "" for none.
		want string
	}{
		{name: "the primary key", key: []string{"id"}, indexes: []backend.UniqueIndex{{Name: "items_pkey", Columns: []string{"id"}, Primary: true}}},
		{name: "the primary key's columns in another order", key: []string{"sku", "id"}, indexes: []backend.UniqueIndex{{Columns: []string{"id", "sku"}, Primary: true}}},
		{name: "more columns than the primary key's", key: []string{"name", "id"}, indexes: []backend.UniqueIndex{{Columns: []string{"id"}, Primary: true}}},
		{name: "a primary key whose column may hold NULL", key: []string{"id"}, indexes: []backend.UniqueIndex{{Columns: []string{"id"}, Primary: true, Nullable: []string{"id"}}}},
		{name: "a unique index", key: []string{"sku"}, indexes: []backend.UniqueIndex{{Columns: []string{"id"}, Primary: true}, {Name: "items_sku", Columns: []string{"sku"}}}},
		{name: "a column as the database folds its name", key: []string{"id"}, indexes: []backend.UniqueIndex{{Columns: []string{"ID"}, Primary: true}}, fold: strings.ToLower},
		{
			name: "a column in another case", key: []string{"id"}, indexes: []backend.UniqueIndex{{Name: "items_pkey", Columns: []string{"ID"}, Primary: true}},
			want: "no primary key or unique constraint of its holds (id) unique; it holds items_pkey (ID), the key",
		},
		{
			name: "fewer columns than the primary key's", key: []string{"id"}, indexes: []backend.UniqueIndex{{Name: "items_pkey", Columns: []string{"id", "sku"}, Primary: true}},
			want: "no primary key or unique constraint of its holds (id) unique; it holds items_pkey (id, sku), the key",
		},
		{
			name: "a unique index whose column may hold NULL", key: []string{"sku", "name"}, indexes: []backend.UniqueIndex{{Name: "items_sku", Columns: []string{"sku", "name"}, Nullable: []string{"name"}}},
			want: "no primary key or unique constraint of its holds (sku, name) unique; it holds items_sku (sku, name) (name may be NULL)",
		},
		{
			name: "a partial unique index", key: []string{"sku"}, indexes: []backend.UniqueIndex{{Name: "items_sku", Columns: []string{"sku"}, LiveOn: "deleted_at"}},
			want: "no primary key or unique constraint of its holds (sku) unique; it holds items_sku (sku) where deleted_at IS NULL",
		},
		{
			name: "an index that is not valid", key: []string{"sku"}, indexes: []backend.UniqueIndex{{Name: "items_sku", Columns: []string{"sku"}, Invalid: true}},
			want: "no primary key or unique constraint of its holds (sku) unique; it holds items_sku (sku) (not a valid index)",
		},
		{name: "no unique index", key: []string{"id", "sku"}, want: "no primary key or unique constraint of its holds (id, sku) unique"},
		{name: "declared UnverifiedKey", key: []string{"id"}, unverified: true},
		{name: "a read of no constraints", key: []string{"id"}, unread: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			desc := &backend.Resource{Table: "items", Key: tt.key, KeyOption: "the key as declared", KeyUnverified: tt.unverified}
			read := backend.CatalogRead{Columns: core.Catalog{"items": {}}, FoldName: tt.fold}
			if !tt.unread {
				read.Constraints = map[string]backend.TableConstraints{"items": {Unique: tt.indexes}}
			}
			refusal, pending := judged(t, desc, read)
			require.NoError(t, pending)
			if tt.want == "" {
				assert.NoError(t, refusal)
				return
			}
			declaration, ok := errors.AsType[*DeclarationError](refusal)
			require.True(t, ok, "%v", refusal)
			want := &DeclarationError{Resource: "items", Table: "items", Declared: "the key as declared", Database: tt.want + advice}
			assert.Equal(t, want, declaration)
		})
	}
}

// A declared unique constraint is held by a unique index of the table over
// its columns, in any order, named as it is or unnamed, as SQLite names no
// clause's index, and over the same rows: every row for Unique, the rows
// its deleted column is NULL in for LiveUnique, the column's name folded
// as the database folds names. Any other is refused, naming what the table
// holds. A read of no constraints judges none.
func TestJudge_DeclaredUniques(t *testing.T) {
	sku := backend.Unique{Name: "items_sku", Columns: []string{"sku"}}
	skuName := backend.Unique{Name: "items_sku_name", Columns: []string{"sku", "name"}}
	liveSKU := backend.Unique{Name: "items_live_sku", Columns: []string{"sku"}, LiveOn: "deleted_at"}
	refusal := func(declared, database string) string {
		msg := "quarry: items: declares " + declared + ", which table items does not hold: " + database
		return msg
	}
	for _, tt := range []struct {
		name     string
		declared []backend.Unique
		// indexes are the table's unique indexes; unread is a read of no
		// constraints.
		indexes []backend.UniqueIndex
		unread  bool
		fold    func(string) string
		want    []string
	}{
		{
			name:     "a named index over its columns",
			declared: []backend.Unique{sku},
			indexes:  []backend.UniqueIndex{{Name: "items_sku", Columns: []string{"sku"}}},
		},
		{
			name:     "an unnamed index over its columns in another order",
			declared: []backend.Unique{skuName},
			indexes:  []backend.UniqueIndex{{Columns: []string{"name", "sku"}}},
		},
		{
			name:     "its columns as the database folds their names",
			declared: []backend.Unique{skuName},
			indexes:  []backend.UniqueIndex{{Columns: []string{"SKU", "Name"}}},
			fold:     strings.ToLower,
		},
		{
			name:     "an index of another name",
			declared: []backend.Unique{sku},
			indexes:  []backend.UniqueIndex{{Name: "other", Columns: []string{"sku"}}, {Name: "items_pkey", Columns: []string{"id"}, Primary: true}},
			want:     []string{refusal(`Unique("items_sku", "sku")`, "no unique index of its holds it; it holds other (sku), items_pkey (id), the key")},
		},
		{
			name:     "its name over other columns",
			declared: []backend.Unique{sku},
			indexes:  []backend.UniqueIndex{{Name: "items_sku", Columns: []string{"sku", "name"}}},
			want:     []string{refusal(`Unique("items_sku", "sku")`, "its unique index items_sku is over (sku, name)")},
		},
		{
			name:     "a subset of its columns",
			declared: []backend.Unique{skuName},
			indexes:  []backend.UniqueIndex{{Columns: []string{"sku"}}},
			want:     []string{refusal(`Unique("items_sku_name", "sku", "name")`, "no unique index of its holds it; it holds (sku)")},
		},
		{
			name:     "no unique index",
			declared: []backend.Unique{sku},
			want:     []string{refusal(`Unique("items_sku", "sku")`, "it holds no unique index")},
		},
		{
			name:     "each refused",
			declared: []backend.Unique{sku, skuName},
			indexes:  []backend.UniqueIndex{{Name: "items_pkey", Columns: []string{"id"}, Primary: true}},
			want: []string{
				refusal(`Unique("items_sku", "sku")`, "no unique index of its holds it; it holds items_pkey (id), the key"),
				refusal(`Unique("items_sku_name", "sku", "name")`, "no unique index of its holds it; it holds items_pkey (id), the key"),
			},
		},
		{
			name:     "LiveUnique, an index partial on its deleted column",
			declared: []backend.Unique{liveSKU},
			indexes:  []backend.UniqueIndex{{Name: "items_live_sku", Columns: []string{"sku"}, LiveOn: "deleted_at"}},
		},
		{
			name:     "LiveUnique, the deleted column as the database folds its name",
			declared: []backend.Unique{liveSKU},
			indexes:  []backend.UniqueIndex{{Columns: []string{"sku"}, LiveOn: "Deleted_At"}},
			fold:     strings.ToLower,
		},
		{
			name:     "LiveUnique, an index over every row",
			declared: []backend.Unique{liveSKU},
			indexes:  []backend.UniqueIndex{{Name: "items_live_sku", Columns: []string{"sku"}}},
			want:     []string{refusal(`LiveUnique("items_live_sku", "sku")`, "its unique index items_live_sku (sku) holds over every row: a constraint among the live rows alone is a unique index partial on deleted_at IS NULL")},
		},
		{
			name:     "LiveUnique, an index partial on another column",
			declared: []backend.Unique{liveSKU},
			indexes:  []backend.UniqueIndex{{Name: "items_live_sku", Columns: []string{"sku"}, LiveOn: "retired_at"}},
			want:     []string{refusal(`LiveUnique("items_live_sku", "sku")`, "its unique index items_live_sku (sku) where retired_at IS NULL is partial on another column than the deleted column deleted_at")},
		},
		{
			name:     "Unique, an index partial on the deleted column",
			declared: []backend.Unique{sku},
			indexes:  []backend.UniqueIndex{{Name: "items_sku", Columns: []string{"sku"}, LiveOn: "deleted_at"}},
			want:     []string{refusal(`Unique("items_sku", "sku")`, "its unique index items_sku (sku) where deleted_at IS NULL holds among the rows deleted_at is NULL in alone: declare it with LiveUnique")},
		},
		{
			name:     "a read of no constraints",
			declared: []backend.Unique{sku},
			unread:   true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			desc := &backend.Resource{
				Table:        "items",
				TableColumns: []backend.Column{{Name: "id"}, {Name: "sku"}, {Name: "name"}, {Name: "deleted_at"}},
				Unique:       tt.declared,
			}
			read := backend.CatalogRead{
				Columns:  core.Catalog{"items": {"id": textColumn(), "sku": textColumn(), "name": textColumn(), "deleted_at": textColumn()}},
				FoldName: tt.fold,
			}
			if !tt.unread {
				read.Constraints = map[string]backend.TableConstraints{"items": {Unique: tt.indexes}}
			}
			refusal, pending := judged(t, desc, read)
			require.NoError(t, pending)
			if tt.want == nil {
				assert.NoError(t, refusal)
				return
			}
			require.Error(t, refusal)
			assert.Equal(t, tt.want, strings.Split(refusal.Error(), "\n"))
			declaration, ok := errors.AsType[*DeclarationError](refusal)
			require.True(t, ok, "%v", refusal)
			assert.Equal(t, "items", declaration.Table)
		})
	}
}

// A has-many's OnDelete, declared or the default, holds to a foreign key
// of the related table that references the owner's columns from the
// relation's, paired in any order, whose ON DELETE carries it out:
// RESTRICT or NO ACTION for Restrict. Without one, or on a connection
// that enforces none, it is refused. Orphan holds where the connection
// enforces no such key. SetNull holds only where the key clears none but
// the columns the rule may (core.RelationSchema.SetNull). A read of no
// constraints judges none.
func TestJudge_DeleteRules(t *testing.T) {
	owner := backend.ForeignKey{Name: "kids_owner", Columns: []string{"owner_id", "owner_region"}, Referenced: "owners", ReferencedColumns: []string{"id", "region"}}
	with := func(fk backend.ForeignKey, onDelete string) backend.ForeignKey {
		fk.OnDelete = onDelete
		return fk
	}
	setting := func(fk backend.ForeignKey, columns ...string) backend.ForeignKey {
		fk.OnDelete, fk.SetColumns = "SET NULL", columns
		return fk
	}
	otherColumns := backend.ForeignKey{Name: "kids_other", Columns: []string{"owner_id", "owner_region"}, Referenced: "owners", ReferencedColumns: []string{"region", "id"}, OnDelete: "CASCADE"}
	otherTable := with(owner, "CASCADE")
	otherTable.Referenced = "regions"
	refusal := func(declared, database string) string {
		msg := "quarry: owners: declares " + declared + ", which table kids does not hold: " + database
		return msg
	}
	for _, tt := range []struct {
		name string
		// rule is the relation's OnDelete, and declared whether OnDelete
		// declares it rather than its being the default, Restrict.
		rule       core.DeleteRule
		declared   bool
		setNull    []string
		foreign    []backend.ForeignKey
		unenforced bool
		unread     bool
		want       string
	}{
		{name: "the default, RESTRICT", rule: core.DeleteRestrict, foreign: []backend.ForeignKey{with(owner, "RESTRICT")}},
		{name: "Restrict, NO ACTION", rule: core.DeleteRestrict, declared: true, foreign: []backend.ForeignKey{with(owner, "NO ACTION")}},
		{name: "Cascade, one of two that reference the owner", rule: core.DeleteCascade, declared: true, foreign: []backend.ForeignKey{with(owner, "NO ACTION"), with(owner, "CASCADE")}},
		{name: "SetNull, SET NULL", rule: core.DeleteSetNull, declared: true, setNull: []string{"owner_region", "owner_id"}, foreign: []backend.ForeignKey{with(owner, "SET NULL")}},
		{name: "SetNull, SET NULL of one column", rule: core.DeleteSetNull, declared: true, setNull: []string{"owner_region", "owner_id"}, foreign: []backend.ForeignKey{setting(owner, "owner_id")}},
		{name: "SetNull of one column, SET NULL of it", rule: core.DeleteSetNull, declared: true, setNull: []string{"owner_id"}, foreign: []backend.ForeignKey{with(owner, "SET NULL"), setting(owner, "owner_id")}},
		{
			name: "SetNull of one column, SET NULL of both", rule: core.DeleteSetNull, declared: true, setNull: []string{"owner_id"}, foreign: []backend.ForeignKey{with(owner, "SET NULL")},
			want: refusal(`OnDelete(SetNull) of relation "kids"`, "its foreign key kids_owner (owner_id, owner_region) REFERENCES owners (id, region) ON DELETE SET NULL; SetNull clears (owner_id) alone, and the key clears (owner_region) too"),
		},
		{
			name: "SetNull of one column, SET NULL of the other", rule: core.DeleteSetNull, declared: true, setNull: []string{"owner_id"}, foreign: []backend.ForeignKey{setting(owner, "owner_region")},
			want: refusal(`OnDelete(SetNull) of relation "kids"`, "its foreign key kids_owner (owner_id, owner_region) REFERENCES owners (id, region) ON DELETE SET NULL (owner_region); SetNull clears (owner_id) alone, and the key clears (owner_region) too"),
		},
		{
			name: "SetNull, SET DEFAULT", rule: core.DeleteSetNull, declared: true, foreign: []backend.ForeignKey{with(owner, "SET DEFAULT")},
			want: refusal(`OnDelete(SetNull) of relation "kids"`, "its foreign key kids_owner (owner_id, owner_region) REFERENCES owners (id, region) ON DELETE SET DEFAULT"),
		},
		{
			name: "the default, CASCADE", rule: core.DeleteRestrict, foreign: []backend.ForeignKey{with(owner, "CASCADE")},
			want: refusal(`OnDelete(Restrict) of relation "kids" (the default)`, "its foreign key kids_owner (owner_id, owner_region) REFERENCES owners (id, region) ON DELETE CASCADE"),
		},
		{
			name: "a foreign key over other pairs, and one of another table", rule: core.DeleteCascade, declared: true, foreign: []backend.ForeignKey{otherColumns, otherTable},
			want: refusal(`OnDelete(Cascade) of relation "kids"`, "no foreign key of its references owners (region, id) from (owner_region, owner_id); OnDelete(Orphan) declares a relation the schema enforces none of"),
		},
		{
			name: "the default, no foreign key", rule: core.DeleteRestrict,
			want: refusal(`OnDelete(Restrict) of relation "kids" (the default)`, "no foreign key of its references owners (region, id) from (owner_region, owner_id); OnDelete(Orphan) declares a relation the schema enforces none of"),
		},
		{
			name: "a declared rule on a connection that enforces no foreign key", rule: core.DeleteCascade, declared: true, foreign: []backend.ForeignKey{with(owner, "CASCADE")}, unenforced: true,
			want: refusal(`OnDelete(Cascade) of relation "kids"`, "the connection enforces no foreign key (PRAGMA foreign_keys is off)"),
		},
		{
			name: "the default on a connection that enforces no foreign key", rule: core.DeleteRestrict, foreign: []backend.ForeignKey{with(owner, "RESTRICT")}, unenforced: true,
			want: refusal(`OnDelete(Restrict) of relation "kids" (the default)`, "the connection enforces no foreign key (PRAGMA foreign_keys is off)"),
		},
		{name: "Orphan, no foreign key", rule: core.DeleteOrphan, declared: true},
		{name: "Orphan, a foreign key of other pairs", rule: core.DeleteOrphan, declared: true, foreign: []backend.ForeignKey{otherColumns}},
		{name: "Orphan, a foreign key the connection does not enforce", rule: core.DeleteOrphan, declared: true, foreign: []backend.ForeignKey{with(owner, "NO ACTION")}, unenforced: true},
		{
			name: "Orphan, a foreign key that sets NULL", rule: core.DeleteOrphan, declared: true, foreign: []backend.ForeignKey{with(owner, "SET NULL")},
			want: refusal(`OnDelete(Orphan) of relation "kids"`, "its foreign key kids_owner (owner_id, owner_region) REFERENCES owners (id, region) ON DELETE SET NULL"),
		},
		{name: "a read of no constraints", rule: core.DeleteCascade, declared: true, unread: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			kids := &core.RelationSchema{
				Kind: core.HasMany, JoinTable: "kids",
				SourceColumns: []string{"owner_region", "owner_id"}, SourceTypes: []core.TypeInfo{{}, {}},
				TargetColumns: []string{"id"}, TargetTypes: []core.TypeInfo{{}},
				OwnerKey: []string{"region", "id"}, OnDelete: tt.rule, OnDeleteDeclared: tt.declared, SetNull: tt.setNull,
			}
			desc := &backend.Resource{
				Table:          "owners",
				TableColumns:   []backend.Column{{Name: "region"}, {Name: "id"}},
				PatchRelations: map[string]*core.RelationSchema{"kids": kids},
			}
			read := backend.CatalogRead{
				Columns: core.Catalog{
					"owners": {"region": textColumn(), "id": textColumn()},
					"kids":   {"id": textColumn(), "owner_region": textColumn(), "owner_id": textColumn()},
				},
				ForeignKeysUnenforced: tt.unenforced,
			}
			if !tt.unread {
				read.Constraints = map[string]backend.TableConstraints{"kids": {Foreign: tt.foreign}}
			}
			refusal, pending := judged(t, desc, read)
			require.NoError(t, pending)
			if tt.want == "" {
				assert.NoError(t, refusal)
				return
			}
			require.EqualError(t, refusal, tt.want)
			declaration, ok := errors.AsType[*DeclarationError](refusal)
			require.True(t, ok, "%v", refusal)
			assert.Equal(t, "kids", declaration.Table)
		})
	}

	// Where both tables are tenant-scoped, a foreign key that pairs the
	// related table's tenant column with the owner's beside the relation's
	// columns references the owner, and its ON DELETE judges the rule.
	tenantPaired := backend.ForeignKey{Name: "kids_owner", Columns: []string{"tenant_id", "owner_id"}, Referenced: "owners", ReferencedColumns: []string{"tenant_id", "id"}, OnDelete: "CASCADE"}
	for _, tt := range []struct {
		name     string
		rule     core.DeleteRule
		declared bool
		want     string
	}{
		{name: "tenant-scoped, Cascade, a key that pairs the tenants and cascades", rule: core.DeleteCascade, declared: true},
		{
			name: "tenant-scoped, the default, a key that pairs the tenants and cascades", rule: core.DeleteRestrict,
			want: refusal(`OnDelete(Restrict) of relation "kids" (the default)`, "its foreign key kids_owner (tenant_id, owner_id) REFERENCES owners (tenant_id, id) ON DELETE CASCADE"),
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			kids := &core.RelationSchema{
				Kind: core.HasMany, JoinTable: "kids",
				SourceColumns: []string{"owner_id"}, SourceTypes: []core.TypeInfo{{}},
				TargetColumns: []string{"id"}, TargetTypes: []core.TypeInfo{{}},
				OwnerKey: []string{"id"}, TenantColumn: "tenant_id", OnDelete: tt.rule, OnDeleteDeclared: tt.declared,
			}
			desc := &backend.Resource{
				Table:          "owners",
				Tenant:         "tenant_id",
				TableColumns:   []backend.Column{{Name: "id"}, {Name: "tenant_id"}},
				PatchRelations: map[string]*core.RelationSchema{"kids": kids},
			}
			read := backend.CatalogRead{
				Columns: core.Catalog{
					"owners": {"id": textColumn(), "tenant_id": textColumn()},
					"kids":   {"id": textColumn(), "tenant_id": textColumn(), "owner_id": textColumn()},
				},
				Constraints: map[string]backend.TableConstraints{"kids": {Foreign: []backend.ForeignKey{tenantPaired}}},
			}
			refusal, pending := judged(t, desc, read)
			require.NoError(t, pending)
			if tt.want == "" {
				assert.NoError(t, refusal)
				return
			}
			require.EqualError(t, refusal, tt.want)
		})
	}
}

// A belongs-to is held by its table's foreign keys. An enforced one needs a
// key the connection enforces from its columns to the target's, which pairs
// the tenant columns too when the reference holds the tenant, so the schema
// refuses a row naming another tenant's row; without the inverse has-many,
// whose OnDelete then judges it, the key restricts a delete. An Unenforced
// one needs none the connection enforces from its columns. A read of no
// constraints judges none.
func TestJudge_References(t *testing.T) {
	tenanted := backend.ForeignKey{Name: "kids_owner", Columns: []string{"tenant_id", "owner_id"}, Referenced: "owners", ReferencedColumns: []string{"tenant_id", "id"}, OnDelete: "NO ACTION"}
	reversed := backend.ForeignKey{Name: "kids_owner", Columns: []string{"owner_id", "tenant_id"}, Referenced: "owners", ReferencedColumns: []string{"id", "tenant_id"}, OnDelete: "RESTRICT"}
	bare := backend.ForeignKey{Name: "kids_owner_id", Columns: []string{"owner_id"}, Referenced: "owners", ReferencedColumns: []string{"id"}, OnDelete: "NO ACTION"}
	cascading := tenanted
	cascading.OnDelete = "CASCADE"
	refusal := func(declared, database string) string {
		msg := "quarry: kids: declares " + declared + ", which table kids does not hold: " + database
		return msg
	}
	enforced := `BelongsTo(owners, "owner_id") of relation "owner"`
	unenforced := `BelongsTo(owners, "owner_id", Unenforced()) of relation "owner"`
	reference := backend.Reference{Relation: "owner", Columns: []string{"owner_id"}, Table: "owners", Referenced: []string{"id"}, Tenant: "tenant_id", Enforced: true}
	policyScoped := reference
	policyScoped.Tenant = ""
	inverse := reference
	inverse.Inverse = true
	unenforcedReference := reference
	unenforcedReference.Enforced = false
	for _, tt := range []struct {
		name       string
		reference  backend.Reference
		foreign    []backend.ForeignKey
		unenforced bool
		unread     bool
		want       string
	}{
		{name: "enforced, the key of the tenant's rows", reference: reference, foreign: []backend.ForeignKey{tenanted}},
		{name: "enforced, the key with its pairs in another order", reference: reference, foreign: []backend.ForeignKey{reversed}},
		{
			name: "enforced, a key that does not pair the tenants", reference: reference, foreign: []backend.ForeignKey{bare},
			want: refusal(enforced, "no foreign key of it references owners (id, tenant_id) from (owner_id, tenant_id); its foreign key kids_owner_id (owner_id) REFERENCES owners (id) ON DELETE NO ACTION"),
		},
		{name: "enforced, no key", reference: reference, want: refusal(enforced, "no foreign key of it references owners (id, tenant_id) from (owner_id, tenant_id)")},
		{
			name: "enforced, a key that cascades with no has-many", reference: reference, foreign: []backend.ForeignKey{cascading},
			want: refusal(enforced, "its foreign key kids_owner (tenant_id, owner_id) REFERENCES owners (tenant_id, id) ON DELETE CASCADE; a delete of a row it names is restricted unless a has-many over its columns declares the OnDelete the key carries out"),
		},
		{name: "enforced, a key that cascades with the inverse has-many", reference: inverse, foreign: []backend.ForeignKey{cascading}},
		{name: "enforced, holding no tenant, a key of the column alone", reference: policyScoped, foreign: []backend.ForeignKey{bare}},
		{
			name: "enforced, a connection that enforces no key", reference: reference, foreign: []backend.ForeignKey{tenanted}, unenforced: true,
			want: refusal(enforced, "the connection enforces no foreign key (PRAGMA foreign_keys is off)"),
		},
		{name: "Unenforced, no key", reference: unenforcedReference},
		{name: "Unenforced, a key of another table", reference: unenforcedReference, foreign: []backend.ForeignKey{{Name: "kids_region", Columns: []string{"owner_id"}, Referenced: "regions", ReferencedColumns: []string{"id"}}}},
		{
			name: "Unenforced, the key of the tenant's rows", reference: unenforcedReference, foreign: []backend.ForeignKey{tenanted},
			want: refusal(unenforced, "its foreign key kids_owner (tenant_id, owner_id) REFERENCES owners (tenant_id, id) ON DELETE NO ACTION; Unenforced declares a relation the schema enforces no foreign key of"),
		},
		{
			name: "Unenforced, a key of the column alone", reference: unenforcedReference, foreign: []backend.ForeignKey{bare},
			want: refusal(unenforced, "its foreign key kids_owner_id (owner_id) REFERENCES owners (id) ON DELETE NO ACTION; Unenforced declares a relation the schema enforces no foreign key of"),
		},
		{name: "Unenforced, a key the connection does not enforce", reference: unenforcedReference, foreign: []backend.ForeignKey{tenanted}, unenforced: true},
		{name: "a read of no constraints", reference: reference, unread: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			desc := &backend.Resource{
				Table:        "kids",
				Tenant:       "tenant_id",
				TableColumns: []backend.Column{{Name: "id"}, {Name: "tenant_id"}, {Name: "owner_id"}},
				References:   []backend.Reference{tt.reference},
			}
			read := backend.CatalogRead{
				Columns: core.Catalog{
					"kids":   {"id": textColumn(), "tenant_id": textColumn(), "owner_id": textColumn()},
					"owners": {"id": textColumn(), "tenant_id": textColumn()},
				},
				ForeignKeysUnenforced: tt.unenforced,
			}
			if !tt.unread {
				read.Constraints = map[string]backend.TableConstraints{"kids": {Foreign: tt.foreign}}
			}
			refusal, pending := judged(t, desc, read)
			require.NoError(t, pending)
			if tt.want == "" {
				assert.NoError(t, refusal)
				return
			}
			require.EqualError(t, refusal, tt.want)
			declaration, ok := errors.AsType[*DeclarationError](refusal)
			require.True(t, ok, "%v", refusal)
			assert.Equal(t, "kids", declaration.Table)
		})
	}
}
