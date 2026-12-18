//go:build unit

package patch

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
)

// providerDialect is a SQL provider whose write SQL differs from every
// built-in dialect's: each method marks what it renders. It overrides a
// quarry/filter dialect's every write method (sqlwrite.Dialect) and the key
// methods membership statements read, so a patch compiled for it is
// written through those methods alone. It cannot write a member named
// "nope", test one named "untestable" or compare a decimal, and refuses
// them as a provider does.
type providerDialect struct{ filter.SQLiteDialect }

func refused(what string) error {
	err := core.NewError(core.CodeOpNotSQLCompilable, "the provider cannot "+what)
	return err
}

func refusesMember(member []string, name string) error {
	if slices.Contains(member, name) {
		err := refused("reach member " + name)
		return err
	}
	return nil
}

func (providerDialect) MarshalValue(value any, _ core.TypeInfo) (any, error) { return value, nil }

func (providerDialect) AssignedParam(table, column, param string) (string, error) {
	assigned := "assigned(" + table + "." + column + ", " + param + ")"
	return assigned, nil
}

func (providerDialect) ChangedCondition(column, expr string, t core.TypeInfo) (string, error) {
	if t.Type == core.FieldTypeDecimal {
		err := refused("compare a decimal")
		return "", err
	}
	changedCondition := "changed(" + column + ", " + expr + ", " + string(t.Type) + ")"
	return changedCondition, nil
}

func (providerDialect) MonotonicStamp(column, bound string, step time.Duration) (string, error) {
	stamp := "monotonic(" + column + ", " + bound + ", " + step.String() + ")"
	return stamp, nil
}

func (providerDialect) ChangedDocumentCondition(column, doc string) (string, error) {
	changedDocumentCondition := "doc_changed(" + column + ", " + doc + ")"
	return changedDocumentCondition, nil
}

func (d providerDialect) AssignedValue(_, _ string, value any, t core.TypeInfo) (any, error) {
	bound, err := d.MarshalValue(value, t)
	return bound, err
}

func (providerDialect) AssignedDocument(table, column, doc string, t core.TypeInfo) string {
	assigned := "stored(" + table + "." + column + ", " + doc + ", " + string(t.Type) + ")"
	return assigned
}

func (providerDialect) MergePatch(doc string, p map[string]any, bind func(any) string) (string, error) {
	text, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	patch := "merge(" + doc + ", " + bind(string(text)) + ")"
	return patch, nil
}

func (providerDialect) ArrayAppend(table, column, array string, element any, _ core.TypeInfo, bind func(any) string) (string, error) {
	arrayAppend := "append(" + table + "." + column + ", " + array + ", " + bind(element) + ")"
	return arrayAppend, nil
}

func (providerDialect) MemberDocument(expr string) (string, error) {
	memberDocument := "doc(" + expr + ")"
	return memberDocument, nil
}

func (providerDialect) SetMember(doc string, member []string, value json.RawMessage, bind func(any) string) (string, error) {
	err := refusesMember(member, "nope")
	if err != nil {
		return "", err
	}
	setMember := "set(" + doc + ", " + bind(strings.Join(member, ".")) + ", " + bind(string(value)) + ")"
	return setMember, nil
}

func (providerDialect) RemoveMember(doc string, member []string, bind func(any) string) (string, error) {
	err := refusesMember(member, "nope")
	if err != nil {
		return "", err
	}
	removeMember := "remove(" + doc + ", " + bind(strings.Join(member, ".")) + ")"
	return removeMember, nil
}

func (providerDialect) HasMember(doc string, member []string, bind func(any) string) (string, error) {
	err := refusesMember(member, "untestable")
	if err != nil {
		return "", err
	}
	hasMember := "has(" + doc + ", " + bind(strings.Join(member, ".")) + ")"
	return hasMember, nil
}

func (providerDialect) IsObject(doc string, member []string, bind func(any) string) (string, error) {
	err := refusesMember(member, "untestable")
	if err != nil {
		return "", err
	}
	isObject := "object(" + doc + ", " + bind(strings.Join(member, ".")) + ")"
	return isObject, nil
}

func (providerDialect) DropEmptyMember(doc string, member []string, bind func(any) string) (string, error) {
	dropped := "dropped(" + doc + ", " + bind(strings.Join(member, ".")) + ")"
	return dropped, nil
}

func (providerDialect) KeyIn(_, alias string, columns []string, _ []core.TypeInfo, keys []core.Key, member bool, bind func(any) string) (string, error) {
	in := "in"
	if !member {
		in = "not_in"
	}
	keyIn := in + "(" + alias + "." + strings.Join(columns, "+") + ", " + bind(len(keys)) + ")"
	return keyIn, nil
}

func (providerDialect) KeyOperand(expr string, _ core.TypeInfo) string { return expr }

func (providerDialect) EquatedKey(c, _ core.KeyColumn, _ core.TypeInfo) (string, error) {
	return c.Expr, nil
}

func (providerDialect) RelationRows(_ *core.RelationSchema, owners, values []core.Key, tenant *core.PairTenant, bind func(any) string) (core.PairRows, error) {
	rows := core.PairRows{Sources: []string{"o.k"}, Targets: []string{"v.k"}, From: " FROM pairs(" + bind(len(owners)) + ", " + bind(len(values)) + ")", Where: []string{"rows_ok"}}
	if tenant != nil {
		rows.Tenant = "t." + bind(tenant.Value)
	}
	return rows, nil
}

func (providerDialect) RelationPairRows(_ *core.RelationSchema, pairs []core.Key, tenant *core.PairTenant, bind func(any) string) (core.PairRows, error) {
	rows := core.PairRows{Sources: []string{"p.o"}, Targets: []string{"p.v"}, From: " FROM pairs(" + bind(pairs) + ")", Where: []string{"rows_ok"}}
	if tenant != nil {
		rows.Tenant = "t." + bind(tenant.Value)
	}
	return rows, nil
}

// seamProfile leaves its labels out when they are empty.
type seamProfile struct {
	Labels map[string]string `json:"labels,omitempty"`
}

// seamSchema declares a json column raw, a native array tags, a document
// doc whose members a patch writes at any depth, and prof, a seamProfile
// whose members a patch writes.
func seamSchema(t *testing.T) *PatchSchema {
	t.Helper()
	ops := []PatchOp{PatchOpAdd, PatchOpReplace, PatchOpRemove}
	s, err := NewPatchSchema("things", map[string]*PathSchema{
		"/raw":     {AllowedOps: ops, DataType: core.FieldTypeJSON, SQLType: core.SQLJSON, SQLColumn: "raw"},
		"/amount":  {AllowedOps: ops, DataType: core.FieldTypeDecimal, SQLColumn: "amount"},
		"/tags":    {AllowedOps: append(slices.Clone(ops), PatchOpArrayAppend), DataType: core.FieldTypeArray, SQLColumn: "tags", GoType: reflect.TypeFor[[]string]()},
		"/doc":     {AllowedOps: ops, DataType: core.FieldTypeJSON, SQLType: core.SQLJSONB, SQLColumn: "doc"},
		"/doc/**":  {AllowedOps: ops, DataType: core.FieldTypeAny, SQLColumn: "doc"},
		"/prof":    {AllowedOps: ops, DataType: core.FieldTypeJSON, SQLType: core.SQLJSONB, SQLColumn: "prof", GoType: reflect.TypeFor[seamProfile]()},
		"/prof/**": {AllowedOps: ops, DataType: core.FieldTypeAny, SQLColumn: "prof"},
	})
	require.NoError(t, err)
	return s
}

// TestBuildPatchSQL_WritesThroughTheDialect compiles each piece of a
// patch's dialect-specific SQL for a provider of its own: the statement is
// what the provider's methods render, so a new SQL provider is one type.
func TestBuildPatchSQL_WritesThroughTheDialect(t *testing.T) {
	for _, tc := range []struct {
		name              string
		body              string
		set, pre, changed string
		args              []any
	}{
		{name: "a merge into a json column", body: `{"raw":{"a":1}}`,
			set:     `"raw" = stored(things.raw, merge("raw", ?1), json)`,
			changed: `(doc_changed("raw", merge("raw", ?1)))`,
			args:    []any{`{"a":1}`}},
		{name: "an append", body: `[{"op":"array_append","path":"/tags","value":"x"}]`,
			set:     `"tags" = stored(things.tags, append(things.tags, "tags", ?1), array)`,
			changed: `(changed("tags", append(things.tags, "tags", ?1), array))`,
			args:    []any{"x"}},
		{name: "two appends", body: `[{"op":"array_append","path":"/tags","value":"x"},{"op":"array_append","path":"/tags","value":"y"}]`,
			set:     `"tags" = stored(things.tags, append(things.tags, append(things.tags, "tags", ?1), ?2), array)`,
			changed: `(changed("tags", append(things.tags, append(things.tags, "tags", ?1), ?2), array))`,
			args:    []any{"x", "y"}},
		{name: "a column written whole", body: `{"tags":["x"]}`,
			set:     `"tags" = assigned(things.tags, ?1)`,
			changed: `(changed("tags", assigned(things.tags, ?1), array))`,
			args:    []any{[]any{"x"}}},
		{name: "a member added", body: `[{"op":"add","path":"/doc/b/c","value":1}]`,
			set:     `"doc" = stored(things.doc, set(doc("doc"), ?1, ?2), json)`,
			pre:     `(object(doc("doc"), ?3))`,
			changed: `(doc_changed("doc", set(doc("doc"), ?1, ?2)))`,
			args:    []any{"b.c", "1", "b"}},
		{name: "a member replaced and another removed", body: `[{"op":"replace","path":"/doc/a","value":2},{"op":"remove","path":"/doc/b"}]`,
			set:     `"doc" = stored(things.doc, remove(set(doc("doc"), ?1, ?2), ?3), json)`,
			pre:     `(has(doc("doc"), ?4) AND has(doc("doc"), ?5))`,
			changed: `(doc_changed("doc", remove(set(doc("doc"), ?1, ?2), ?3)))`,
			args:    []any{"a", "2", "b", "a", "b"}},
		{name: "an entry removed of a map the type leaves out when empty", body: `[{"op":"remove","path":"/prof/labels/a"}]`,
			set:     `"prof" = stored(things.prof, dropped(remove(doc("prof"), ?1), ?2), json)`,
			pre:     `(has(doc("prof"), ?3))`,
			changed: `(doc_changed("prof", dropped(remove(doc("prof"), ?1), ?2)))`,
			args:    []any{"labels.a", "labels", "labels.a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var parsed *ParsedPatch
			var err error
			if strings.HasPrefix(tc.body, "[") {
				parsed, err = NewParser(seamSchema(t), nil).Parse([]byte(tc.body))
			} else {
				parsed, err = ParseMergePatch([]byte(tc.body), seamSchema(t), nil)
			}
			require.NoError(t, err)
			res, err := BuildPatchSQL(parsed, providerDialect{}, WithTable("things"), WithChangePredicate())
			require.NoError(t, err)
			assert.Equal(t, tc.set, res.SetClause)
			assert.Equal(t, tc.pre, res.Precondition)
			assert.Equal(t, tc.changed, res.ChangePredicate)
			assert.Equal(t, tc.args, res.Args)
		})
	}
}

// TestBuildPatchSQL_StampsThroughTheDialect: a monotonic stamp is the
// provider's expression over the column's quoted name and its time bound
// as the column takes it.
func TestBuildPatchSQL_StampsThroughTheDialect(t *testing.T) {
	at := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	parsed, err := ParseMergePatch([]byte(`{"tags":["x"]}`), seamSchema(t), nil)
	require.NoError(t, err)
	res, err := BuildPatchSQL(parsed, providerDialect{}, WithTable("things"), WithMonotonicTimestamp("updated_at", at, time.Millisecond))
	require.NoError(t, err)
	assert.Equal(t, `"tags" = assigned(things.tags, ?1), "updated_at" = monotonic("updated_at", assigned(things.updated_at, ?2), 1ms)`, res.SetClause)
	assert.Equal(t, []any{[]any{"x"}, "2026-11-27T12:00:00.000000000Z"}, res.Args)
}

// TestBuildPatchSQL_ReportsTheDialectsRefusal: what a provider refuses to
// write, test or compare is the operation's E2070, naming its path.
func TestBuildPatchSQL_ReportsTheDialectsRefusal(t *testing.T) {
	for _, tc := range []struct {
		name, body, path string
	}{
		{"a member set", `[{"op":"add","path":"/doc/nope","value":1}]`, "/doc/nope"},
		{"a member removed", `[{"op":"remove","path":"/doc/nope"}]`, "/doc/nope"},
		{"a member tested", `[{"op":"replace","path":"/doc/untestable","value":1}]`, "/doc/untestable"},
		{"a member's parent tested", `[{"op":"add","path":"/doc/untestable/a","value":1}]`, "/doc/untestable/a"},
		{"a column compared", `[{"op":"replace","path":"/amount","value":"1.5"}]`, "/amount"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := NewParser(seamSchema(t), nil).Parse([]byte(tc.body))
			require.NoError(t, err)
			_, err = BuildPatchSQL(parsed, providerDialect{}, WithChangePredicate())
			require.ErrorIs(t, err, core.CodeOpNotSQLCompilable)
			var pe *core.Error
			require.ErrorAs(t, err, &pe)
			assert.Equal(t, tc.path, pe.Path)
			assert.Contains(t, pe.Message, "the provider cannot")
		})
	}
}

// TestRenderPreconditions_RefusesNoMember: a precondition is on a member
// of a document, never on the document whole.
func TestRenderPreconditions_RefusesNoMember(t *testing.T) {
	_, _, err := RenderPreconditions(providerDialect{}, []Precondition{{Op: 0, Path: "/doc", Column: "doc", Exists: true}}, func(any) string { return "?1" })
	require.ErrorContains(t, err, "names no member")
}

// TestRenderRelationOp_InsertsThroughTheDialect renders a membership
// change's statements from the provider's methods: an insert of pairs
// without a target table from the rows its RelationRows reads, and a
// replace's delete of the pairs it drops from its KeyIn.
func TestRenderRelationOp_InsertsThroughTheDialect(t *testing.T) {
	rel := &core.RelationSchema{JoinTable: "widget_tags", SourceColumns: []string{"widget_id"}, TargetColumns: []string{"tag_id"},
		SourceTypes: []core.TypeInfo{{Type: core.FieldTypeInt, NumberKind: reflect.Int}}, TargetTypes: []core.TypeInfo{{Type: core.FieldTypeUUID}},
		TenantColumn: "tenant_id"}
	const tenant = "00000000-0000-0000-0000-000000000101"
	const tag = "00000000-0000-0000-0000-00000000000c"
	opts := RenderRelationOpOptions{TenantValue: tenant}

	stmts, err := RenderRelationOp(RelationPatchOp{Field: "tags", Schema: rel, Verb: RelationVerbAdd, Values: []any{tag}}, providerDialect{}, []core.Key{{1}, {2}}, opts)
	require.NoError(t, err)
	require.Len(t, stmts, 1)
	assert.Equal(t, `INSERT INTO "widget_tags" ("widget_id", "tag_id", "tenant_id") SELECT o.k, v.k, t.?3 FROM pairs(?1, ?2) WHERE rows_ok ON CONFLICT DO NOTHING`, stmts[0].SQL)
	assert.Equal(t, []any{2, 1, tenant}, stmts[0].Args)

	stmts, err = RenderRelationOp(RelationPatchOp{Field: "tags", Schema: rel, Verb: RelationVerbReplace, Values: []any{tag}}, providerDialect{}, []core.Key{{1}}, opts)
	require.NoError(t, err)
	require.Len(t, stmts, 2)
	assert.Equal(t, `DELETE FROM "widget_tags" AS "pairs__" WHERE in(pairs__.widget_id, ?1) AND "pairs__"."tenant_id" = ?2 AND not_in(pairs__.tag_id, ?3)`, stmts[0].SQL)
	assert.Equal(t, []any{1, tenant, 1}, stmts[0].Args)
}

// TestRenderRelationPairs_InsertsEveryOwnersOwnTargets renders a create's
// pairs as one insert from the rows the provider's RelationPairRows reads:
// each owner with its own targets, normalized, an owner of none paired
// with nothing, and no statement for no pairs.
func TestRenderRelationPairs_InsertsEveryOwnersOwnTargets(t *testing.T) {
	rel := &core.RelationSchema{JoinTable: "widget_tags", SourceColumns: []string{"widget_id"}, TargetColumns: []string{"tag_id"},
		SourceTypes: []core.TypeInfo{{Type: core.FieldTypeInt, NumberKind: reflect.Int}}, TargetTypes: []core.TypeInfo{{Type: core.FieldTypeUUID}},
		TenantColumn: "tenant_id"}
	const tenant = "00000000-0000-0000-0000-000000000101"
	const red = "00000000-0000-0000-0000-00000000000c"
	const blue = "00000000-0000-0000-0000-00000000000d"
	opts := RenderRelationOpOptions{TenantValue: tenant}

	pairs := RelationPairs{Field: "tags", Schema: rel, Owners: []core.Key{{1}, {2}, {3}}, Targets: [][]any{{red, blue}, nil, {"00000000-0000-0000-0000-00000000000C"}}}
	st, err := RenderRelationPairs(pairs, providerDialect{}, opts)
	require.NoError(t, err)
	assert.Equal(t, `INSERT INTO "widget_tags" ("widget_id", "tag_id", "tenant_id") SELECT p.o, p.v, t.?2 FROM pairs(?1) WHERE rows_ok ON CONFLICT DO NOTHING`, st.SQL)
	want := []core.Key{{int64(1), red}, {int64(1), blue}, {int64(3), red}}
	assert.Equal(t, []any{want, tenant}, st.Args)

	st, err = RenderRelationPairs(RelationPairs{Field: "tags", Schema: rel, Owners: []core.Key{{1}}, Targets: [][]any{nil}}, providerDialect{}, opts)
	require.NoError(t, err)
	assert.Empty(t, st.SQL)

	_, err = RenderRelationPairs(RelationPairs{Field: "tags", Schema: rel, Owners: []core.Key{{1}}, Targets: [][]any{{red}}}, providerDialect{}, RenderRelationOpOptions{})
	require.ErrorContains(t, err, "tenant-scoped")
}
