//go:build unit

package quarry_test

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

// A get request reads the field mask, includes and expansions a list
// reads, from a query and in transport-neutral form alike, and skips the
// parameters the server reads itself.
func TestParseGet_ReadsTheMaskIncludesAndExpansions(t *testing.T) {
	r := quarrytest.RelationResources(t, onPostgres)
	q := url.Values{
		filter.ParamFields: {"name, id"}, filter.ParamInclude: {"tags"}, filter.ParamExpand: {"commands,type"},
		filter.ExpandFieldsParam("commands"): {"status"},
	}
	req, err := r.Devices.ParseGet(q)
	require.NoError(t, err)
	assert.Equal(t, []string{"name", "id"}, req.Fields())
	assert.Equal(t, []string{"name", "id"}, req.FieldMembers())
	assert.Equal(t, []string{"tags"}, req.Include())
	assert.Equal(t, []string{"commands", "type"}, req.Expand())
	assert.Equal(t, []string{"status"}, req.ExpandFields("commands"))
	assert.Nil(t, req.ExpandFields("type"))

	in, err := r.Devices.ParseGetInput(quarry.GetInput{
		Fields: []string{"name", "id"}, Include: []string{"tags"}, Expand: []string{"commands", "type"},
		ExpandFields: map[string][]string{"commands": {"status"}},
	})
	require.NoError(t, err)
	assert.Equal(t, req.Fields(), in.Fields())
	assert.Equal(t, req.Expand(), in.Expand())
	assert.Equal(t, req.ExpandFields("commands"), in.ExpandFields("commands"))

	accepting, err := quarry.New[widget](onSQLite, "widgets", quarry.TenantColumn("tenant_id"), quarry.AcceptParams("_", "view"))
	require.NoError(t, err)
	_, err = accepting.ParseGet(url.Values{"_": {"123"}, "view": {"grid", "list"}})
	require.NoError(t, err, "accepted parameters are the endpoint's")
}

// A get reads one row by its key, so every parameter that shapes or
// filters a page is E2067 naming it, as is a get parameter given twice;
// a field, include or expansion names what a list's does, with a list's
// codes.
func TestParseGet_RefusesWhatShapesAPage(t *testing.T) {
	r := quarrytest.RelationResources(t, onPostgres)
	for _, name := range []string{
		filter.ParamFilter, filter.ParamSort, filter.ParamCursor, filter.ParamPageSize, filter.ParamIncludeTotal,
		filter.ParamIncludeDeleted, filter.ParamSearch, filter.ParamFacets, "name",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := r.Devices.ParseGet(url.Values{name: {"x"}})
			assertListParamNamed(t, err, name)
		})
	}
	_, err := r.Devices.ParseGet(url.Values{filter.ParamFields: {"name", "id"}})
	assertListParamNamed(t, err, filter.ParamFields)
	_, err = r.Devices.ParseGet(url.Values{filter.ParamExpand: {"commands"}, filter.ExpandFieldsParam("commands"): {"id", "status"}})
	assertListParamNamed(t, err, filter.ExpandFieldsParam("commands"))

	for _, tc := range []struct {
		name  string
		query url.Values
		code  string
	}{
		{"an unknown field", url.Values{filter.ParamFields: {"colour"}}, filter.ECodeUnknownField.String()},
		{"a column as a relation", url.Values{filter.ParamInclude: {"name"}}, filter.ECodeInvalidRelation.String()},
		{"a relation that does not expand", url.Values{filter.ParamExpand: {"zones"}}, filter.ECodeInvalidRelation.String()},
		{"a mask of a relation not expanded", url.Values{filter.ExpandFieldsParam("commands"): {"id"}}, filter.ECodeInvalidListParam.String()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := r.Devices.ParseGet(tc.query)
			pe, ok := errors.AsType[*core.ParseError](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, tc.code, pe.Code, pe.Message)
		})
	}
}

// A get refuses before it reads anything: another resource's request, a
// key its columns cannot hold, and more keys than one page reads.
func TestGet_RefusesBeforeItReads(t *testing.T) {
	r := quarrytest.RelationResources(t, onPostgres)
	other := quarrytest.RelationResources(t, onPostgres)
	scope := quarrytest.RelationScopeT1()
	foreign, err := other.Devices.ParseGet(url.Values{})
	require.NoError(t, err)
	_, err = r.Devices.Get(t.Context(), foreign, quarry.Key{"d1"}, scope)
	require.ErrorIs(t, err, quarry.ErrForeign)
	_, err = r.Devices.Get(t.Context(), nil, quarry.Key{"d1", "d2"}, scope)
	require.ErrorIs(t, err, quarry.ErrKeyInvalid)
	_, err = r.Devices.GetMany(t.Context(), nil, []quarry.Key{{"d1"}, {1}}, scope)
	require.ErrorIs(t, err, quarry.ErrKeyInvalid)
	require.ErrorContains(t, err, "get key 1")

	small, err := quarry.New[widget](onPostgres, "widgets", quarry.TenantColumn("tenant_id"), quarry.PageSize(1, 2))
	require.NoError(t, err)
	_, err = small.GetMany(t.Context(), nil, []quarry.Key{{"a"}, {"b"}, {"c"}}, quarry.Scope{Tenant: "t1"})
	require.ErrorIs(t, err, quarry.ErrTooManyRows)
}

// A row encodes as its item alone until it carries related keys or rows,
// and then as its item's members followed by the maps a page names the
// same, each only when not empty; an item that encodes as no object cannot
// carry them.
func TestRow_EncodesItsItemThenWhatItCarries(t *testing.T) {
	item := widget{ID: "w1", TenantID: "t1", Name: "one", Rank: 2}
	bare, err := json.Marshal(quarry.Row[widget]{Item: item})
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"w1","tenant_id":"t1","name":"one","rank":2,"deleted_at":null,"tags":null}`, string(bare))

	item.Tags = []string{"red", "blue"}
	row := quarry.Row[widget]{Item: item, Relations: map[string][]string{"tags": {"red", "blue"}}, Truncated: []string{"tags"}}
	for name, marshal := range map[string]func(any) ([]byte, error){
		"encoding/json": json.Marshal,
		"encoding/json/v2": func(v any) ([]byte, error) {
			data, err := jsonv2.Marshal(v)
			return data, err
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := marshal(row)
			require.NoError(t, err)
			assert.JSONEq(t, `{"id":"w1","tenant_id":"t1","name":"one","rank":2,"deleted_at":null,"tags":["red","blue"],
				"_relations":{"tags":["red","blue"]},"_truncated":["tags"]}`, string(got))
			assert.Equal(t, []string{"id", "tenant_id", "name", "rank", "deleted_at", "tags", "_relations", "_truncated"}, memberNames(t, got),
				"the item's members as it wrote them, then the row's")
		})
	}

	_, err = json.Marshal(quarry.Row[[]string]{Item: []string{"a"}, Truncated: []string{"tags"}})
	require.ErrorContains(t, err, "encodes as a JSON object")
}

// Define refuses a field that encodes under a member a get's row writes
// after its item's.
func TestDefine_RefusesAMemberARowCarries(t *testing.T) {
	type clashing struct {
		ID        string `json:"id"         db:"id"`
		Relations string `json:"_relations" db:"relations"`
	}
	_, err := quarry.Define[clashing]("clashes")
	require.ErrorContains(t, err, `field Relations encodes as member "_relations"`)
}

// memberNames are the names of the members of the JSON object data, in the
// order data holds them.
func memberNames(t *testing.T, data []byte) []string {
	t.Helper()
	dec := jsontext.NewDecoder(bytes.NewReader(data))
	start, err := dec.ReadToken()
	require.NoError(t, err)
	require.Equal(t, jsontext.Kind('{'), start.Kind())
	var (
		names []string
		name  jsontext.Token
	)
	for dec.PeekKind() != '}' {
		name, err = dec.ReadToken()
		require.NoError(t, err)
		names = append(names, name.String())
		err = dec.SkipValue()
		require.NoError(t, err)
	}
	return names
}
