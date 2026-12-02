//go:build unit

package quarry_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
)

// builderOf is the name of the builder of the verb op: Build, then each of
// op's words capitalized, BuildUpdateBatch for "update batch".
func builderOf(op quarry.Operation) string {
	var b strings.Builder
	b.WriteString("Build")
	for word := range strings.FieldsSeq(string(op)) {
		runes := []rune(word)
		runes[0] = unicode.ToUpper(runes[0])
		b.WriteString(string(runes))
	}
	name := b.String()
	return name
}

// Every verb a SQL provider runs has a builder that compiles the statements
// it runs: each operation the resource serves (Operations, restore among
// them for a resource with a deleted column), and the verbs it runs
// without serving them to a client. The builder returns a plan and an
// error, so removing one fails its verb's subtest.
func TestBuilders_EveryVerbHasOne(t *testing.T) {
	r := widgets(t)
	served := r.Operations()
	require.Contains(t, served, quarry.OperationRestore, "a resource with a deleted column serves restore")
	verbs := slices.Concat(served, []quarry.Operation{quarry.OperationCount, quarry.OperationExists, quarry.OperationUpdateBatch})
	resource := reflect.TypeOf(r)
	for _, op := range verbs {
		name := builderOf(op)
		t.Run(name, func(t *testing.T) {
			method, ok := resource.MethodByName(name)
			require.True(t, ok, "%s has no builder %s", op, name)
			built := method.Type
			require.Equal(t, 2, built.NumOut(), "%s returns what it compiled and an error", name)
			assert.Equal(t, reflect.Pointer, built.Out(0).Kind(), name)
			assert.True(t, built.Out(1).Implements(reflect.TypeFor[error]()), name)
		})
	}
}

// A get's plan reads its keys' rows, each key once in the order first
// named, under the floor a list in the scope reads, and its includes once
// the rows' keys are known; a get of no keys reads nothing, and the plan
// describes no value.
func TestBuildGet_ReadsItsKeysRows(t *testing.T) {
	r := widgets(t)
	t1 := quarry.Scope{Tenant: "t1"}
	req, err := r.ParseGetInput(quarry.GetInput{Include: []string{"tags"}})
	require.NoError(t, err)
	plan, err := r.BuildGet(req, []quarry.Key{{"w2"}, {"w1"}, {"w2"}}, t1)
	require.NoError(t, err)
	assert.Equal(t, []quarry.Key{{"w2"}, {"w1"}}, plan.Keys)
	require.NotNil(t, plan.Rows)
	assert.Contains(t, plan.Rows.SQL, `FROM "widgets"`)
	assert.Contains(t, plan.Rows.SQL, `"widgets"."tenant_id" = `)
	assert.Contains(t, plan.Rows.SQL, `"widgets"."deleted_at" IS NULL`)
	assert.Equal(t, []string{"tags"}, plan.Include)
	includes, err := r.IncludeQueries(plan, plan.Keys)
	require.NoError(t, err)
	require.Len(t, includes, 1)
	assert.Equal(t, "tags", includes[0].Field)

	described := plan.Describe()
	assert.Equal(t, quarry.OperationGet, described.Operation)
	assert.Equal(t, []quarry.StageName{quarry.StagePage, quarry.StageInclude}, []quarry.StageName{described.Stages[0].Name, described.Stages[1].Name})
	assert.NotContains(t, strings.Join(described.Stages[0].Params, ","), "w1", "a parameter is described by its type")

	none, err := r.BuildGet(nil, nil, t1)
	require.NoError(t, err)
	assert.Nil(t, none.Rows, "no keys read nothing")
	assert.Empty(t, none.Describe().Stages)

	_, err = r.BuildGet(nil, []quarry.Key{{"a"}, {"b"}, {"c"}, {"d"}}, t1)
	require.ErrorIs(t, err, quarry.ErrTooManyRows, "more keys than the maximum page size")
	_, err = r.BuildGet(nil, []quarry.Key{{"w1", "w2"}}, t1)
	require.ErrorIs(t, err, quarry.ErrKeyInvalid)
	_, err = r.BuildGet(nil, []quarry.Key{{"w1"}}, quarry.Scope{})
	require.ErrorIs(t, err, quarry.ErrTenantRequired)

	locked, err := widgetsOn(t, onPostgres).BuildGet(nil, []quarry.Key{{"w1"}}, t1, quarry.ForUpdate())
	require.NoError(t, err)
	assert.True(t, strings.HasSuffix(locked.Rows.SQL, " FOR UPDATE"), "a locking get's rows are locked: %s", locked.Rows.SQL)
}

// An existence check's plan selects the key's columns alone, under the
// floor a get's does, and includes nothing.
func TestBuildExists_SelectsTheKeyAlone(t *testing.T) {
	r := widgets(t)
	plan, err := r.BuildExists(quarry.Key{"w1"}, quarry.Scope{Tenant: "t1"})
	require.NoError(t, err)
	require.NotNil(t, plan.Rows)
	assert.True(t, strings.HasPrefix(plan.Rows.SQL, `SELECT "widgets"."id" FROM "widgets" WHERE `), plan.Rows.SQL)
	assert.Empty(t, plan.Include)
	assert.Equal(t, []quarry.Key{{"w1"}}, plan.Keys)
	described := plan.Describe()
	assert.Equal(t, quarry.OperationExists, described.Operation)
	require.Len(t, described.Stages, 1)
	assert.Equal(t, quarry.StagePage, described.Stages[0].Name)
}

// IncludeQueries refuses a get plan another resource built, and a nil
// one, as it refuses a list plan, and no plan at all.
func TestIncludeQueries_RefusesAnotherResourcesGetPlan(t *testing.T) {
	r := widgets(t)
	other, err := quarry.New[widget](onSQLite, "other_widgets", quarry.TenantColumn("tenant_id"))
	require.NoError(t, err)
	plan, err := other.BuildGet(nil, []quarry.Key{{"w1"}}, quarry.Scope{Tenant: "t1"})
	require.NoError(t, err)
	_, err = r.IncludeQueries(plan, []quarry.Key{{"w1"}})
	require.ErrorContains(t, err, `get plan built for "other_widgets"`)
	var none *quarry.GetPlan
	_, err = r.IncludeQueries(none, []quarry.Key{{"w1"}})
	require.ErrorContains(t, err, "nil get plan")
	var list *quarry.ListPlan
	_, err = r.IncludeQueries(list, []quarry.Key{{"w1"}})
	require.ErrorContains(t, err, "nil list plan")
	_, err = r.IncludeQueries(nil, []quarry.Key{{"w1"}})
	require.ErrorContains(t, err, "nil plan")
}
