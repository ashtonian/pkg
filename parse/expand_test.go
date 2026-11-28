//go:build unit

package parse_test

import (
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/parse"
	"github.com/ashtonian/pkg/parse/core"
	"github.com/ashtonian/pkg/parse/filter"
	"github.com/ashtonian/pkg/parse/internal/parsetest"
)

// A list's expansions name expandable relations, each mask names its
// target's response fields, and the page holds to the bounds: every
// refusal is the code a client branches on, naming the field or
// parameter.
func TestParseList_Expand(t *testing.T) {
	r := parsetest.RelationResources(t, onPostgres)
	for _, tc := range []struct {
		name         string
		query        url.Values
		code, detail string
		value        string
	}{
		{"an unknown relation", url.Values{filter.ParamExpand: {"gadgets"}}, filter.ECodeUnknownField.String(), core.DetailField, "gadgets"},
		{"a column", url.Values{filter.ParamExpand: {"name"}}, filter.ECodeInvalidRelation.String(), core.DetailField, "name"},
		{"a pair table compared by key", url.Values{filter.ParamExpand: {"zones"}}, filter.ECodeInvalidRelation.String(), core.DetailField, "zones"},
		{"a second hop", url.Values{filter.ParamExpand: {"commands.receipts"}}, filter.ECodeUnknownField.String(), core.DetailField, "commands.receipts"},
		{"a mask of a relation not expanded", url.Values{filter.ParamExpand: {"commands"}, filter.ExpandFieldsParam("tags"): {"label"}}, filter.ECodeInvalidListParam.String(), core.DetailParameter, "fields[tags]"},
		{"a mask of a second hop", url.Values{filter.ParamExpand: {"commands"}, filter.ExpandFieldsParam("commands.receipts"): {"ok"}}, filter.ECodeInvalidListParam.String(), core.DetailParameter, "fields[commands.receipts]"},
		{"a mask naming no field of the target", url.Values{filter.ParamExpand: {"commands"}, filter.ExpandFieldsParam("commands"): {"colour"}}, filter.ECodeUnknownField.String(), core.DetailParameter, "fields[commands]"},
		{"four relations included and expanded", url.Values{filter.ParamExpand: {"commands,type,tags"}, filter.ParamInclude: {"shared_types"}}, filter.ECodeInvalidRelation.String(), core.DetailParameter, filter.ParamExpand},
		{"a page too large to expand", url.Values{filter.ParamExpand: {"commands"}, filter.ParamPageSize: {"501"}}, filter.ECodeInvalidListParam.String(), core.DetailParameter, filter.ParamPageSize},
		{"a mask given twice", url.Values{filter.ParamExpand: {"commands"}, filter.ExpandFieldsParam("commands"): {"id", "status"}}, filter.ECodeInvalidListParam.String(), core.DetailParameter, "fields[commands]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := r.Devices.ParseList(tc.query)
			var pe *core.ParseError
			require.ErrorAs(t, err, &pe)
			assert.Equal(t, tc.code, pe.Code, pe.Message)
			assert.Equal(t, tc.value, pe.Details[tc.detail], pe.Message)
		})
	}

	t.Run("an included relation expanded counts once", func(t *testing.T) {
		req, err := r.Devices.ParseList(url.Values{filter.ParamExpand: {"commands,type"}, filter.ParamInclude: {"commands,tags"}, filter.ExpandFieldsParam("commands"): {" status ,status,"}})
		require.NoError(t, err)
		assert.Equal(t, []string{"commands", "type"}, req.Expand())
		assert.Equal(t, []string{"commands", "tags"}, req.Include())
		assert.Equal(t, []string{"status"}, req.ExpandFields("commands"))
		assert.Nil(t, req.ExpandFields("type"), "no mask carries every field")
	})

	t.Run("a body names the same parameters", func(t *testing.T) {
		req, err := r.Devices.ParseListBody(strings.NewReader(`{"expand":["commands","tags"],"fields[tags]":["label"]}`))
		require.NoError(t, err)
		assert.Equal(t, []string{"commands", "tags"}, req.Expand())
		assert.Equal(t, []string{"label"}, req.ExpandFields("tags"))
		_, err = r.Devices.ParseListBody(strings.NewReader(`{"expand":"commands"}`))
		var pe *core.ParseError
		require.ErrorAs(t, err, &pe)
		assert.Equal(t, filter.ECodeInvalidListParam.String(), pe.Code)
	})

	t.Run("a facets request takes no expansion", func(t *testing.T) {
		_, err := r.Devices.ParseFacets(url.Values{filter.ParamFacets: {"commands"}, filter.ParamExpand: {"commands"}})
		var pe *core.ParseError
		require.ErrorAs(t, err, &pe)
		assert.Equal(t, filter.ECodeInvalidListParam.String(), pe.Code)
	})

	t.Run("BuildList compiles no expansion", func(t *testing.T) {
		req, err := r.Devices.ParseList(url.Values{filter.ParamExpand: {"commands"}, filter.ParamFacets: {"commands"}})
		require.NoError(t, err)
		_, err = r.Devices.BuildList(req, parsetest.RelationScopeT1())
		require.EqualError(t, err, "parse: devices: BuildList: the list request expands commands, whose rows List and ListPartial read")
		facets, err := r.Devices.BuildFacets(req, parsetest.RelationScopeT1())
		require.NoError(t, err, "a facet reads no expansion")
		assert.NotNil(t, facets)
	})
}

// An expansion is declared on a relation that can carry its rows: one
// grouped by the owner's key, a belongs-to naming its target by key, a
// positive limit, and a limit only beside Expandable. MaxExpandRows is
// positive.
func TestRelate_Expandable(t *testing.T) {
	commands := parse.MustResource[parsetest.RelCommand](onPostgres, "commands", parse.TenantColumn("tenant_id"))
	for _, tc := range []struct {
		name    string
		rel     parse.Relation
		wantErr string
	}{
		{"a limit without Expandable", parse.HasMany(commands, "device_id", parse.ExpandLimit(3)), `parse: devices: relation "rel": ExpandLimit caps an expansion, and the relation is not Expandable`},
		{"a limit below one", parse.HasMany(commands, "device_id", parse.Expandable(), parse.ExpandLimit(-1)), `parse: devices: relation "rel": ExpandLimit -1 is not positive`},
		{"a limit of none", parse.HasMany(commands, "device_id", parse.Expandable(), parse.ExpandLimit(0)), `parse: devices: relation "rel": ExpandLimit 0 is not positive`},
		{"a has-many on another owner column", parse.HasMany(commands, "device_id", parse.References("name"), parse.Expandable()), `parse: devices: relation "rel": an expansion groups related rows by the owner's key (id), and the relation correlates on name`},
		{"a belongs-to referencing another target column", parse.BelongsTo(commands, "name", parse.References("status"), parse.Expandable()), `parse: devices: relation "rel": an expansion names a belongs-to's target by its key (id), and the foreign key references status`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			devices := parse.MustResource[parsetest.RelDevice](onPostgres, "devices", parse.TenantColumn("tenant_id"))
			require.EqualError(t, devices.Relate("rel", tc.rel), tc.wantErr)
		})
	}
	_, err := parse.NewResource[parsetest.RelDevice](onPostgres, "devices", parse.MaxExpandRows(0))
	require.EqualError(t, err, "parse: devices: MaxExpandRows 0 is not positive")

	devices := parse.MustResource[parsetest.RelDevice](onPostgres, "devices", parse.TenantColumn("tenant_id"))
	require.NoError(t, devices.Relate("commands", parse.HasMany(commands, "device_id", parse.Expandable())))
	reg := parse.NewSchemaRegistry()
	require.NoError(t, parse.RegisterResource(reg, devices))
	require.NoError(t, parse.RegisterResource(reg, commands))
	f := reg.SchemaFor("devices").Filter.Fields["commands"]
	require.NotNil(t, f)
	assert.True(t, f.Expandable, "the schema document lists the expansion")
	assert.False(t, f.Includable, "an expansion does not make its relation includable")
	target := reg.SchemaFor(f.Relation.Target)
	require.NotNil(t, target, "the relation names the target's registered schema")
	assert.Contains(t, target.Mask.Fields, "status", "whose mask lists what fields[commands] may name")
}
