//go:build unit

package quarry_test

import (
	"net/url"
	"strings"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/providertest"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
	"github.com/ashtonian/pkg/quarry/patch"
)

// One `$some` is one correlated EXISTS over the target's live rows in the
// tenant, its predicates on one aliased row.
func TestDeclaredRelations_SQL(t *testing.T) {
	r := quarrytest.RelationResources(t, onPostgres)
	plan := relationPlan(t, r.Devices, `{"commands":{"$some":{"status":"pending","attempts":{"$gt":2}}}}`, quarrytest.RelationScopeT1())
	assert.Contains(t, plan.Page.SQL, `EXISTS (SELECT 1 FROM "commands" WHERE "commands"."device_id" = "devices"."id" AND "commands"."tenant_id" = $1 AND "commands"."deleted_at" IS NULL AND ("commands"."attempts" > $2 AND "commands"."status" = $3))`)

	plan = relationPlan(t, r.Devices, `{"tags":{"$some":{"label":"red"}}}`, quarrytest.RelationScopeT1())
	assert.Contains(t, plan.Page.SQL, `EXISTS (SELECT 1 FROM "device_tags" "rel1__" JOIN "tags" ON "tags"."id" = "rel1__"."tag_id" WHERE "rel1__"."device_id" = "devices"."id" AND "rel1__"."tenant_id" = $1 AND "tags"."tenant_id" = $2 AND "tags"."deleted_at" IS NULL AND "tags"."label" = $3)`)

	assets := relationPlan(t, r.Assets, `{"parent":{"$is":{"name":"root"}}}`, quarry.Scope{Tenant: "t1"})
	assert.Contains(t, assets.Page.SQL, `EXISTS (SELECT 1 FROM "assets" "assets_rel1__" WHERE "assets_rel1__"."id" = "assets"."parent_id" AND "assets_rel1__"."tenant_id" = $1 AND "assets_rel1__"."name" = $2)`, "the target is aliased away from its owner")
}

func relationPlan(t *testing.T, r interface {
	ParseList(url.Values) (*quarry.ListRequest, error)
}, f string, s quarry.Scope) *quarry.ListPlan {
	t.Helper()
	req, err := r.ParseList(url.Values{filter.ParamFilter: {f}})
	require.NoError(t, err)
	switch res := r.(type) {
	case *quarry.Resource[quarrytest.RelDevice]:
		plan, err := res.BuildList(req, s)
		require.NoError(t, err)
		return plan
	case *quarry.Resource[quarrytest.RelAsset]:
		plan, err := res.BuildList(req, s)
		require.NoError(t, err)
		return plan
	}
	t.Fatalf("unexpected resource %T", r)
	return nil
}

func TestDeclaredRelations_Refuse(t *testing.T) {
	r := quarrytest.RelationResources(t, onPostgres)
	for _, tc := range []struct {
		name, filter string
		code         string
	}{
		{"an unknown target field", `{"commands":{"$some":{"colour":"red"}}}`, filter.ECodeUnknownField.String()},
		{"$is on a collection", `{"commands":{"$is":{}}}`, filter.ECodeInvalidOperator.String()},
		{"$some on a belongs-to", `{"type":{"$some":{}}}`, filter.ECodeInvalidOperator.String()},
		{"a non-object target filter", `{"commands":{"$some":"c1"}}`, filter.ECodeInvalidJSON.String()},
		{"three levels deep", `{"commands":{"$some":{"device":{"$is":{"commands":{"$some":{}}}}}}}`, filter.ECodeDepthExceeded.String()},
		{"a key equality three levels deep", `{"commands":{"$some":{"device":{"$is":{"commands":"c1"}}}}}`, filter.ECodeDepthExceeded.String()},
		{"a key set three levels deep", `{"commands":{"$some":{"device":{"$is":{"commands":{"$in":["c1"]}}}}}}`, filter.ECodeDepthExceeded.String()},
		{"a key inequality three levels deep", `{"commands":{"$some":{"device":{"$is":{"commands":{"$ne":"c1"}}}}}}`, filter.ECodeDepthExceeded.String()},
		{"a key exclusion three levels deep", `{"commands":{"$some":{"device":{"$is":{"commands":{"$nin":["c1"]}}}}}}`, filter.ECodeDepthExceeded.String()},
		{"a key NULL test three levels deep", `{"commands":{"$some":{"device":{"$is":{"commands":{"$null":true}}}}}}`, filter.ECodeDepthExceeded.String()},
		{"nine relation predicates", `{"$and":[` + strings.Repeat(`{"commands":{"$some":{}}},`, 8) + `{"commands":{"$some":{}}}]}`, filter.ECodeMaxConditions.String()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := r.Devices.ParseList(url.Values{filter.ParamFilter: {tc.filter}})
			var pe *core.ParseError
			require.ErrorAs(t, err, &pe)
			assert.Equal(t, tc.code, pe.Code, pe.Message)
		})
	}

	_, err := r.Devices.ParseList(url.Values{filter.ParamFilter: {`{"commands":{"$some":{"device":"d1"}}}`}})
	require.NoError(t, err, "a key comparison two levels deep")

	req, err := r.Devices.ParseList(url.Values{filter.ParamFilter: {`{"type":{"$is":{}}}`}})
	require.NoError(t, err)
	_, err = r.Devices.BuildList(req, quarry.Scope{Tenant: "t1"})
	assert.ErrorIs(t, err, filter.ErrRelatedPolicyRequired, "a policy-scoped relation needs the target's policy")
}

func TestRelate_RefusesBadDeclarations(t *testing.T) {
	commands := quarry.MustNew[quarrytest.RelCommand](onPostgres, "commands", quarry.TenantColumn("tenant_id"))
	for name, tc := range map[string]struct {
		relName string
		rel     quarry.Relation
	}{
		"unknown foreign key":     {"commands", quarry.HasMany(commands, "devise_id")},
		"unknown owner column":    {"commands", quarry.HasMany(commands, "device_id", quarry.References("nope"))},
		"unknown belongs-to key":  {"command", quarry.BelongsTo(commands, "type_id", quarry.References("nope"))},
		"existing field":          {"name", quarry.HasMany(commands, "device_id")},
		"system field":            {"tenant_id", quarry.HasMany(commands, "device_id")},
		"not an identifier":       {"my commands", quarry.HasMany(commands, "device_id")},
		"pair table identifiers":  {"tags", quarry.ManyToMany(commands, quarry.Through("pairs", "device id", "tag_id"))},
		"references on a pairing": {"tags", quarry.ManyToMany(commands, quarry.Through("pairs", "device_id", "tag_id"), quarry.References("id"))},
	} {
		t.Run(name, func(t *testing.T) {
			devices := quarry.MustNew[quarrytest.RelDevice](onPostgres, "devices", quarry.TenantColumn("tenant_id"))
			assert.Error(t, devices.Relate(tc.relName, tc.rel))
		})
	}
}

// OnDelete is a has-many's: a belongs-to's owner holds the foreign key,
// and a hard delete removes a many-to-many's pairs. SetNull needs a
// foreign key that holds NULL, and a rule is one of the four.
func TestRelate_RefusesADeleteRuleItCannotCarryOut(t *testing.T) {
	commands := quarry.MustNew[quarrytest.RelCommand](onPostgres, "commands", quarry.TenantColumn("tenant_id"))
	for name, tc := range map[string]struct {
		relName string
		rel     quarry.Relation
		want    string
	}{
		"a rule of a belongs-to": {"command", quarry.BelongsTo(commands, "type_id", quarry.OnDelete(quarry.Cascade)), "a belongs-to's owner is the row holding the foreign key"},
		"a rule of a many-to-many": {"pairs", quarry.ManyToMany(commands, quarry.Through("device_commands", "device_id", "command_id"), quarry.OnDelete(quarry.Cascade)),
			"a hard delete removes a Writable many-to-many's pairs"},
		"set null over a foreign key that holds none": {"commands", quarry.HasMany(commands, "device_id", quarry.OnDelete(quarry.SetNull)),
			`OnDelete(SetNull) sets foreign key "device_id" of commands to NULL, which string cannot hold`},
		"no rule": {"commands", quarry.HasMany(commands, "device_id", quarry.OnDelete(quarry.DeleteRule(9))), "is no rule: Restrict, Cascade, SetNull or Orphan"},
	} {
		t.Run(name, func(t *testing.T) {
			devices := quarry.MustNew[quarrytest.RelDevice](onPostgres, "devices", quarry.TenantColumn("tenant_id"))
			err := devices.Relate(tc.relName, tc.rel)
			require.ErrorContains(t, err, tc.want)
		})
	}
	devices := quarry.MustNew[quarrytest.RelDevice](onPostgres, "devices", quarry.TenantColumn("tenant_id"))
	require.NoError(t, devices.Relate("commands", quarry.HasMany(commands, "device_id", quarry.OnDelete(quarry.Cascade))))
	assert.Equal(t, core.DeleteCascade, devices.FilterSchema().Fields["commands"].Relation.OnDelete)
	require.NoError(t, devices.Relate("history", quarry.HasMany(commands, "device_id", quarry.OnDelete(quarry.Orphan))), "a foreign key that holds no NULL")
	types := quarry.MustNew[quarrytest.RelDevice](onPostgres, "device_types", quarry.TenantColumn("tenant_id"))
	require.NoError(t, types.Relate("devices", quarry.HasMany(devices, "type_id", quarry.OnDelete(quarry.SetNull))), "a foreign key that holds NULL")
	require.NoError(t, types.Relate("restricted", quarry.HasMany(devices, "type_id")))
	restricted := types.FilterSchema().Fields["restricted"].Relation
	assert.Equal(t, core.DeleteRestrict, restricted.OnDelete, "the default")
	assert.False(t, restricted.OnDeleteDeclared)
}

type keyedLine struct {
	ID     string          `json:"id"      db:"id"      quarry:"filter,sort"`
	TierID decimal.Decimal `json:"tier_id" db:"tier_id" quarry:"filter"`
	Weight float64         `json:"weight"  db:"weight"  quarry:"filter"`
}

type keyedTier struct {
	ID     decimal.Decimal `json:"id"      db:"id"      quarry:"filter,sort"`
	LineID string          `json:"line_id" db:"line_id" quarry:"filter"`
}

type keyedNote struct {
	ID     string         `json:"id"      db:"id"      quarry:"filter,sort"`
	LineID string         `json:"line_id" db:"line_id" quarry:"filter"`
	Weight float64        `json:"weight"  db:"weight"  quarry:"filter"`
	Meta   map[string]any `json:"meta"    db:"meta"`
}

type taggedWeights struct {
	ID      string    `json:"id" db:"id" quarry:"filter,sort"`
	Weights []float64 `json:"-"  db:"-"  quarry:"filter" relation:"line_weights,line_id,weight_id"`
}

type taggedByWeight struct {
	ID     string   `json:"id"     db:"id"     quarry:"filter,sort"`
	Weight float64  `json:"weight" db:"weight"`
	Tags   []string `json:"-"      db:"-"      quarry:"filter" relation:"line_tags,line_id,tag_id,weight"`
}

type taggedDocs struct {
	ID   string           `json:"id" db:"id" quarry:"filter,sort"`
	Docs []map[string]any `json:"-"  db:"-"  quarry:"filter" relation:"line_docs,line_id,doc"`
}

// A relation correlates on scalar keys of any type, each column compared
// as a filter compares its type. A document has no equality to join by,
// and paired columns of two types no comparison.
func TestRelate_CorrelatesOnScalarKeys(t *testing.T) {
	tiers := quarry.MustNew[keyedTier](onPostgres, "tiers")
	notes := quarry.MustNew[keyedNote](onPostgres, "notes")
	for name, tc := range map[string]struct {
		relName string
		rel     quarry.Relation
		want    string
	}{
		"decimal target key, belongs-to": {relName: "tier", rel: quarry.BelongsTo(tiers, "tier_id")},
		"decimal target key, has-many":   {relName: "tiers", rel: quarry.HasMany(tiers, "line_id")},
		"decimal target key, pair table": {relName: "tiers", rel: quarry.ManyToMany(tiers, quarry.Through("line_tiers", "line_id", "tier_id"))},
		"float columns paired":           {relName: "notes", rel: quarry.HasMany(notes, "weight", quarry.References("weight"))},
		"string and float paired": {
			relName: "notes", rel: quarry.HasMany(notes, "weight"),
			want: "lines.id is string and notes.weight, its pair, is float; paired columns hold one kind of key",
		},
		"document column": {
			relName: "notes", rel: quarry.HasMany(notes, "meta"),
			want: "notes.meta is json; a relation correlates on scalar keys",
		},
	} {
		t.Run(name, func(t *testing.T) {
			lines := quarry.MustNew[keyedLine](onPostgres, "lines")
			err := lines.Relate(tc.relName, tc.rel)
			if tc.want == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tc.want)
		})
	}

	_, err := quarry.New[taggedWeights](onPostgres, "lines")
	require.NoError(t, err, "float target keys")
	_, err = quarry.New[taggedByWeight](onPostgres, "lines")
	require.NoError(t, err, "a float owner key")
	_, err = quarry.New[taggedDocs](onPostgres, "lines")
	assert.ErrorContains(t, err, "target column doc is json; a relation correlates on scalar keys")
}

// A key comparison that reaches the builder without the parser — a policy
// constraint naming the relation — still tests only visible related rows,
// and flat parameters are parsed as the JSON filter is.
func TestDeclaredRelations_EveryEntryReachesOnlyVisibleRows(t *testing.T) {
	r := quarrytest.RelationResources(t, onPostgres)
	s := quarrytest.RelationScopeT1()
	s.Policy = &filter.PolicyConstraints{Constraints: []*filter.PolicyConstraint{{Field: "commands", Operator: filter.OpEq, Value: "c4"}}}
	plan, err := r.Devices.BuildList(nil, s)
	require.NoError(t, err)
	assert.Contains(t, plan.Page.SQL, `"commands"."deleted_at" IS NULL`, "the policy's key comparison is a relation predicate")

	req, err := r.Devices.ParseList(url.Values{"commands": {"c1"}})
	require.NoError(t, err)
	plan, err = r.Devices.BuildList(req, s)
	require.NoError(t, err)
	assert.Equal(t, 2, strings.Count(plan.Page.SQL, `"commands"."deleted_at" IS NULL`), plan.Page.SQL)
}

// A relation's label and description reach schema discovery as a column's
// tags do.
func TestRelate_DescribeReachesDiscovery(t *testing.T) {
	commands := quarry.MustNew[quarrytest.RelCommand](onPostgres, "commands", quarry.TenantColumn("tenant_id"))
	devices := quarry.MustNew[quarrytest.RelDevice](onPostgres, "devices", quarry.TenantColumn("tenant_id"))
	devices.MustRelate("commands", quarry.HasMany(commands, "device_id", quarry.Describe("Commands", "Commands sent to the device")))
	reg := quarry.NewSchemaRegistry()
	require.NoError(t, quarry.RegisterResource(reg, devices))

	f := reg.SchemaFor("devices").Filter.Fields["commands"]
	require.NotNil(t, f)
	assert.Equal(t, "Commands", f.Label)
	assert.Equal(t, "Commands sent to the device", f.Description)
}

func crResources(t *testing.T) (*quarry.Resource[quarrytest.CrStock], *quarry.Resource[quarrytest.CrMove], *quarry.Resource[quarrytest.CrTag]) {
	t.Helper()
	stock, err := quarry.New[quarrytest.CrStock](onSQLite, "cr_stock", quarry.PrimaryKey("warehouse_id", "sku"))
	require.NoError(t, err)
	moves, err := quarry.New[quarrytest.CrMove](onSQLite, "cr_moves")
	require.NoError(t, err)
	tags, err := quarry.New[quarrytest.CrTag](onSQLite, "cr_tags")
	require.NoError(t, err)
	return stock, moves, tags
}

// A relation's columns pair by position with the key they hold: as many,
// each named once, each a column of its table holding the same kind of key
// as its pair. Errors name the relation and the columns.
func TestRelate_CompositeKeyDeclarations(t *testing.T) {
	key := []string{"warehouse_id", "sku"}
	for _, tt := range []struct {
		name    string
		owner   string
		rel     func(stock *quarry.Resource[quarrytest.CrStock], moves *quarry.Resource[quarrytest.CrMove], tags *quarry.Resource[quarrytest.CrTag]) quarry.Relation
		wantErr string
	}{
		{
			name:  "has-many on the owner's key",
			owner: "stock",
			rel: func(_ *quarry.Resource[quarrytest.CrStock], moves *quarry.Resource[quarrytest.CrMove], _ *quarry.Resource[quarrytest.CrTag]) quarry.Relation {
				rel := quarry.HasMany(moves, key, quarry.Includable(), quarry.Facetable())
				return rel
			},
		},
		{
			name:  "belongs-to the target's key",
			owner: "moves",
			rel: func(stock *quarry.Resource[quarrytest.CrStock], _ *quarry.Resource[quarrytest.CrMove], _ *quarry.Resource[quarrytest.CrTag]) quarry.Relation {
				rel := quarry.BelongsTo(stock, key)
				return rel
			},
		},
		{
			name:  "many-to-many from the key",
			owner: "stock",
			rel: func(_ *quarry.Resource[quarrytest.CrStock], _ *quarry.Resource[quarrytest.CrMove], tags *quarry.Resource[quarrytest.CrTag]) quarry.Relation {
				rel := quarry.ManyToMany(tags, quarry.Through("cr_stock_tags", key, "tag_id"), quarry.Includable(), quarry.Facetable(), quarry.Writable())
				return rel
			},
		},
		{
			name:  "many-to-many to the key",
			owner: "tags",
			rel: func(stock *quarry.Resource[quarrytest.CrStock], _ *quarry.Resource[quarrytest.CrMove], _ *quarry.Resource[quarrytest.CrTag]) quarry.Relation {
				rel := quarry.ManyToMany(stock, quarry.Through("cr_stock_tags", "tag_id", key), quarry.Includable(), quarry.Facetable(), quarry.Writable())
				return rel
			},
		},
		{
			name:  "has-many foreign key shorter than the key",
			owner: "stock",
			rel: func(_ *quarry.Resource[quarrytest.CrStock], moves *quarry.Resource[quarrytest.CrMove], _ *quarry.Resource[quarrytest.CrTag]) quarry.Relation {
				rel := quarry.HasMany(moves, "sku")
				return rel
			},
			wantErr: `relation "rel": foreign key (sku) pairs by position with cr_stock's key (warehouse_id, sku), so it names as many columns`,
		},
		{
			name:  "belongs-to foreign key naming a column twice",
			owner: "moves",
			rel: func(stock *quarry.Resource[quarrytest.CrStock], _ *quarry.Resource[quarrytest.CrMove], _ *quarry.Resource[quarrytest.CrTag]) quarry.Relation {
				rel := quarry.BelongsTo(stock, []string{"sku", "sku"})
				return rel
			},
			wantErr: `foreign key names "sku" twice`,
		},
		{
			name:  "paired columns of different key kinds",
			owner: "moves",
			rel: func(stock *quarry.Resource[quarrytest.CrStock], _ *quarry.Resource[quarrytest.CrMove], _ *quarry.Resource[quarrytest.CrTag]) quarry.Relation {
				rel := quarry.BelongsTo(stock, []string{"code", "sku"})
				return rel
			},
			wantErr: "cr_moves.code is string and cr_stock.warehouse_id, its pair, is int",
		},
		{
			name:  "unknown foreign key column",
			owner: "stock",
			rel: func(_ *quarry.Resource[quarrytest.CrStock], moves *quarry.Resource[quarrytest.CrMove], _ *quarry.Resource[quarrytest.CrTag]) quarry.Relation {
				rel := quarry.HasMany(moves, []string{"warehouse_id", "skew"})
				return rel
			},
			wantErr: `foreign key "skew" is not a column of cr_moves`,
		},
		{
			name:  "pair table source shorter than the owner's key",
			owner: "stock",
			rel: func(_ *quarry.Resource[quarrytest.CrStock], _ *quarry.Resource[quarrytest.CrMove], tags *quarry.Resource[quarrytest.CrTag]) quarry.Relation {
				rel := quarry.ManyToMany(tags, quarry.Through("cr_stock_tags", "stock_id", "tag_id"))
				return rel
			},
			wantErr: "pair table cr_stock_tags's source (stock_id) pairs by position with cr_stock's key (warehouse_id, sku), so it names as many columns",
		},
		{
			name:  "pair table target longer than the target's key",
			owner: "stock",
			rel: func(_ *quarry.Resource[quarrytest.CrStock], _ *quarry.Resource[quarrytest.CrMove], tags *quarry.Resource[quarrytest.CrTag]) quarry.Relation {
				rel := quarry.ManyToMany(tags, quarry.Through("cr_stock_tags", key, []string{"tag_id", "kind"}))
				return rel
			},
			wantErr: "pair table cr_stock_tags's target (tag_id, kind) pairs by position with cr_tags's key (id), so it names as many columns",
		},
		{
			name:  "include on another owner column",
			owner: "stock",
			rel: func(_ *quarry.Resource[quarrytest.CrStock], moves *quarry.Resource[quarrytest.CrMove], _ *quarry.Resource[quarrytest.CrTag]) quarry.Relation {
				rel := quarry.HasMany(moves, "sku", quarry.References("sku"), quarry.Includable())
				return rel
			},
			wantErr: "an include groups related keys by the owner's key (warehouse_id, sku), and the relation correlates on sku",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stock, moves, tags := crResources(t)
			owners := map[string]interface {
				Relate(string, quarry.Relation) error
			}{"stock": stock, "moves": moves, "tags": tags}
			err := owners[tt.owner].Relate("rel", tt.rel(stock, moves, tags))
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// A relation to a key of several columns names no one value: its field
// takes the NULL tests and the relation predicates, not a key comparison,
// and the schema document lists its operators so.
func TestRelate_CompositeTargetField(t *testing.T) {
	stock, moves, tags := crResources(t)
	require.NoError(t, moves.Relate("stock", quarry.BelongsTo(stock, []string{"warehouse_id", "sku"})))
	require.NoError(t, tags.Relate("stock", quarry.ManyToMany(stock, quarry.Through("cr_stock_tags", "tag_id", []string{"warehouse_id", "sku"}), quarry.Indexed())))

	for _, doc := range []string{
		`{"stock":{"$is":{"name":"bolt"}}}`,
		`{"stock":{"$is_not":{"sku":"a"}}}`,
		`{"stock":{"$null":true}}`,
	} {
		_, err := moves.ParseFilter(doc)
		require.NoError(t, err, doc)
	}
	for _, doc := range []string{`{"stock":{"$some":{"warehouse_id":1}}}`, `{"stock":{"$none":{}}}`, `{"stock":{"$null":false}}`} {
		_, err := tags.ParseFilter(doc)
		require.NoError(t, err, doc)
	}
	for _, doc := range []string{`{"stock":"a"}`, `{"stock":{"$in":[[1,"a"]]}}`} {
		_, err := tags.ParseFilter(doc)
		require.Error(t, err, doc)
	}

	reg := quarry.NewSchemaRegistry()
	require.NoError(t, quarry.RegisterResource(reg, tags))
	field := reg.SchemaFor("cr_tags").Filter.Fields["stock"]
	assert.Equal(t, core.FieldTypeArray, field.DataType)
	assert.Subset(t, field.Operators, []filter.FilterOperator{filter.OpNull, filter.OpNotNull, filter.OpSome, filter.OpNone})
	for _, op := range []filter.FilterOperator{filter.OpEq, filter.OpNe, filter.OpIn, filter.OpNin} {
		assert.NotContains(t, field.Operators, op)
	}
}

// A membership whose target key has several columns takes each key as an
// array of a value per column, each normalized as its column, and a repeat
// once; the schema document describes each column.
func TestRelate_CompositeMembership(t *testing.T) {
	stock, _, tags := crResources(t)
	require.NoError(t, tags.Relate("stock", quarry.ManyToMany(stock, quarry.Through("cr_stock_tags", "tag_id", []string{"warehouse_id", "sku"}), quarry.Writable())))

	parsed, err := tags.ParseMergePatch([]byte(`{"stock":[[1,"a"],[1,"a"],[2,"b"]]}`))
	require.NoError(t, err)
	assert.Equal(t, []any{core.Key{int64(1), "a"}, core.Key{int64(2), "b"}}, parsed.Operations[0].Value)

	for _, body := range []string{`{"stock":[[1]]}`, `{"stock":[[1,"a","x"]]}`, `{"stock":["1:a"]}`, `{"stock":[["one","a"]]}`} {
		_, err := tags.ParseMergePatch([]byte(body))
		requireCode(t, err, patch.ECodePatchValueInvalid.String())
	}

	reg := quarry.NewSchemaRegistry()
	require.NoError(t, quarry.RegisterResource(reg, tags))
	path := reg.SchemaFor("cr_tags").Patch.Paths["/stock"]
	require.NotNil(t, path)
	assert.True(t, path.Relation)
	assert.Equal(t, []*quarry.RelationKeyResponse{{DataType: core.FieldTypeInt, NumberKind: "int64"}, {DataType: core.FieldTypeString}}, path.Key)
}

type crPairTag struct {
	ID    string       `json:"id"    db:"id"    quarry:"filter,sort"`
	Stock []crStockRef `json:"stock" db:"-"     relation:"cr_stock_tags,tag_id,warehouse_id+sku" quarry:"filter,include,facet,patch" indexed:"true"`
}

type crStockRef struct {
	WarehouseID int64  `db:"warehouse_id" json:",string"`
	SKU         string `db:"sku"`
}

// A pair table tagged with a target key of several columns is typed by the
// struct its field holds: the filter takes only the NULL tests, and the
// membership each key as an array of a value per column, as a declared
// relation's; the schema document describes each column, its wire form
// included.
func TestRelationTag_CompositeTarget(t *testing.T) {
	tags, err := quarry.New[crPairTag](onSQLite, "cr_tags")
	require.NoError(t, err)

	for _, doc := range []string{`{"stock":{"$null":true}}`, `{"stock":{"$null":false}}`, `{"stock":{"$exists":true}}`} {
		_, err := tags.ParseFilter(doc)
		require.NoError(t, err, doc)
	}
	for _, doc := range []string{`{"stock":"a"}`, `{"stock":{"$in":[[1,"a"]]}}`, `{"stock":{"$some":{}}}`} {
		_, err := tags.ParseFilter(doc)
		require.Error(t, err, doc)
	}

	parsed, err := tags.ParseMergePatch([]byte(`{"stock":[["1","a"],["1","a"],["2","b"]]}`))
	require.NoError(t, err)
	assert.Equal(t, []any{core.Key{int64(1), "a"}, core.Key{int64(2), "b"}}, parsed.Operations[0].Value)
	for _, body := range []string{`{"stock":[["1"]]}`, `{"stock":["1:a"]}`, `{"stock":[["one","a"]]}`} {
		_, err := tags.ParseMergePatch([]byte(body))
		requireCode(t, err, patch.ECodePatchValueInvalid.String())
	}

	reg := quarry.NewSchemaRegistry()
	require.NoError(t, quarry.RegisterResource(reg, tags))
	schema := reg.SchemaFor("cr_tags")
	field := schema.Filter.Fields["stock"]
	assert.Equal(t, core.FieldTypeArray, field.DataType)
	assert.ElementsMatch(t, []filter.FilterOperator{filter.OpNull, filter.OpNotNull, filter.OpExists}, field.Operators)
	path := schema.Patch.Paths["/stock"]
	require.NotNil(t, path)
	assert.True(t, path.Relation)
	assert.Equal(t, []*quarry.RelationKeyResponse{{DataType: core.FieldTypeInt, NumberKind: "int64", Wire: core.WireString}, {DataType: core.FieldTypeString}}, path.Key)
}

// A tagged field whose target key has several columns refuses an element
// that is no struct, a column its struct does not hold and an operator that
// names one key value.
func TestRelationTag_CompositeTargetRefusals(t *testing.T) {
	type flat struct {
		ID    string   `json:"id"    db:"id"`
		Stock []string `json:"stock" db:"-" relation:"cr_stock_tags,tag_id,warehouse_id+sku" quarry:"filter"`
	}
	type missing struct {
		ID    string       `json:"id"    db:"id"`
		Stock []crStockRef `json:"stock" db:"-" relation:"cr_stock_tags,tag_id,warehouse_id+bin" quarry:"filter"`
	}
	type compared struct {
		ID    string       `json:"id"    db:"id"`
		Stock []crStockRef `json:"stock" db:"-" relation:"cr_stock_tags,tag_id,warehouse_id+sku" quarry:"filter" filter_ops:"eq,null"`
	}
	_, err := quarry.New[flat](onSQLite, "cr_tags")
	require.ErrorContains(t, err, "target key warehouse_id+sku has 2 columns; the field holds string, not a struct holding a field per column")
	_, err = quarry.New[missing](onSQLite, "cr_tags")
	require.ErrorContains(t, err, "relation tag target column bin is no column of quarry_test.crStockRef")
	_, err = quarry.New[compared](onSQLite, "cr_tags")
	require.ErrorContains(t, err, "relation target key warehouse_id+sku has 2 columns, which $eq cannot name")

	type nullTests struct {
		ID    string       `json:"id"    db:"id"`
		Stock []crStockRef `json:"stock" db:"-" relation:"cr_stock_tags,tag_id,warehouse_id+sku" quarry:"filter" filter_ops:"null,exists" indexed:"true"`
	}
	_, err = quarry.New[nullTests](onSQLite, "cr_tags")
	assert.NoError(t, err, "every NULL test asks whether the owner has pairs")
}

// A relation joins tables of one database: its target is built on the
// owner's provider, not on another of any kind, and a refused relation
// leaves the owner as it was.
func TestRelate_RefusesATargetOnAnotherProvider(t *testing.T) {
	for name, target := range map[string]*quarry.Provider{
		"another kind of provider":   onSQLite,
		"another database of a kind": providertest.Compile(filter.PostgresDialect{}),
	} {
		t.Run(name, func(t *testing.T) {
			devices := quarry.MustNew[quarrytest.UntenantedDevice](onPostgres, "devices")
			commands := quarry.MustNew[quarrytest.UntenantedCommand](target, "commands")
			err := devices.Relate("commands", quarry.HasMany(commands, "device_id"))
			require.ErrorIs(t, err, quarry.ErrProviderMismatch)
			require.ErrorContains(t, err, `quarry: devices: relation "commands": target commands`)
			assert.NotContains(t, devices.FilterSchema().Fields, "commands")

			own := quarry.MustNew[quarrytest.UntenantedCommand](onPostgres, "commands")
			require.NoError(t, devices.Relate("commands", quarry.HasMany(own, "device_id")))
		})
	}
}

// A belongs-to resolves its foreign key as the owner's own filter on that
// column does, column mapper included.
func TestRelate_CorrelatesThroughTheOwnersMappedField(t *testing.T) {
	type mappedMember struct {
		ID     string `json:"id"      db:"id"      quarry:"filter,sort"`
		TeamID string `json:"team_id" db:"team_id" quarry:"filter"`
	}
	members := quarry.MustNew[mappedMember](onSQLite, "members", mappedColumns())
	members.MustRelate("team", quarry.BelongsTo(quarry.MustNew[team](onSQLite, "teams"), "team_id"))
	assert.Equal(t, "(members.team_id)", members.FilterSchema().Fields["team"].RelatedBy[0].Expr)
}

// A server reads the related keys of a has-many or many-to-many on the
// owner's key whether or not clients may include it; a relation on another
// owner column, a belongs-to and a name that is no relation are refused
// before anything is read.
func TestCheckIncludeKeys_ReadsWhatAnIncludeGroups(t *testing.T) {
	stock, moves, _ := crResources(t)
	require.NoError(t, stock.Relate("moves", quarry.HasMany(moves, []string{"warehouse_id", "sku"})))
	require.NoError(t, stock.Relate("by_sku", quarry.HasMany(moves, "sku", quarry.References("sku"))))
	require.NoError(t, moves.Relate("stock", quarry.BelongsTo(stock, []string{"warehouse_id", "sku"})))

	assert.NoError(t, stock.CheckIncludeKeys("moves"), "a relation clients may not include")
	require.ErrorContains(t, stock.CheckIncludeKeys("by_sku"), `"by_sku" correlates on sku, and an include groups related keys by the owner's key (warehouse_id, sku)`)
	require.ErrorContains(t, moves.CheckIncludeKeys("stock"), `"stock" is a belongs-to`)
	assert.ErrorContains(t, stock.CheckIncludeKeys("moves", "nope"), `"nope" is no relation of the resource`)
}
