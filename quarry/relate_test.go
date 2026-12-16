//go:build unit

package quarry_test

import (
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/client"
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
	ParseList(url.Values, ...quarry.ListParseOption) (*quarry.ListRequest, error)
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
			var pe *core.Error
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

// NewModel checks a relation's names and columns against both definitions,
// with no provider.
func TestNewModel_RefusesBadRelations(t *testing.T) {
	commands := quarry.MustDefine[quarrytest.RelCommand]("commands", quarry.TenantColumn("tenant_id"))
	devices := quarry.MustDefine[quarrytest.RelDevice]("devices", quarry.TenantColumn("tenant_id"))
	for name, tc := range map[string]struct {
		relName string
		rel     quarry.Relation
		want    string
	}{
		"unknown foreign key":     {"commands", quarry.HasMany(commands, "devise_id"), `foreign key "devise_id" is not a column of commands`},
		"unknown owner column":    {"commands", quarry.HasMany(commands, "device_id", quarry.References("nope")), `references "nope", which is not a column of devices`},
		"unknown belongs-to key":  {"command", quarry.BelongsTo(commands, "type_id", quarry.References("nope")), `references "nope", which is not a column of commands`},
		"existing field":          {"name", quarry.HasMany(commands, "device_id"), `relation "name" names an existing field`},
		"system field":            {"tenant_id", quarry.HasMany(commands, "device_id"), `relation "tenant_id" names a system field`},
		"not an identifier":       {"my commands", quarry.HasMany(commands, "device_id"), `relation name "my commands" is not an identifier`},
		"pair table identifiers":  {"tags", quarry.ManyToMany(commands, quarry.Through("pairs", "device id", "tag_id")), `pair table "pairs", (device id), (tag_id) must be identifiers`},
		"references on a pairing": {"tags", quarry.ManyToMany(commands, quarry.Through("pairs", "device_id", "tag_id"), quarry.References("id")), "a many-to-many references both keys; References does not apply"},
		"no target":               {"commands", quarry.HasMany(nil, "device_id"), `relation "commands" has no target`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := quarry.NewModel(quarry.Related(devices, tc.relName, tc.rel))
			require.ErrorContains(t, err, "quarry: devices: ")
			assert.ErrorContains(t, err, tc.want)
		})
	}
	_, err := quarry.NewModel(quarry.Related(nil, "commands", quarry.HasMany(commands, "device_id")))
	assert.EqualError(t, err, `quarry: relation "commands" has no owner`)
}

// OnDelete is a has-many's: a belongs-to's owner holds the foreign key,
// and a hard delete removes a many-to-many's pairs. SetNull needs a
// foreign key that holds NULL, and a rule is one of the four.
func TestNewModel_RefusesADeleteRuleItCannotCarryOut(t *testing.T) {
	commands := quarry.MustDefine[quarrytest.RelCommand]("commands", quarry.TenantColumn("tenant_id"))
	devices := quarry.MustDefine[quarrytest.RelDevice]("devices", quarry.TenantColumn("tenant_id"))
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
		"set null over the tenant alone": {"commands", quarry.HasMany(commands, "tenant_id", quarry.References("tenant_id"), quarry.OnDelete(quarry.SetNull)),
			`OnDelete(SetNull) keeps tenant_id, commands's tenant column, and its foreign key (tenant_id) has no other column to set to NULL`},
		"no rule": {"commands", quarry.HasMany(commands, "device_id", quarry.OnDelete(quarry.DeleteRule(9))), "is no rule: Restrict, Cascade, SetNull or Orphan"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := quarry.NewModel(quarry.Related(devices, tc.relName, tc.rel))
			require.ErrorContains(t, err, tc.want)
		})
	}
	typesDef := quarry.MustDefine[quarrytest.RelDevice]("device_types", quarry.TenantColumn("tenant_id"))
	model, err := quarry.NewModel(
		quarry.Related(devices, "commands", quarry.HasMany(commands, "device_id", quarry.OnDelete(quarry.Cascade))),
		quarry.Related(devices, "history", quarry.HasMany(commands, "device_id", quarry.OnDelete(quarry.Orphan))),
		quarry.Related(typesDef, "devices", quarry.HasMany(devices, "type_id", quarry.OnDelete(quarry.SetNull))),
		quarry.Related(typesDef, "restricted", quarry.HasMany(devices, "type_id")),
	)
	require.NoError(t, err, "Orphan over a foreign key that holds no NULL, SetNull over one that holds NULL")
	bound := quarrytest.BindModel(t, model, onPostgres)
	assert.Equal(t, core.DeleteCascade, quarry.Of(bound, devices).FilterSchema().Fields["commands"].Relation.OnDelete)
	restricted := quarry.Of(bound, typesDef).FilterSchema().Fields["restricted"].Relation
	assert.Equal(t, core.DeleteRestrict, restricted.OnDelete, "the default")
	assert.False(t, restricted.OnDeleteDeclared)
}

// Unenforced is a belongs-to's, the counterpart of a has-many's
// OnDelete(Orphan). An enforced belongs-to references a key a foreign key
// can: the target's key or a unique constraint it declares, which may hold
// the target's tenant column when the reference pairs the tenants. A has-many
// over the same columns pairs with it, and the two agree on whether the
// schema enforces their foreign key.
func TestNewModel_HoldsABelongsToToItsForeignKey(t *testing.T) {
	devices := quarry.MustDefine[quarrytest.RelDevice]("devices", quarry.TenantColumn("tenant_id"))
	commands := quarry.MustDefine[quarrytest.RelCommand]("commands", quarry.TenantColumn("tenant_id"))
	named := quarry.MustDefine[quarrytest.RelDevice]("devices", quarry.TenantColumn("tenant_id"), quarry.Unique("devices_name", "name"))
	tenantNamed := quarry.MustDefine[quarrytest.RelDevice]("devices", quarry.TenantColumn("tenant_id"), quarry.Unique("devices_tenant_name", "tenant_id", "name"))
	inverse := func(onDelete ...quarry.RelationOption) quarry.ModelRelation {
		related := quarry.Related(devices, "commands", quarry.HasMany(commands, "device_id", onDelete...))
		return related
	}
	for name, tc := range map[string]struct {
		rels []quarry.ModelRelation
		want string
	}{
		"Unenforced on a has-many": {
			rels: []quarry.ModelRelation{inverse(quarry.Unenforced())},
			want: `quarry: devices: relation "commands": Unenforced declares a belongs-to the schema holds no foreign key of; a has-many declares OnDelete(Orphan)`,
		},
		"Unenforced on a many-to-many": {
			rels: []quarry.ModelRelation{quarry.Related(devices, "pairs", quarry.ManyToMany(commands, quarry.Through("device_commands", "device_id", "command_id"), quarry.Unenforced()))},
			want: `quarry: devices: relation "pairs": Unenforced declares a belongs-to the schema holds no foreign key of; quarry writes a many-to-many's pairs`,
		},
		"an enforced belongs-to of a column no constraint holds unique": {
			rels: []quarry.ModelRelation{quarry.Related(commands, "device", quarry.BelongsTo(devices, "status", quarry.References("name")))},
			want: `quarry: commands: relation "device" references devices (name), which is neither its key nor a unique constraint it declares (Unique) alone or with tenant_id; a foreign key references a unique key: declare it, or declare the relation Unenforced`,
		},
		"a policy-scoped belongs-to of a unique constraint holding the tenant": {
			rels: []quarry.ModelRelation{quarry.Related(commands, "device", quarry.BelongsTo(tenantNamed, "status", quarry.References("name"), quarry.PolicyScoped()))},
			want: `quarry: commands: relation "device" references devices (name), which is neither its key nor a unique constraint it declares (Unique); a foreign key references a unique key: declare it, or declare the relation Unenforced`,
		},
		"an enforced belongs-to and an Orphan has-many": {
			rels: []quarry.ModelRelation{quarry.Related(commands, "device", quarry.BelongsTo(devices, "device_id")), inverse(quarry.OnDelete(quarry.Orphan))},
			want: `quarry: commands: relation "device" is enforced, and devices's has-many "commands" over its columns declares OnDelete(Orphan), a relation the schema enforces no foreign key of: declare the belongs-to Unenforced, or the has-many's OnDelete as the foreign key carries it out`,
		},
		"an Unenforced belongs-to and the default has-many": {
			rels: []quarry.ModelRelation{inverse(), quarry.Related(commands, "device", quarry.BelongsTo(devices, "device_id", quarry.Unenforced()))},
			want: `quarry: commands: relation "device" is Unenforced, and devices's has-many "commands" over its columns declares OnDelete(Restrict), which a foreign key carries out: declare the has-many OnDelete(Orphan), or the belongs-to enforced`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := quarry.NewModel(tc.rels...)
			require.EqualError(t, err, tc.want)
		})
	}

	for name, rels := range map[string][]quarry.ModelRelation{
		"an Unenforced belongs-to of a column no constraint holds unique":  {quarry.Related(commands, "device", quarry.BelongsTo(devices, "status", quarry.References("name"), quarry.Unenforced()))},
		"an enforced belongs-to of a declared unique constraint":           {quarry.Related(commands, "device", quarry.BelongsTo(named, "status", quarry.References("name")))},
		"a belongs-to within the tenant of a unique constraint holding it": {quarry.Related(commands, "device", quarry.BelongsTo(tenantNamed, "status", quarry.References("name")))},
		"an Unenforced belongs-to and an Orphan has-many":                  {quarry.Related(commands, "device", quarry.BelongsTo(devices, "device_id", quarry.Unenforced())), inverse(quarry.OnDelete(quarry.Orphan))},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := quarry.NewModel(rels...)
			require.NoError(t, err)
		})
	}

	model, err := quarry.NewModel(quarry.Related(commands, "device", quarry.BelongsTo(devices, "device_id")), inverse(quarry.OnDelete(quarry.Cascade)))
	require.NoError(t, err)
	bound := quarrytest.BindModel(t, model, onPostgres)
	device := quarry.Of(bound, commands).FilterSchema().Fields["device"].Relation
	assert.True(t, device.Inverse, "the has-many over its columns is its inverse")
	assert.False(t, device.Unenforced)
	alone, err := quarry.NewModel(quarry.Related(commands, "device", quarry.BelongsTo(devices, "device_id")))
	require.NoError(t, err)
	bound = quarrytest.BindModel(t, alone, onPostgres)
	assert.False(t, quarry.Of(bound, commands).FilterSchema().Fields["device"].Relation.Inverse, "no has-many")
}

type hiddenRegionOwner struct {
	ID       string `json:"id"       db:"id"       quarry:"filter,sort"`
	Region   string `json:"-"        db:"region"`
	Notes    string `json:"notes"    db:"notes"    quarry:"patch"`
	DeviceID string `json:"device_id" db:"device_id" quarry:"filter"`
}

// NewModel refuses an option the relation's kind or keys cannot honour,
// and a name or a membership that would change what the owner already
// declares.
func TestNewModel_RefusesWhatTheRelationCannotCarry(t *testing.T) {
	devices := quarry.MustDefine[quarrytest.RelDevice]("devices", quarry.TenantColumn("tenant_id"))
	commands := quarry.MustDefine[quarrytest.RelCommand]("commands", quarry.TenantColumn("tenant_id"))
	untenanted := quarry.MustDefine[quarrytest.UntenantedDevice]("devices")
	tags := quarry.MustDefine[quarrytest.UntenantedTag]("tags")
	owners := quarry.MustDefine[hiddenRegionOwner]("owners")
	addExtra := func(s quarry.Schemas) error {
		err := s.Patch.AddPath("/extra", &patch.PathSchema{AllowedOps: []patch.PatchOp{patch.PatchOpReplace}, DataType: core.FieldTypeString, SQLColumn: "notes"})
		return err
	}
	extended := quarry.MustDefine[hiddenRegionOwner]("owners", quarry.CustomizeSchemas(addExtra))
	tenantPairs := quarry.Junction{Table: "device_tags", Source: []string{"device_id"}, Target: []string{"tag_id"}, Tenant: "tenant_id"}
	for _, tt := range []struct {
		name string
		rel  quarry.ModelRelation
		want string
	}{
		{"a name server policies resolve", quarry.Related(owners, "region", quarry.HasMany(commands, "device_id")),
			`quarry: owners: relation "region" is a name server policies resolve`},
		{"an include of a belongs-to", quarry.Related(commands, "device", quarry.BelongsTo(devices, "device_id", quarry.Includable())),
			`quarry: commands: relation "device": a belongs-to's key is the owner's foreign key; it is not included`},
		{"a facet of a belongs-to", quarry.Related(commands, "device", quarry.BelongsTo(devices, "device_id", quarry.Facetable())),
			`quarry: commands: relation "device": a facet counts owners per key of a relation on the owner's key`},
		{"a facet on another owner column", quarry.Related(devices, "named", quarry.HasMany(commands, "device_id", quarry.References("name"), quarry.Facetable())),
			`quarry: devices: relation "named": a facet counts owners per key of a relation on the owner's key`},
		{"a written has-many", quarry.Related(devices, "commands", quarry.HasMany(commands, "device_id", quarry.Writable())),
			`quarry: devices: relation "commands": only a many-to-many's membership is written through its owner`},
		{"a pair tenant column that is no identifier", quarry.Related(untenanted, "tags", quarry.ManyToMany(tags, quarry.Junction{Table: "device_tags", Source: []string{"device_id"}, Target: []string{"tag_id"}, Tenant: "tenant id"})),
			`quarry: devices: relation "tags": pair tenant column "tenant id" is not an identifier`},
		{"a written pair tenant neither side holds", quarry.Related(untenanted, "tags", quarry.ManyToMany(tags, tenantPairs, quarry.Writable())),
			`quarry: devices: relation "tags": the pair table's tenant cannot be taken from the owner or the target`},
		{"a name a patchable column's policies resolve", quarry.Related(owners, "notes", quarry.ManyToMany(tags, quarry.Through("owner_notes", "owner_id", "tag_id"), quarry.Writable())),
			`quarry: owners: relation "notes" is a name server policies resolve`},
		{"a membership over a patch path", quarry.Related(extended, "extra", quarry.ManyToMany(tags, quarry.Through("owner_extras", "owner_id", "tag_id"), quarry.Writable())),
			`quarry: owners: relation "extra" names an existing patch path`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := quarry.NewModel(tt.rel)
			assert.ErrorContains(t, err, tt.want)
		})
	}
}

type pairedSite struct {
	TenantID string `json:"tenant_id" db:"tenant_id"`
	ID       string `json:"id"        db:"id"        quarry:"filter,sort"`
}

// A pair table's column holds one of a pair's parts. One that holds the
// tenant too may be the owner's key column that is its tenant column and
// no other, in a declared membership and a tagged one alike; a relation no
// patch writes is not held to it.
func TestNewModel_RefusesAPairColumnOfTwoValues(t *testing.T) {
	sites := quarry.MustDefine[pairedSite]("sites", quarry.PrimaryKey("tenant_id", "id"), quarry.TenantColumn("tenant_id"))
	tags := quarry.MustDefine[quarrytest.UntenantedTag]("tags")
	key := []string{"tenant_id", "site_id"}
	for _, tt := range []struct {
		name     string
		junction quarry.Junction
		want     string
	}{
		{"the tenant in the owner's tenant", quarry.Junction{Table: "site_tags", Source: key, Target: []string{"tag_id"}, Tenant: "tenant_id"}, ""},
		{"the tenant in the owner's id", quarry.Junction{Table: "site_tags", Source: key, Target: []string{"tag_id"}, Tenant: "site_id"},
			`quarry: sites: relation "tags": pair table site_tags holds both its tenant and the owner's id in site_id, which may differ: give each a column`},
		{"the tenant in the target's key", quarry.Junction{Table: "site_tags", Source: key, Target: []string{"tag_id"}, Tenant: "tag_id"},
			`quarry: sites: relation "tags": pair table site_tags holds both its tenant and a key of the related row in tag_id, which may differ: give each a column`},
		{"both keys in one column", quarry.Junction{Table: "site_tags", Source: key, Target: []string{"site_id"}, Tenant: "tenant_id"},
			`quarry: sites: relation "tags": pair table site_tags holds both the owner's id and a key of the related row in site_id, which may differ: give each a column`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := quarry.NewModel(quarry.Related(sites, "tags", quarry.ManyToMany(tags, tt.junction)))
			require.NoError(t, err, "a relation no patch writes")
			_, err = quarry.NewModel(quarry.Related(sites, "tags", quarry.ManyToMany(tags, tt.junction, quarry.Writable())))
			if tt.want == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, tt.want)
		})
	}

	type tagged struct {
		TenantID string   `json:"tenant_id" db:"tenant_id"`
		ID       string   `json:"id"        db:"id"`
		Labels   []string `json:"labels"    db:"-"         quarry:"patch" relation:"site_labels,tenant_id+site_id,label,tenant_id+id,tenant_id"`
	}
	_, err := quarry.Define[tagged]("sites", quarry.PrimaryKey("tenant_id", "id"), quarry.TenantColumn("tenant_id"))
	require.NoError(t, err)
	_, err = quarry.Define[tagged]("sites", quarry.PrimaryKey("tenant_id", "id"))
	require.EqualError(t, err, "quarry: sites: patch path /labels: pair table site_labels holds both its tenant and the owner's tenant_id in tenant_id, which may differ: give each a column")
}

type nestedSite struct {
	TenantID string  `json:"tenant_id" db:"tenant_id"`
	ID       string  `json:"id"        db:"id"        quarry:"filter,sort"`
	ParentID *string `json:"parent_id" db:"parent_id" quarry:"filter"`
}

// A key that holds the tenant pairs with columns that name theirs or leave
// it out, the tenant columns of the two tables then pairing: both are one
// relation, whose requests name a row within the tenant.
func TestNewModel_PairsTheTenantOfAKey(t *testing.T) {
	sites := quarry.MustDefine[nestedSite]("sites", quarry.PrimaryKey("tenant_id", "id"), quarry.TenantColumn("tenant_id"))
	related := func(t *testing.T, rel quarry.Relation) *filter.FieldSchema {
		t.Helper()
		model, err := quarry.NewModel(quarry.Related(sites, "rel", rel))
		require.NoError(t, err)
		field := quarry.Of(quarrytest.BindModel(t, model, onPostgres), sites).FilterSchema().Fields["rel"]
		return field
	}
	whole := []string{"tenant_id", "parent_id"}
	for _, tt := range []struct {
		name    string
		spelled []quarry.Relation
		source  []string
		target  []string
		within  string
		setNull []string
	}{
		{name: "has-many", spelled: []quarry.Relation{
			quarry.HasMany(sites, "parent_id", quarry.OnDelete(quarry.SetNull)),
			quarry.HasMany(sites, whole, quarry.OnDelete(quarry.SetNull)),
			quarry.HasMany(sites, "parent_id", quarry.References("tenant_id", "id"), quarry.OnDelete(quarry.SetNull)),
		}, source: whole, target: []string{"tenant_id", "id"}, within: "tenant_id", setNull: []string{"parent_id"}},
		{name: "belongs-to", spelled: []quarry.Relation{
			quarry.BelongsTo(sites, "parent_id"),
			quarry.BelongsTo(sites, whole),
			quarry.BelongsTo(sites, "parent_id", quarry.References("tenant_id", "id")),
		}, source: []string{"tenant_id", "id"}, target: []string{"tenant_id", "id"}, within: "tenant_id"},
		{name: "many-to-many", spelled: []quarry.Relation{
			quarry.ManyToMany(sites, quarry.Junction{Table: "links", Source: []string{"from_id"}, Target: []string{"to_id"}, Tenant: "org"}),
			quarry.ManyToMany(sites, quarry.Junction{Table: "links", Source: []string{"org", "from_id"}, Target: []string{"org", "to_id"}, Tenant: "org"}),
		}, source: []string{"org", "from_id"}, target: []string{"org", "to_id"}, within: "org"},
		{name: "a many-to-many of two tenant columns", spelled: []quarry.Relation{
			quarry.ManyToMany(sites, quarry.Junction{Table: "links", Source: []string{"from_id"}, Target: []string{"to_org", "to_id"}, Tenant: "org"}),
		}, source: []string{"org", "from_id"}, target: []string{"to_org", "to_id"}, within: "to_org"},
		{name: "a policy-scoped many-to-many", spelled: []quarry.Relation{
			quarry.ManyToMany(sites, quarry.Junction{Table: "links", Source: []string{"from_id"}, Target: []string{"org", "to_id"}, Tenant: "org"}, quarry.PolicyScoped()),
		}, source: []string{"org", "from_id"}, target: []string{"org", "to_id"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, rel := range tt.spelled {
				field := related(t, rel)
				assert.Equal(t, tt.source, field.Relation.SourceColumns)
				assert.Equal(t, tt.target, field.Relation.TargetColumns)
				assert.Equal(t, tt.within, field.Relation.TargetKeyTenant)
				assert.Equal(t, tt.setNull, field.Relation.SetNull)
				compared := slices.Contains(field.AllowedOperators, filter.OpIn)
				assert.Equal(t, tt.within != "", compared, "a key of one column compares")
			}
		})
	}

	global := quarry.MustDefine[hiddenRegionOwner]("owners")
	for _, tt := range []struct {
		name string
		rel  quarry.ModelRelation
		want string
	}{
		{"a pair table that names no tenant", quarry.Related(global, "sites", quarry.ManyToMany(sites, quarry.Through("owner_sites", "owner_id", "site_id"))),
			`quarry: owners: relation "sites": pair table owner_sites's target (site_id) pairs by position with sites's key (tenant_id, id), so it names as many columns; only a pair table that names its tenant column (Junction.Tenant) leaves tenant_id out`},
		{"an owner of no tenant", quarry.Related(global, "site", quarry.BelongsTo(sites, "device_id")),
			`quarry: owners: relation "site": foreign key (device_id) pairs by position with sites's key (tenant_id, id), so it names as many columns`},
		{"a target its policy decides", quarry.Related(sites, "links", quarry.ManyToMany(sites, quarry.Junction{Table: "links", Source: []string{"from_id"}, Target: []string{"to_id"}, Tenant: "org"}, quarry.PolicyScoped())),
			`quarry: sites: relation "links": pair table links's target (to_id) pairs by position with sites's key (tenant_id, id), so it names as many columns`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := quarry.NewModel(tt.rel)
			require.EqualError(t, err, tt.want)
		})
	}
}

type floatKeyedReading struct {
	ID       float32 `json:"id"        db:"id"        quarry:"filter,sort"`
	DeviceID int     `json:"device_id" db:"device_id" quarry:"filter"`
}

// What the provider's dialect decides is Bind's: a relation facet keyed by
// a type the dialect renders no key for builds a model and is refused where
// the model is bound, naming the relation.
func TestModelBind_RefusesARelationFacetTheDialectCannotKey(t *testing.T) {
	devices := quarry.MustDefine[quarrytest.UntenantedDevice]("devices")
	readings := quarry.MustDefine[floatKeyedReading]("readings")
	model, err := quarry.NewModel(quarry.Related(devices, "readings", quarry.HasMany(readings, "device_id", quarry.Facetable())))
	require.NoError(t, err)

	cockroach := providertest.Compile(filter.CockroachDialect{})
	_, err = model.Bind(cockroach)
	require.ErrorIs(t, err, quarry.ErrUnsupported)
	unsupported, ok := errors.AsType[*quarry.UnsupportedError](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, "the facets the schema declares", unsupported.Capability)
	require.ErrorContains(t, err, "quarry: devices: the cockroachdb provider does not support the facets the schema declares: facet readings: float32 values")
	quarrytest.BindModel(t, model, onPostgres)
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
func TestNewModel_CorrelatesOnScalarKeys(t *testing.T) {
	tiers := quarry.MustDefine[keyedTier]("tiers")
	notes := quarry.MustDefine[keyedNote]("notes")
	lines := quarry.MustDefine[keyedLine]("lines")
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
			model, err := quarry.NewModel(quarry.Related(lines, tc.relName, tc.rel))
			if tc.want == "" {
				require.NoError(t, err)
				quarrytest.BindModel(t, model, onPostgres)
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
func TestRelated_DescribeReachesDiscovery(t *testing.T) {
	commands := quarry.MustDefine[quarrytest.RelCommand]("commands", quarry.TenantColumn("tenant_id"))
	devices := quarry.MustDefine[quarrytest.RelDevice]("devices", quarry.TenantColumn("tenant_id"))
	model := quarry.MustModel(quarry.Related(devices, "commands", quarry.HasMany(commands, "device_id", quarry.Describe("Commands", "Commands sent to the device"))))
	bound := quarrytest.BindModel(t, model, onPostgres)
	reg := quarry.NewSchemaRegistry()
	require.NoError(t, quarry.RegisterResource(reg, quarry.Of(bound, devices)))

	f := reg.SchemaFor("devices").Filter.Fields["commands"]
	require.NotNil(t, f)
	assert.Equal(t, "Commands", f.Label)
	assert.Equal(t, "Commands sent to the device", f.Description)
}

func crDefinitions(t *testing.T) (*quarry.Definition[quarrytest.CrStock], *quarry.Definition[quarrytest.CrMove], *quarry.Definition[quarrytest.CrTag]) {
	t.Helper()
	stock, err := quarry.Define[quarrytest.CrStock]("cr_stock", quarry.PrimaryKey("warehouse_id", "sku"))
	require.NoError(t, err)
	moves, err := quarry.Define[quarrytest.CrMove]("cr_moves")
	require.NoError(t, err)
	tags, err := quarry.Define[quarrytest.CrTag]("cr_tags")
	require.NoError(t, err)
	return stock, moves, tags
}

// A relation's columns pair by position with the key they hold: as many,
// each named once, each a column of its table holding the same kind of key
// as its pair. Errors name the relation and the columns.
func TestNewModel_CompositeKeyDeclarations(t *testing.T) {
	key := []string{"warehouse_id", "sku"}
	for _, tt := range []struct {
		name    string
		owner   string
		rel     func(stock *quarry.Definition[quarrytest.CrStock], moves *quarry.Definition[quarrytest.CrMove], tags *quarry.Definition[quarrytest.CrTag]) quarry.Relation
		wantErr string
	}{
		{
			name:  "has-many on the owner's key",
			owner: "stock",
			rel: func(_ *quarry.Definition[quarrytest.CrStock], moves *quarry.Definition[quarrytest.CrMove], _ *quarry.Definition[quarrytest.CrTag]) quarry.Relation {
				rel := quarry.HasMany(moves, key, quarry.Includable(), quarry.Facetable())
				return rel
			},
		},
		{
			name:  "belongs-to the target's key",
			owner: "moves",
			rel: func(stock *quarry.Definition[quarrytest.CrStock], _ *quarry.Definition[quarrytest.CrMove], _ *quarry.Definition[quarrytest.CrTag]) quarry.Relation {
				rel := quarry.BelongsTo(stock, key)
				return rel
			},
		},
		{
			name:  "many-to-many from the key",
			owner: "stock",
			rel: func(_ *quarry.Definition[quarrytest.CrStock], _ *quarry.Definition[quarrytest.CrMove], tags *quarry.Definition[quarrytest.CrTag]) quarry.Relation {
				rel := quarry.ManyToMany(tags, quarry.Through("cr_stock_tags", key, "tag_id"), quarry.Includable(), quarry.Facetable(), quarry.Writable())
				return rel
			},
		},
		{
			name:  "many-to-many to the key",
			owner: "tags",
			rel: func(stock *quarry.Definition[quarrytest.CrStock], _ *quarry.Definition[quarrytest.CrMove], _ *quarry.Definition[quarrytest.CrTag]) quarry.Relation {
				rel := quarry.ManyToMany(stock, quarry.Through("cr_stock_tags", "tag_id", key), quarry.Includable(), quarry.Facetable(), quarry.Writable())
				return rel
			},
		},
		{
			name:  "has-many foreign key shorter than the key",
			owner: "stock",
			rel: func(_ *quarry.Definition[quarrytest.CrStock], moves *quarry.Definition[quarrytest.CrMove], _ *quarry.Definition[quarrytest.CrTag]) quarry.Relation {
				rel := quarry.HasMany(moves, "sku")
				return rel
			},
			wantErr: `relation "rel": foreign key (sku) pairs by position with cr_stock's key (warehouse_id, sku), so it names as many columns`,
		},
		{
			name:  "foreign key naming no column",
			owner: "moves",
			rel: func(stock *quarry.Definition[quarrytest.CrStock], _ *quarry.Definition[quarrytest.CrMove], _ *quarry.Definition[quarrytest.CrTag]) quarry.Relation {
				rel := quarry.BelongsTo(stock, []string{})
				return rel
			},
			wantErr: `relation "rel": foreign key names no column`,
		},
		{
			name:  "pair table target naming no column",
			owner: "stock",
			rel: func(_ *quarry.Definition[quarrytest.CrStock], _ *quarry.Definition[quarrytest.CrMove], tags *quarry.Definition[quarrytest.CrTag]) quarry.Relation {
				rel := quarry.ManyToMany(tags, quarry.Through("cr_stock_tags", key, []string{}))
				return rel
			},
			wantErr: "pair table cr_stock_tags's target names no column",
		},
		{
			name:  "belongs-to foreign key naming a column twice",
			owner: "moves",
			rel: func(stock *quarry.Definition[quarrytest.CrStock], _ *quarry.Definition[quarrytest.CrMove], _ *quarry.Definition[quarrytest.CrTag]) quarry.Relation {
				rel := quarry.BelongsTo(stock, []string{"sku", "sku"})
				return rel
			},
			wantErr: `foreign key names "sku" twice`,
		},
		{
			name:  "paired columns of different key kinds",
			owner: "moves",
			rel: func(stock *quarry.Definition[quarrytest.CrStock], _ *quarry.Definition[quarrytest.CrMove], _ *quarry.Definition[quarrytest.CrTag]) quarry.Relation {
				rel := quarry.BelongsTo(stock, []string{"code", "sku"})
				return rel
			},
			wantErr: "cr_moves.code is string and cr_stock.warehouse_id, its pair, is int",
		},
		{
			name:  "unknown foreign key column",
			owner: "stock",
			rel: func(_ *quarry.Definition[quarrytest.CrStock], moves *quarry.Definition[quarrytest.CrMove], _ *quarry.Definition[quarrytest.CrTag]) quarry.Relation {
				rel := quarry.HasMany(moves, []string{"warehouse_id", "skew"})
				return rel
			},
			wantErr: `foreign key "skew" is not a column of cr_moves`,
		},
		{
			name:  "pair table source shorter than the owner's key",
			owner: "stock",
			rel: func(_ *quarry.Definition[quarrytest.CrStock], _ *quarry.Definition[quarrytest.CrMove], tags *quarry.Definition[quarrytest.CrTag]) quarry.Relation {
				rel := quarry.ManyToMany(tags, quarry.Through("cr_stock_tags", "stock_id", "tag_id"))
				return rel
			},
			wantErr: "pair table cr_stock_tags's source (stock_id) pairs by position with cr_stock's key (warehouse_id, sku), so it names as many columns",
		},
		{
			name:  "pair table target longer than the target's key",
			owner: "stock",
			rel: func(_ *quarry.Definition[quarrytest.CrStock], _ *quarry.Definition[quarrytest.CrMove], tags *quarry.Definition[quarrytest.CrTag]) quarry.Relation {
				rel := quarry.ManyToMany(tags, quarry.Through("cr_stock_tags", key, []string{"tag_id", "kind"}))
				return rel
			},
			wantErr: "pair table cr_stock_tags's target (tag_id, kind) pairs by position with cr_tags's key (id), so it names as many columns",
		},
		{
			name:  "include on another owner column",
			owner: "stock",
			rel: func(_ *quarry.Definition[quarrytest.CrStock], moves *quarry.Definition[quarrytest.CrMove], _ *quarry.Definition[quarrytest.CrTag]) quarry.Relation {
				rel := quarry.HasMany(moves, "sku", quarry.References("sku"), quarry.Includable())
				return rel
			},
			wantErr: "an include groups related keys by the owner's key (warehouse_id, sku), and the relation correlates on sku",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stock, moves, tags := crDefinitions(t)
			owners := map[string]quarry.AnyDefinition{"stock": stock, "moves": moves, "tags": tags}
			rel := tt.rel(stock, moves, tags)
			model, err := quarry.NewModel(quarry.Related(owners[tt.owner], "rel", rel))
			if tt.wantErr == "" {
				require.NoError(t, err)
				quarrytest.BindModel(t, model, onSQLite)
				return
			}
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// A relation to a key of several columns names no one value: its field
// takes the NULL tests and the relation predicates, not a key comparison,
// and the schema document lists its operators so.
func TestRelated_CompositeTargetField(t *testing.T) {
	stock, movesDef, tagsDef := crDefinitions(t)
	model := quarry.MustModel(
		quarry.Related(movesDef, "stock", quarry.BelongsTo(stock, []string{"warehouse_id", "sku"})),
		quarry.Related(tagsDef, "stock", quarry.ManyToMany(stock, quarry.Through("cr_stock_tags", "tag_id", []string{"warehouse_id", "sku"}), quarry.Indexed())),
	)
	bound := quarrytest.BindModel(t, model, onSQLite)
	moves := quarry.Of(bound, movesDef)
	tags := quarry.Of(bound, tagsDef)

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
	assert.Equal(t, "array", field.DataType)
	assert.Subset(t, field.Operators, []string{"null", "not_null", "some", "none"})
	for _, op := range []string{"eq", "ne", "in", "nin"} {
		assert.NotContains(t, field.Operators, op)
	}
}

// A membership whose target key has several columns takes each key as an
// array of a value per column, each normalized as its column, and a repeat
// once; the schema document describes each column.
func TestRelated_CompositeMembership(t *testing.T) {
	stock, _, tagsDef := crDefinitions(t)
	model := quarry.MustModel(quarry.Related(tagsDef, "stock", quarry.ManyToMany(stock, quarry.Through("cr_stock_tags", "tag_id", []string{"warehouse_id", "sku"}), quarry.Writable())))
	bound := quarrytest.BindModel(t, model, onSQLite)
	tags := quarry.Of(bound, tagsDef)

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
	assert.Equal(t, []client.RelationKeySchema{{DataType: "int", NumberKind: "int64"}, {DataType: "string"}}, path.Key)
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
	assert.Equal(t, "array", field.DataType)
	assert.ElementsMatch(t, []string{"null", "not_null", "exists"}, field.Operators)
	path := schema.Patch.Paths["/stock"]
	require.NotNil(t, path)
	assert.True(t, path.Relation)
	assert.Equal(t, []client.RelationKeySchema{{DataType: "int", NumberKind: "int64", Wire: "string"}, {DataType: "string"}}, path.Key)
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

// A belongs-to resolves its foreign key as the owner's own filter on that
// column does, column mapper included.
func TestRelated_CorrelatesThroughTheOwnersMappedField(t *testing.T) {
	type mappedMember struct {
		ID     string `json:"id"      db:"id"      quarry:"filter,sort"`
		TeamID string `json:"team_id" db:"team_id" quarry:"filter"`
	}
	membersDef := quarry.MustDefine[mappedMember]("members", mappedColumns())
	teams := quarry.MustDefine[team]("teams")
	model := quarry.MustModel(quarry.Related(membersDef, "team", quarry.BelongsTo(teams, "team_id")))
	bound := quarrytest.BindModel(t, model, onSQLite)
	members := quarry.Of(bound, membersDef)
	assert.Equal(t, "(members.team_id)", members.FilterSchema().Fields["team"].RelatedBy[0].Expr)
}

// A server reads the related keys of a has-many or many-to-many on the
// owner's key whether or not clients may include it; a relation on another
// owner column, a belongs-to and a name that is no relation are refused
// before anything is read.
func TestCheckIncludeKeys_ReadsWhatAnIncludeGroups(t *testing.T) {
	stockDef, movesDef, _ := crDefinitions(t)
	model := quarry.MustModel(
		quarry.Related(stockDef, "moves", quarry.HasMany(movesDef, []string{"warehouse_id", "sku"})),
		quarry.Related(stockDef, "by_sku", quarry.HasMany(movesDef, "sku", quarry.References("sku"))),
		quarry.Related(movesDef, "stock", quarry.BelongsTo(stockDef, []string{"warehouse_id", "sku"})),
	)
	bound := quarrytest.BindModel(t, model, onSQLite)
	stock := quarry.Of(bound, stockDef)
	moves := quarry.Of(bound, movesDef)

	require.NoError(t, stock.CheckIncludeKeys("moves"), "a relation clients may not include")
	require.ErrorContains(t, stock.CheckIncludeKeys("by_sku"), `"by_sku" correlates on sku, and an include groups related keys by the owner's key (warehouse_id, sku)`)
	require.ErrorContains(t, moves.CheckIncludeKeys("stock"), `"stock" is a belongs-to`)
	assert.ErrorContains(t, stock.CheckIncludeKeys("moves", "nope"), `"nope" is no relation of the resource`)
}
