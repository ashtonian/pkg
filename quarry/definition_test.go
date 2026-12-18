//go:build unit

package quarry_test

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

type issue struct {
	ID        string     `json:"id"         db:"id"         quarry:"filter,sort"`
	TenantID  string     `json:"tenant_id"  db:"tenant_id"`
	Title     string     `json:"title"      db:"title"      quarry:"filter,patch" required:"create,replace"`
	State     string     `json:"state"      db:"state"      quarry:"filter,patch" enum:"open,closed"`
	Kind      string     `json:"kind"       db:"kind"       quarry:"filter,create"`
	Note      *string    `json:"note"       db:"note"       quarry:"patch"`
	Secret    string     `json:"secret"     db:"secret"     quarry:"server"`
	Serial    int64      `json:"serial"     db:"serial"`
	Version   int64      `json:"version"    db:"version"`
	CreatedAt time.Time  `json:"created_at" db:"created_at"`
	UpdatedAt *time.Time `json:"updated_at" db:"updated_at"`
	DeletedAt *time.Time `json:"deleted_at" db:"deleted_at"`
}

// issueOptions are the declaration every issue test starts from.
func issueOptions(opts ...quarry.ResourceOption) []quarry.ResourceOption {
	base := []quarry.ResourceOption{
		quarry.TenantColumn("tenant_id"), quarry.DeletedColumn("deleted_at"),
		quarry.CreatedAt("created_at"), quarry.UpdatedAt("updated_at"),
	}
	all := slices.Concat(base, opts)
	return all
}

type issueKeys struct{}

func (issueKeys) NewKey(context.Context) (quarry.Key, error) {
	key := quarry.Key{"t-1"}
	return key, nil
}

// A definition needs no provider: its schema document is the one a
// resource bound from it alone registers, and each resource bound from it
// holds schemas of its own, so a relation a model declares reaches neither
// the definition, nor a resource bound from the definition alone, nor the
// resource another model binds from it.
func TestDefinition_BindsResourcesOfTheirOwn(t *testing.T) {
	def, err := quarry.Define[issue]("tickets", issueOptions()...)
	require.NoError(t, err)
	assert.Equal(t, "tickets", def.Table())
	declared := def.Schema()

	alone, err := def.Bind(onPostgres)
	require.NoError(t, err)
	reg := quarry.NewSchemaRegistry()
	require.NoError(t, quarry.RegisterResource(reg, alone))
	assert.Equal(t, declared, reg.SchemaFor("tickets"), "the definition's document is a bound resource's")

	parts, err := quarry.Define[schemaDocPart]("ticket_parts", quarry.TenantColumn("tenant_id"))
	require.NoError(t, err)
	related, err := quarry.NewModel(quarry.Related(def, "parts", quarry.HasMany(parts, "entity_id")))
	require.NoError(t, err)
	other, err := quarry.NewModel(quarry.Related(parts, "ticket", quarry.BelongsTo(def, "entity_id")))
	require.NoError(t, err)
	relatedBound := quarrytest.BindModel(t, related, onPostgres)
	otherBound := quarrytest.BindModel(t, other, onPostgres)
	withParts := quarry.Of(relatedBound, def)
	withoutParts := quarry.Of(otherBound, def)
	assert.Contains(t, withParts.FilterSchema().Fields, "parts")
	assert.Contains(t, related.Schema(def).Filter.Fields, "parts", "the model's document")
	assert.NotContains(t, alone.FilterSchema().Fields, "parts", "a resource bound from the definition alone")
	assert.NotContains(t, withoutParts.FilterSchema().Fields, "parts", "the resource another model binds")
	assert.NotContains(t, other.Schema(def).Filter.Fields, "parts", "another model's document")
	assert.NotContains(t, def.Schema().Filter.Fields, "parts", "the definition")

	_, err = def.Bind(nil)
	assert.ErrorContains(t, err, "quarry: tickets: no provider")
}

// roleColumns are the accessors a Definition and a Resource share for the
// column of each scoping and lifecycle role.
type roleColumns interface {
	TenantColumnName() string
	DeletedColumnName() string
	CreatedAtColumnName() string
	UpdatedAtColumnName() string
	VersionColumnName() string
}

// A definition and a resource bound from it name each role's column as
// the declaration named it, and none for a role it does not declare,
// without allocating.
func TestDefinition_ReportsTheColumnOfEachRole(t *testing.T) {
	declared := quarry.MustDefine[issue]("tickets", issueOptions(quarry.VersionColumn("version"))...)
	bound, err := declared.Bind(onPostgres)
	require.NoError(t, err)
	bare := quarry.MustDefine[issue]("tickets")
	bareBound, err := bare.Bind(onPostgres)
	require.NoError(t, err)
	for _, tt := range []struct {
		role   string
		column func(roleColumns) string
		want   string
	}{
		{"TenantColumn", roleColumns.TenantColumnName, "tenant_id"},
		{"DeletedColumn", roleColumns.DeletedColumnName, "deleted_at"},
		{"CreatedAt", roleColumns.CreatedAtColumnName, "created_at"},
		{"UpdatedAt", roleColumns.UpdatedAtColumnName, "updated_at"},
		{"VersionColumn", roleColumns.VersionColumnName, "version"},
	} {
		t.Run(tt.role, func(t *testing.T) {
			for name, r := range map[string]roleColumns{"definition": declared, "resource": bound} {
				assert.Equal(t, tt.want, tt.column(r), "%s declaring it", name)
			}
			for name, r := range map[string]roleColumns{"definition": bare, "resource": bareBound} {
				assert.Empty(t, tt.column(r), "%s declaring none", name)
			}
			var r roleColumns = bound
			allocs := testing.AllocsPerRun(100, func() {
				_ = tt.column(r)
			})
			assert.Zero(t, allocs)
		})
	}
}

// Bind takes what has effects, which a definition declares it needs and
// never holds: it refuses a dependency the definition needs and is not
// given, one it does not declare, and one given nil or twice.
func TestBind_HoldsTheDependenciesToTheDefinition(t *testing.T) {
	note := func(context.Context) (any, error) { return "n", nil }
	generated := quarry.MustDefine[issue]("tickets", issueOptions(quarry.GeneratedKeys(), quarry.GeneratedDefault("note"))...)
	client := quarry.MustDefine[issue]("tickets", issueOptions(quarry.Default("state", "open"))...)
	either := quarry.MustDefine[issue]("tickets", issueOptions(quarry.ClientOrGeneratedKeys())...)
	_, err := generated.Bind(onPostgres, quarry.WithKeyGenerator(issueKeys{}), quarry.WithDefaultFunc("note", note), quarry.WithClock(time.Now))
	require.NoError(t, err)
	_, err = client.Bind(onPostgres)
	require.NoError(t, err)
	_, err = either.Bind(onPostgres, quarry.WithKeyGenerator(issueKeys{}))
	require.NoError(t, err)

	for _, tc := range []struct {
		name string
		def  *quarry.Definition[issue]
		opts []quarry.BindOption
		is   error
		want string
	}{
		{"generated keys without a generator", generated, []quarry.BindOption{quarry.WithDefaultFunc("note", note)},
			quarry.ErrBindOptionMissing, `quarry: tickets: the definition needs a bind option it was not given: GeneratedKeys needs WithKeyGenerator`},
		{"client or generated keys without a generator", either, nil,
			quarry.ErrBindOptionMissing, `quarry: tickets: the definition needs a bind option it was not given: ClientOrGeneratedKeys needs WithKeyGenerator`},
		{"a generated default without its function", generated, []quarry.BindOption{quarry.WithKeyGenerator(issueKeys{})},
			quarry.ErrBindOptionMissing, `GeneratedDefault column "note" needs WithDefaultFunc`},
		{"a generator of client keys", client, []quarry.BindOption{quarry.WithKeyGenerator(issueKeys{})},
			quarry.ErrBindOptionUndeclared, `quarry: tickets: a bind option the definition does not declare: WithKeyGenerator, and the keys come from client`},
		{"the function of a constant default", client, []quarry.BindOption{quarry.WithDefaultFunc("state", note)},
			quarry.ErrBindOptionUndeclared, `WithDefaultFunc column "state", which declares no GeneratedDefault`},
		{"the function of no default", client, []quarry.BindOption{quarry.WithDefaultFunc("note", note)},
			quarry.ErrBindOptionUndeclared, `WithDefaultFunc column "note", which declares no GeneratedDefault`},
		{"a nil generator", generated, []quarry.BindOption{quarry.WithKeyGenerator(nil), quarry.WithDefaultFunc("note", note)},
			nil, `quarry: tickets: WithKeyGenerator has no KeyGenerator`},
		{"a nil clock", client, []quarry.BindOption{quarry.WithClock(nil)}, nil, `quarry: tickets: WithClock has no clock`},
		{"a nil function", generated, []quarry.BindOption{quarry.WithKeyGenerator(issueKeys{}), quarry.WithDefaultFunc("note", nil)},
			nil, `WithDefaultFunc column "note" has no function`},
		{"a clock given twice", client, []quarry.BindOption{quarry.WithClock(time.Now), quarry.WithClock(time.Now)}, nil, `WithClock is given 2 times`},
		{"a generator given twice", generated, []quarry.BindOption{quarry.WithKeyGenerator(issueKeys{}), quarry.WithKeyGenerator(issueKeys{}), quarry.WithDefaultFunc("note", note)},
			nil, `WithKeyGenerator is given 2 times`},
		{"a function given twice", generated, []quarry.BindOption{quarry.WithKeyGenerator(issueKeys{}), quarry.WithDefaultFunc("note", note), quarry.WithDefaultFunc("note", note)},
			nil, `WithDefaultFunc column "note" is given twice`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.def.Bind(onPostgres, tc.opts...)
			require.ErrorContains(t, err, tc.want)
			if tc.is != nil {
				require.ErrorIs(t, err, tc.is)
			}
		})
	}

	_, err = quarry.New[issue](onPostgres, "tickets", quarry.GeneratedKeys())
	require.ErrorIs(t, err, quarry.ErrBindOptionMissing, "New binds as Bind does")
}

func TestMustDefine_PanicsWithDefinesError(t *testing.T) {
	assert.PanicsWithError(t, `quarry: tickets: CreatedAt column "nope" is not a column of the resource`, func() {
		quarry.MustDefine[issue]("tickets", quarry.CreatedAt("nope"))
	})
}

// Define holds every write declaration to the resource it declares,
// naming the option and the column.
func TestDefine_RefusesWriteDeclarations(t *testing.T) {
	type written struct {
		ID      string    `json:"id"      db:"id"`
		Stamp   string    `json:"stamp"   db:"stamp"`
		Patched time.Time `json:"patched" db:"patched" quarry:"patch"`
	}
	type twoWords struct {
		ID   string `json:"id"   db:"id"`
		Name string `json:"name" db:"name" quarry:"patch,create"`
	}
	type tagged struct {
		ID   string   `json:"id"   db:"id"`
		Tags []string `json:"tags" db:"tags"`
	}
	type requiredAlone struct {
		ID   string `json:"id"   db:"id"`
		Name string `json:"name" db:"name" quarry:"filter,required"`
	}
	type defaultTagged struct {
		ID   string `json:"id"   db:"id"`
		Name string `json:"name" db:"name" quarry:"patch" default:"n"`
	}
	type requiredUnwritten struct {
		ID   string `json:"id"   db:"id"`
		Kind string `json:"kind" db:"kind" quarry:"create" required:"create,patch"`
	}
	define := func(opts ...quarry.ResourceOption) func() error {
		f := func() error {
			_, err := quarry.Define[issue]("tickets", issueOptions(opts...)...)
			return err
		}
		return f
	}
	for _, tc := range []struct {
		name  string
		build func() error
		want  string
	}{
		{"a lifecycle column of no field", func() error {
			_, err := quarry.Define[issue]("tickets", quarry.UpdatedAt("nope"))
			return err
		}, `UpdatedAt column "nope" is not a column of the resource`},
		{"the key as a lifecycle column", func() error {
			_, err := quarry.Define[written]("rows", quarry.CreatedAt("id"))
			return err
		}, `CreatedAt column "id" is the key, tenant or deleted column`},
		{"the deleted column as a lifecycle column", func() error {
			_, err := quarry.Define[issue]("tickets", quarry.DeletedColumn("deleted_at"), quarry.UpdatedAt("deleted_at"))
			return err
		}, `UpdatedAt column "deleted_at" is the key, tenant or deleted column`},
		{"two lifecycle options on one column", func() error {
			_, err := quarry.Define[issue]("tickets", quarry.CreatedAt("created_at"), quarry.UpdatedAt("created_at"))
			return err
		}, `CreatedAt and UpdatedAt both name column "created_at"`},
		{"a stamp of text", func() error {
			_, err := quarry.Define[written]("rows", quarry.UpdatedAt("stamp"))
			return err
		}, `UpdatedAt column "stamp" is string, not timestamp`},
		{"a lifecycle column a client writes", func() error {
			_, err := quarry.Define[written]("rows", quarry.UpdatedAt("patched"))
			return err
		}, `UpdatedAt column "patched" is tagged patch: quarry writes it`},
		{"a computed lifecycle column", func() error {
			_, err := quarry.Define[written]("rows", quarry.UpdatedAt("stamp"), quarry.ReadExpr("stamp", quarry.SQL("now()")))
			return err
		}, `UpdatedAt column "stamp" is computed (ReadExpr)`},
		{"parser options that set the clock", define(quarry.ParserOptions(func(c *core.ParserConfig) { c.Clock = time.Now })),
			`quarry: tickets: parser options set the clock, which is the resource's: give it to Bind (WithClock)`},
		{"a default of a field no write sets", define(quarry.Default("serial", 1)), `Default column "serial" is a field no write sets`},
		{"a default of a required field", define(quarry.Default("title", "x")), `Default column "title" is required on create and replace, where a body always names it, so the default never applies there`},
		{"a default its field refuses", define(quarry.Default("state", "lost")), `Default column "state"`},
		{"a default of the right type for another", define(quarry.Default("note", 7)), `Default column "note"`},
		{"two defaults of one column", define(quarry.Default("state", "open"), quarry.DatabaseDefault("state")), `Default and DatabaseDefault both default column "state"`},
		{"a generated default of a required field", define(quarry.GeneratedDefault("title")), `GeneratedDefault column "title" is required on create and replace, where a body always names it`},
		{"a generated default of a field no write sets", define(quarry.GeneratedDefault("serial")), `GeneratedDefault column "serial" is a field no write sets`},
		{"a default on a write that requires its field", define(quarry.Default("title", "x", quarry.DefaultOn(core.WriteReplace))), `Default column "title" is required on replace, where a body always names it`},
		{"a default on patch", define(quarry.Default("state", "open", quarry.DefaultOn(core.WriteCreate, core.WritePatch))), `Default column "state": DefaultOn lists patch, but a patch writes no row whole, so it leaves no column out for a default to fill`},
		{"a generated default on patch", define(quarry.GeneratedDefault("note", quarry.DefaultOn(core.WritePatch))), `GeneratedDefault column "note": DefaultOn lists patch`},
		{"a default on no write", define(quarry.Default("state", "open", quarry.DefaultOn())), `Default column "state": DefaultOn lists no write`},
		{"a default on what is no write", define(quarry.Default("state", "open", quarry.DefaultOn(core.WriteOperations(8)))), `Default column "state": DefaultOn lists 0x8, which is no write`},
		{"a default scoped twice", define(quarry.Default("state", "open", quarry.DefaultOn(core.WriteCreate), quarry.DefaultOn(core.WriteReplace))), `Default column "state" is given DefaultOn 2 times; list its writes in one`},
		{"a default of a lifecycle column", define(quarry.Default("created_at", time.Time{})), `Default column "created_at" is the key, tenant, deleted or a lifecycle column`},
		{"a database default of a written field", define(quarry.DatabaseDefault("note")), `DatabaseDefault column "note" is a field the resource writes`},
		{"a database default of the key", define(quarry.DatabaseDefault("id")), `DatabaseDefault column "id" is the key, tenant, deleted or a lifecycle column`},
		{"a constraint name no identifier", define(quarry.Unique("a-b", "title")), `Unique constraint name "a-b" is not a SQL identifier`},
		{"a constraint declared twice", define(quarry.Unique("u", "title"), quarry.Unique("u", "kind")), `Unique constraint "u" is declared twice`},
		{"a constraint of no column", define(quarry.Unique("u")), `Unique constraint "u" names no column`},
		{"a constraint of no field", define(quarry.Unique("u", "nope")), `Unique constraint "u": column "nope" is not a column of the resource`},
		{"a constraint naming a column twice", define(quarry.Unique("u", "title", "title")), `Unique constraint "u" names column "title" twice`},
		{"a constraint of a computed column", func() error {
			_, err := quarry.Define[written]("rows", quarry.Unique("u", "stamp"), quarry.ReadExpr("stamp", quarry.SQL("now()")))
			return err
		}, `Unique constraint "u": column "stamp" is computed (ReadExpr)`},
		{"a constraint of an array", func() error {
			_, err := quarry.Define[tagged]("rows", quarry.Unique("u", "tags"))
			return err
		}, `Unique constraint "u": column "tags" holds array values; a unique constraint's columns hold scalars, which every provider compares alike`},
		{"a constraint of the key's columns", func() error {
			_, err := quarry.Define[written]("rows", quarry.Unique("u", "id"))
			return err
		}, `Unique constraint "u" names the key's columns, which the key holds unique already`},
		{"two constraints of one set of columns", define(quarry.Unique("a", "title", "kind"), quarry.Unique("b", "kind", "title")), `Unique constraints "a" and "b" name the same columns`},
		{"a live constraint without a deleted column", func() error {
			_, err := quarry.Define[written]("rows", quarry.LiveUnique("u", "stamp"))
			return err
		}, `LiveUnique constraint "u": the resource declares no deleted column (DeletedColumn), so every row is live: declare it with Unique`},
		{"a live constraint of no field", define(quarry.LiveUnique("u", "nope")), `LiveUnique constraint "u": column "nope" is not a column of the resource`},
		{"a live and a plain constraint of one set of columns", define(quarry.Unique("a", "tenant_id", "kind"), quarry.LiveUnique("b", "kind", "tenant_id")), `Unique constraints "a" and "b" name the same columns`},
		{"a negative limit", define(quarry.WriteLimits(quarry.Limits{MaxRows: -1})), `WriteLimits: MaxRows -1, MaxParameters 0 and MaxPairs 0 must not be negative`},
		{"a negative pair limit", define(quarry.WriteLimits(quarry.Limits{MaxPairs: -1})), `WriteLimits: MaxRows 0, MaxParameters 0 and MaxPairs -1 must not be negative`},
		{"an operation not served", define(quarry.Operations(quarry.OperationQuery)), `Operations: the resource serves no "query" operation`},
		{"a restore of a resource without a deleted column", func() error {
			_, err := quarry.Define[written]("rows", quarry.Operations(quarry.OperationRestore))
			return err
		}, `Operations: the resource serves no "restore" operation`},
		{"an operation named twice", define(quarry.Operations(quarry.OperationList, quarry.OperationList)), `Operations: "list" is named twice`},
		{"two writability words", func() error {
			_, err := quarry.Define[twoWords]("rows")
			return err
		}, `field Name: quarry tag names patch and create: a field is written one way`},
		{"required as a capability", func() error {
			_, err := quarry.Define[requiredAlone]("rows")
			return err
		}, `field Name: quarry tag capability required is the required tag: write required:"create,replace" for a patch field, required:"create" for a create field`},
		{"a field's default tag", func() error {
			_, err := quarry.Define[defaultTagged]("rows")
			return err
		}, `field Name: default:"n" defaults a typed document's member; a column's default is the resource's quarry.Default or quarry.GeneratedDefault option`},
		{"required on a write that does not write the field", func() error {
			_, err := quarry.Define[requiredUnwritten]("rows")
			return err
		}, `field Kind: required:"create,patch" names patch, which does not write a create field`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.ErrorContains(t, tc.build(), tc.want)
		})
	}
}

// The schema document states how a resource's rows are written: the
// operations it serves, where a created row's key comes from, the create
// and replace bodies with their required members and constant defaults,
// and the verbs that take each field.
func TestSchema_StatesTheWrites(t *testing.T) {
	doc := quarry.MustDefine[issue]("tickets", issueOptions(quarry.Default("state", "open"), quarry.GeneratedDefault("note"))...).Schema()
	assert.Equal(t, []string{"list", "facets", "get", "create", "replace", "update", "delete", "restore"}, doc.Operations)
	assert.Equal(t, "client", doc.KeySource)

	require.NotNil(t, doc.Create)
	assert.ElementsMatch(t, []string{"id", "title", "state", "kind", "note"}, slices.Collect(maps.Keys(doc.Create.Fields)))
	assert.True(t, doc.Create.Fields["id"].Required, "a client key")
	assert.True(t, doc.Create.Fields["title"].Required)
	assert.JSONEq(t, `"open"`, string(doc.Create.Fields["state"].Default))
	assert.Nil(t, doc.Create.Fields["note"].Default, "a default computed per row")
	require.NotNil(t, doc.Replace)
	assert.ElementsMatch(t, []string{"title", "state", "note"}, slices.Collect(maps.Keys(doc.Replace.Fields)))
	assert.JSONEq(t, `"open"`, string(doc.Replace.Fields["state"].Default))

	onCreate := quarry.MustDefine[issue]("tickets", issueOptions(quarry.Default("state", "open", quarry.DefaultOn(core.WriteCreate)))...).Schema()
	assert.JSONEq(t, `"open"`, string(onCreate.Create.Fields["state"].Default), "a default on create")
	assert.Nil(t, onCreate.Replace.Fields["state"].Default, "is no replace's")
	assert.True(t, onCreate.Replace.Fields["state"].Required, "which cannot reset a column that holds no NULL")
	onReplace := quarry.MustDefine[issue]("tickets", issueOptions(quarry.Default("state", "open", quarry.DefaultOn(core.WriteReplace)))...).Schema()
	assert.Nil(t, onReplace.Create.Fields["state"].Default, "a default on replace is no create's")
	assert.JSONEq(t, `"open"`, string(onReplace.Replace.Fields["state"].Default))
	assert.False(t, onReplace.Replace.Fields["state"].Required, "a replace resets the column to it")

	every := []string{"create", "replace", "update"}
	fields := doc.Filter.Fields
	assert.Equal(t, []string{"create"}, fields["id"].Writable)
	assert.Equal(t, every, fields["title"].Writable)
	assert.Equal(t, []string{"create"}, fields["kind"].Writable)

	generated := quarry.MustDefine[issue]("tickets", issueOptions(quarry.GeneratedKeys(), quarry.Operations(quarry.OperationList))...).Schema()
	assert.Equal(t, []string{"list"}, generated.Operations)
	discovered := quarry.MustDefine[issue]("tickets", issueOptions(quarry.Operations())...).Schema()
	assert.Empty(t, discovered.Operations, "Operations() names no verb")
	encoded, err := json.Marshal(discovered)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), `"operations"`, "the document offers none")
	assert.Equal(t, "generated", generated.KeySource)
	assert.NotContains(t, generated.Create.Fields, "id", "a generated key is no member of a create body")
	assert.Empty(t, generated.Filter.Fields["id"].Writable)
	database := quarry.MustDefine[issue]("tickets", issueOptions(quarry.DatabaseKeys())...).Schema()
	assert.Equal(t, "database", database.KeySource)
	either := quarry.MustDefine[issue]("tickets", issueOptions(quarry.ClientOrGeneratedKeys())...).Schema()
	assert.Equal(t, "client_or_generated", either.KeySource)
	require.Contains(t, either.Create.Fields, "id", "a create body may name the key")
	assert.False(t, either.Create.Fields["id"].Required, "or leave it to the server")
	assert.True(t, either.Create.Fields["title"].Required)
	assert.Equal(t, []string{"create"}, either.Filter.Fields["id"].Writable)
}

// The declared UpdatedAt stamp is the later of the resource clock and a
// step past the stored stamp, which the plan's statement shows. A call's
// stamps go beside it, a call's stamp of the column replacing the rule and
// a later stamp of a column an earlier one; the columns quarry writes
// itself take none, and a counter column moves only when a call
// increments it.
func TestUpdateOptions_StampBesideTheLifecycleColumns(t *testing.T) {
	at := time.Date(2026, 11, 2, 8, 0, 0, 0, time.UTC)
	clock := func() time.Time { return at }
	r, err := quarry.MustDefine[issue]("tickets", issueOptions()...).Bind(onPostgres, quarry.WithClock(clock))
	require.NoError(t, err)
	p, err := r.ParseMergePatch([]byte(`{"title":"t"}`))
	require.NoError(t, err)
	scope := quarry.Scope{Tenant: "t1"}

	plan, err := r.BuildUpdate(p, quarry.ByID("a"), scope)
	require.NoError(t, err)
	assert.Contains(t, ownerOf(t, plan).SQL, `SET "title" = $1, "updated_at" = GREATEST($2, "updated_at" + INTERVAL '1 microseconds') `)
	assert.Equal(t, core.FormatTimestamp(at), ownerOf(t, plan).Args[1], "the resource clock")

	later := at.Add(time.Hour)
	plan, err = r.BuildUpdate(p, quarry.ByID("a"), scope, quarry.Stamp("updated_at", later.Add(time.Hour)), quarry.Stamp("updated_at", later))
	require.NoError(t, err)
	assert.Contains(t, ownerOf(t, plan).SQL, `SET "title" = $1, "updated_at" = $2 `)
	assert.Equal(t, core.FormatTimestamp(later), ownerOf(t, plan).Args[1], "the call's last stamp of the column")

	plan, err = r.BuildUpdate(p, quarry.ByID("a"), scope, quarry.Increment("version"))
	require.NoError(t, err)
	assert.Contains(t, ownerOf(t, plan).SQL, `SET "title" = $1, "updated_at" = GREATEST($2, "updated_at" + INTERVAL '1 microseconds'), "version" = "version" + 1 `, "a version column is data, moved by the call")

	for _, tc := range []struct {
		name string
		opt  quarry.UpdateOption
		want string
	}{
		{"the creation stamp", quarry.Stamp("created_at", at), `stamp: writes the CreatedAt column "created_at", which quarry writes`},
		{"the deleted column", quarry.Stamp("deleted_at", at), `stamp: writes the deleted column "deleted_at"`},
		{"the updated stamp as a counter", quarry.Increment("updated_at"), `increment: writes the UpdatedAt column "updated_at", which quarry writes`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := r.BuildUpdate(p, quarry.ByID("a"), scope, tc.opt)
			assert.ErrorContains(t, err, tc.want)
		})
	}
}

// A restore's plan clears the deleted column and stamps UpdatedAt on the
// target's rows, deleted or not, reading them first so a live row is left
// unchanged; a resource without a deleted column refuses it.
func TestBuildRestore_ClearsTheDeletedColumn(t *testing.T) {
	r, err := quarry.MustDefine[issue]("tickets", issueOptions()...).Bind(onPostgres)
	require.NoError(t, err)
	scope := quarry.Scope{Tenant: "t1"}
	plan, err := r.BuildRestore(quarry.ByID("a"), scope)
	require.NoError(t, err)
	assert.Contains(t, ownerOf(t, plan, quarry.Key{"a"}).SQL, `"deleted_at" = NULL`)
	assert.Contains(t, ownerOf(t, plan, quarry.Key{"a"}).SQL, `"updated_at" = GREATEST($`)
	assert.NotContains(t, ownerOf(t, plan, quarry.Key{"a"}).SQL, `"deleted_at" IS NULL`, "a restore reaches deleted rows")
	assert.NotNil(t, plan.Current, "a restore reads its targets, so a live row is left unchanged")
	assert.Equal(t, quarry.OperationRestore, plan.Describe().Operation)

	bare, err := quarry.New[issue](onPostgres, "bare_tickets", quarry.TenantColumn("tenant_id"))
	require.NoError(t, err)
	_, err = bare.BuildRestore(quarry.ByID("a"), scope)
	require.ErrorIs(t, err, quarry.ErrUnsupported)
}

// A target of keys is bounded before anything is composed, and a filter's
// bound reaches the plan: its reads stop a row past it.
func TestBuildUpdate_BoundsItsTargets(t *testing.T) {
	r, err := quarry.MustDefine[issue]("tickets", issueOptions(quarry.WriteLimits(quarry.Limits{MaxRows: 2}))...).Bind(onPostgres)
	require.NoError(t, err)
	p, err := r.ParseMergePatch([]byte(`{"title":"t"}`))
	require.NoError(t, err)
	scope := quarry.Scope{Tenant: "t1"}
	_, err = r.BuildUpdate(p, quarry.ByIDs("a", "b", "c"), scope)
	require.ErrorIs(t, err, quarry.ErrTooManyRows)
	plan, err := r.BuildUpdate(p, quarry.ByIDs("a", "b"), scope)
	require.NoError(t, err)
	assert.Zero(t, plan.MaxRows, "a target of keys is bounded by its keys")

	f, err := r.ParseFilterMap(map[string]any{"title": "x"})
	require.NoError(t, err)
	plan, err = r.BuildUpdate(p, quarry.ByFilter(f), scope)
	require.NoError(t, err)
	assert.Equal(t, 2, plan.MaxRows)
	require.NotNil(t, plan.Lock)
	assert.Contains(t, plan.Lock.SQL, " LIMIT 3 FOR UPDATE")
	plan, err = r.BuildUpdate(p, quarry.ByFilter(f), scope, quarry.WithLimits(quarry.Limits{MaxRows: 5}))
	require.NoError(t, err)
	assert.Equal(t, 5, plan.MaxRows)
}

func TestDefine_JSONDefaultUsesStoredKeySpelling(t *testing.T) {
	type record struct {
		ID     string         `json:"id" db:"id"`
		Values map[int]string `json:"values" db:"values" quarry:"patch"`
	}
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{"canonical", `{"1":"one"}`, ""},
		{"alternate", `{"01":"one"}`, "does not preserve its decoded key spelling"},
		{"collision", `{"1":"one","01":"another"}`, "both encode as"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := json.RawMessage(tc.raw)
			_, err := quarry.Define[record]("records", quarry.ColumnType("values", core.SQLJSONB), quarry.Default("values", doc))
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, `Default column "values"`)
			require.ErrorContains(t, err, tc.want)
		})
	}
}
