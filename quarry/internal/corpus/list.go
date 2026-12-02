//go:build integration

package corpus

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"iter"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/exchange"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/dbtest"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

// governedTables are the fixture's tables, each with its rows: the memory
// store's and the databases'.
func governedTables() []govTable {
	text := func(name string) sqlColumn {
		text := column[string](name).required()
		return text
	}
	tables := []govTable{
		{sqlTable{name: "documents", key: []string{"id"}, columns: []sqlColumn{text("id"), text("tenant_id"), text("title")}}, [][]any{
			{"a1", "A", "alpha"}, {"a2", "A", "beta"}, {"b1", "B", "gamma"}, {"b2", "B", "delta"},
		}},
		{sqlTable{name: "notes", key: []string{"id"}, columns: []sqlColumn{text("id"), text("tenant_id"), text("document_id"), text("body"), column[time.Time]("deleted_at")}}, [][]any{
			{"n1", "A", "a1", "todo", nil},
			{"n2", "B", "b1", "urgent", nil},
			{"n3", "A", "b1", "stray", nil}, // A's row on B's document
			{"n4", "B", "b2", "urgent", nil},
			{"n5", "B", "b1", "archived", govDeleted()},
		}},
		{sqlTable{name: "reactions", key: []string{"id"}, columns: []sqlColumn{text("id"), text("tenant_id"), text("note_id"), text("kind")}}, [][]any{
			{"r1", "B", "n2", "up"},
			{"r2", "A", "n2", "down"}, // A's row on B's note
			{"r3", "A", "n1", "down"},
		}},
		{sqlTable{name: "labels", key: []string{"id"}, columns: []sqlColumn{text("id"), text("tenant_id"), text("name")}}, [][]any{
			{"la", "A", "red"}, {"lb", "B", "red"}, {"lc", "B", "blue"},
		}},
		{sqlTable{name: "document_labels", key: []string{"document_id", "label_id", "tenant_id"}, columns: []sqlColumn{text("document_id"), text("label_id"), text("tenant_id")}}, [][]any{
			{"a1", "la", "A"}, {"b1", "lb", "B"}, {"b1", "lc", "B"},
			{"b1", "la", "A"}, // A's pair on B's document
			{"a2", "lb", "B"}, // B's pair on A's document
		}},
		{sqlTable{name: "document_topics", columns: []sqlColumn{text("document_id"), text("topic_id"), text("tenant_id")}}, [][]any{
			{"a1", "x", "A"}, {"b1", "z", "B"},
			{"b1", "y", "A"}, // A's pair on B's document
		}},
	}
	return tables
}

// govTable is one fixture table and its rows.
type govTable struct {
	sqlTable
	rows [][]any
}

// govDeleted is a deleted_at value: a timestamp in each store.
func govDeleted() time.Time {
	deleted := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	return deleted
}

// loadGoverned creates and fills the fixture's tables on a fresh database
// of b, and returns the documents built on its provider.
func loadGoverned(t *testing.T, b sqlBackend) *quarry.Resource[quarrytest.GovDocument] {
	t.Helper()
	p, db := b.open(t)
	for _, tb := range governedTables() {
		b.load(t, db, tb.sqlTable, tb.rows)
	}
	governed := quarrytest.GovernedDocuments(t, p)
	return governed
}

// A governed list holds its rows and each row's relations to the row's
// tenant, on each backend.
func governedLists(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		runGovernedLists(t, b, loadGoverned(t, b))
	})
}

// A backend holding rows in memory lists each case as each backend does.
func governedListsMemory(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		r := loadGoverned(t, b)
		runGovernedMemory(t, r, func(t *testing.T, filterJSON string) governedResult {
			sqlResult := listGoverned(t, b, r, filterJSON, quarry.Scope{Governance: quarrytest.GovernanceA()})
			return sqlResult
		})
	})
}

// A governed graph whose tenant columns mix a UUID and a string type. On
// PostgreSQL no operator compares uuid and text: the comparison is by the
// UUID's text.
func governedMixedTypes(t *testing.T, engine Engine) {
	runOn(t, engine, runGovernedMixedTypes)
}

type governedCase struct {
	name   string
	filter string
	want   []string
}

func governedCases() []governedCase {
	cases := []governedCase{
		{"every governed row", ``, []string{"a1", "a2", "b1"}},
		{"a granted row's own related row", `{"notes":{"$some":{"body":"urgent"}}}`, []string{"b1"}},
		{"a row of another tenant on a granted row is not related", `{"notes":{"$some":{"body":"stray"}}}`, nil},
		{"none: a granted row is judged by its own related rows", `{"notes":{"$none":{"body":"urgent"}}}`, []string{"a1", "a2"}},
		{"a deleted related row is not related", `{"notes":{"$some":{"body":"archived"}}}`, nil},
		{"null: no related row of the row's tenant", `{"notes":{"$null":true}}`, []string{"a2"}},
		{"own tenant's related row", `{"notes":{"$some":{"body":"todo"}}}`, []string{"a1"}},
		{"depth two follows the granted row's tenant", `{"notes":{"$some":{"reactions":{"$some":{"kind":"up"}}}}}`, []string{"b1"}},
		{"depth two skips another tenant's rows", `{"notes":{"$some":{"reactions":{"$some":{"kind":"down"}}}}}`, []string{"a1"}},
		{"many-to-many: pair and target in the row's tenant", `{"labels":{"$some":{"name":"blue"}}}`, []string{"b1"}},
		{"many-to-many: each row's own labels", `{"labels":{"$some":{"name":"red"}}}`, []string{"a1", "b1"}},
		{"many-to-many id: another tenant's pair is not related", `{"labels":"la"}`, []string{"a1"}},
		{"many-to-many id: a pair of another tenant on an own row", `{"labels":"lb"}`, []string{"b1"}},
		{"pair table by key", `{"topics":"z"}`, []string{"b1"}},
		{"pair table by key: another tenant's pair", `{"topics":"y"}`, nil},
		{"combined with a column filter", `{"$or":[{"title":"beta"},{"labels":{"$some":{"name":"blue"}}}]}`, []string{"a2", "b1"}},
	}
	return cases
}

// governedResult is a list's page with its count, includes and facets.
type governedResult struct {
	ids      []string
	count    int64
	includes map[string]map[string][]string
	facets   map[string]map[string]int64
}

func governedIncludes() []string {
	relations := []string{"notes", "labels"}
	return relations
}

func listGoverned(t *testing.T, b sqlBackend, r *quarry.Resource[quarrytest.GovDocument], filterJSON string, scope quarry.Scope) governedResult {
	t.Helper()
	governed := listRelated(t, b, r, filterJSON, scope, governedIncludes())
	return governed
}

// listRelated lists filterJSON under scope on r's provider, b's, including
// and faceting relations; on a SQL engine its plan counts and facets in
// statements of their own.
func listRelated[T any](t *testing.T, b sqlBackend, r *quarry.Resource[T], filterJSON string, scope quarry.Scope, relations []string) governedResult {
	t.Helper()
	q := url.Values{
		filter.ParamPageSize: {"50"}, filter.ParamIncludeTotal: {"exact"},
		filter.ParamInclude: {strings.Join(relations, ",")}, filter.ParamFacets: {strings.Join(relations, ",")},
	}
	if filterJSON != "" {
		q.Set(filter.ParamFilter, filterJSON)
	}
	req, err := r.ParseList(q)
	require.NoError(t, err)
	if b.engine != Memory {
		quarrytest.Checked(t, r.Provider())
		plan, err := r.BuildList(req, scope)
		require.NoError(t, err)
		require.NotNil(t, plan.Count)
		require.NotNil(t, plan.Facets)
	}
	page := listPage(t, r, req, scope)

	res := governedResult{includes: map[string]map[string][]string{}, facets: map[string]map[string]int64{}}
	for _, item := range page.Items {
		key, err := r.Key(item)
		require.NoError(t, err)
		res.ids = append(res.ids, fmt.Sprint(key[0]))
	}
	slices.Sort(res.ids)
	require.NotNil(t, page.PageInfo.TotalCount)
	res.count = *page.PageInfo.TotalCount
	maps.Copy(res.includes, page.Relations)
	for field, buckets := range page.Facets {
		res.facets[field] = map[string]int64{}
		for _, bucket := range buckets {
			res.facets[field][bucket.Key] = bucket.Count
		}
	}
	return res
}

// runGovernedLists holds a governed list of r to its rows and each row's
// relations to the row's tenant, on r's database.
func runGovernedLists(t *testing.T, b sqlBackend, r *quarry.Resource[quarrytest.GovDocument]) {
	t.Helper()
	for _, tc := range governedCases() {
		t.Run(tc.name, func(t *testing.T) {
			got := listGoverned(t, b, r, tc.filter, quarry.Scope{Governance: quarrytest.GovernanceA()})
			assert.Equal(t, tc.want, got.ids)
			assert.Equal(t, int64(len(got.ids)), got.count, "the count is the page's")
			assert.Equal(t, facetsOfIncludes(got.ids, got.includes, governedIncludes()), got.facets, "the facets count the page's related rows")

			// A's rows are what the tenant floor lists: governance only
			// adds the grant.
			floor := listGoverned(t, b, r, tc.filter, quarry.Scope{Tenant: "A"})
			var own []string
			for _, id := range got.ids {
				if id != "b1" {
					own = append(own, id)
				}
			}
			assert.Equal(t, own, floor.ids)

			// Governance that grants nothing beyond the tenant is the floor.
			ungranted := listGoverned(t, b, r, tc.filter, quarry.Scope{Governance: quarrytest.GovEq("tenant_id", "A")})
			assert.Equal(t, floor, ungranted)
		})
	}

	t.Run("includes and facets of a granted row are its own tenant's", func(t *testing.T) {
		got := listGoverned(t, b, r, ``, quarry.Scope{Governance: quarrytest.GovernanceA()})
		assert.Equal(t, map[string]map[string][]string{
			"notes":  {"a1": {"n1"}, "b1": {"n2"}},       // not A's n3 or the deleted n5
			"labels": {"a1": {"la"}, "b1": {"lb", "lc"}}, // not A's pair to la, or B's on a2
		}, got.includes)
		assert.Equal(t, map[string]map[string]int64{
			"notes":  {"n1": 1, "n2": 1},
			"labels": {"la": 1, "lb": 1, "lc": 1},
		}, got.facets)
	})
}

// facetsOfIncludes counts the owners per related key among ids, as a
// relation facet counts them.
func facetsOfIncludes(ids []string, includes map[string]map[string][]string, relations []string) map[string]map[string]int64 {
	out := map[string]map[string]int64{}
	for _, field := range relations {
		for _, owner := range ids {
			for _, key := range includes[field][owner] {
				if out[field] == nil {
					out[field] = map[string]int64{}
				}
				out[field][key]++
			}
		}
	}
	return out
}

// runGovernedMemory lists each case of r as a backend holding rows in
// memory does: the composed policy selects the rows, and each tenant's rows are
// filtered and included with the relations resolved for that tenant.
func runGovernedMemory(t *testing.T, r *quarry.Resource[quarrytest.GovDocument], sqlResult func(t *testing.T, filterJSON string) governedResult) {
	t.Helper()
	store := governedMemory{}
	for _, tb := range governedTables() {
		for _, row := range tb.rows {
			m := map[string]any{}
			for i, c := range tb.columns {
				m[c.name] = row[i]
			}
			store[tb.name] = append(store[tb.name], m)
		}
	}
	for _, tc := range governedCases() {
		t.Run(tc.name, func(t *testing.T) {
			got := store.list(t, r, tc.filter, quarrytest.GovernanceA())
			assert.Equal(t, tc.want, got.ids)
			want := sqlResult(t, tc.filter)
			assert.Equal(t, want.ids, got.ids)
			assert.Equal(t, want.includes, got.includes)
		})
	}
}

// governedMemory is a store holding each table's rows by bare column.
type governedMemory map[string][]map[string]any

func (m governedMemory) list(t *testing.T, r *quarry.Resource[quarrytest.GovDocument], filterJSON string, governance *filter.PolicyConstraints) governedResult {
	t.Helper()
	ctx := context.Background()
	req, err := r.ParseListInput(quarry.ListInput{Filter: filterJSON})
	require.NoError(t, err)
	schema := r.FilterSchema()
	policy, err := filter.ApplyPolicyConstraints(schema, nil, filter.ComposeConstraints(
		filter.RepositoryScope{TenantColumn: r.TenantColumnName(), DeleteColumn: r.DeletedColumnName()}, governance, nil))
	require.NoError(t, err)

	byTenant := map[string][]map[string]any{}
	for _, row := range m[r.Table()] {
		table := r.Table()
		if m.selects(t, policy, table, row) {
			tenant, ok := row[r.TenantColumnName()].(string)
			require.True(t, ok)
			byTenant[tenant] = append(byTenant[tenant], row)
		}
	}
	res := governedResult{includes: map[string]map[string][]string{}}
	for _, tenant := range slices.Sorted(maps.Keys(byTenant)) {
		f := req.Filter()
		if f != nil {
			f, err = filter.ResolveMemberships(ctx, f, m, filter.ResolveRelationScope(filter.RelationScope{Tenant: tenant}))
			require.NoError(t, err)
		}
		var keys []core.Key
		for _, row := range byTenant[tenant] {
			matched := f == nil || m.selects(t, f.AST(), r.Table(), row)
			if matched {
				id, ok := row["id"].(string)
				require.True(t, ok)
				res.ids = append(res.ids, id)
				keys = append(keys, core.Key{id})
			}
		}
		for _, name := range governedIncludes() {
			rows, err := filter.ResolveInclude(ctx, schema.Fields[name], keys, m, filter.WithIncludeRelationScope(filter.RelationScope{Tenant: tenant}))
			require.NoError(t, err)
			if len(rows.IDs) == 0 {
				continue
			}
			if res.includes[name] == nil {
				res.includes[name] = map[string][]string{}
			}
			maps.Copy(res.includes[name], rows.IDs)
		}
	}
	slices.Sort(res.ids)
	return res
}

func (m governedMemory) selects(t *testing.T, ast *filter.FilterAST, table string, row map[string]any) bool {
	t.Helper()
	if ast == nil || ast.Root == nil {
		return true
	}
	truth, err := filter.Evaluate(ast.Root, governedRow(table, row))
	require.NoError(t, err)
	selects := truth == filter.True
	return selects
}

// governedRow reads a table's row by its qualified columns (table.column).
func governedRow(table string, row map[string]any) filter.ColumnRow {
	columnRow := func(column filter.ColumnRef) (any, bool) {
		if column.Table != table {
			return nil, false
		}
		v, ok := row[column.Column]
		return v, ok
	}
	return columnRow
}

func (m governedMemory) selected(l *filter.Lookup) ([]map[string]any, error) {
	rows, ok := m[l.Table]
	if !ok {
		err := fmt.Errorf("no table %q", l.Table)
		return nil, err
	}
	var out []map[string]any
	for _, row := range rows {
		ok, err := filter.MatchLookupRow(l.Where, func(name string) (any, bool) {
			v, ok := row[name]
			return v, ok
		})
		if err != nil {
			return nil, err
		}
		matched := ok && l.Filter != nil && l.Filter.AST() != nil && l.Filter.AST().Root != nil
		if matched {
			truth, err := filter.Evaluate(l.Filter.AST().Root, governedRow(l.Table, row))
			if err != nil {
				return nil, err
			}
			ok = truth == filter.True
		}
		if ok {
			out = append(out, row)
		}
	}
	return out, nil
}

func (m governedMemory) LookupValues(_ context.Context, l *filter.Lookup) ([]any, error) {
	rows, err := m.selected(l)
	if err != nil {
		return nil, err
	}
	out := make([]any, len(rows))
	for i, row := range rows {
		out[i], err = governedProject(l.Table, row, lookupColumns(l))
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (m governedMemory) LookupFilteredValues(ctx context.Context, l *filter.Lookup) ([]any, error) {
	filteredValues, err := m.LookupValues(ctx, l)
	return filteredValues, err
}

func (m governedMemory) LookupPairs(_ context.Context, l *filter.Lookup, owner []string) (iter.Seq2[filter.IncludePair, error], error) {
	rows, err := m.selected(l)
	if err != nil {
		return nil, err
	}
	pairs := func(yield func(filter.IncludePair, error) bool) {
		for _, row := range rows {
			o, err := governedProject(l.Table, row, owner)
			if err != nil {
				yield(filter.IncludePair{}, err)
				return
			}
			target, err := governedProject(l.Table, row, lookupColumns(l))
			if err != nil {
				yield(filter.IncludePair{}, err)
				return
			}
			if !yield(filter.IncludePair{Owner: o, Target: target}, nil) {
				return
			}
		}
	}
	return pairs, nil
}

// lookupColumns are the columns l projects.
func lookupColumns(l *filter.Lookup) []string {
	if l.ProjectKey != nil {
		return l.ProjectKey
	}
	columns := []string{l.Project}
	return columns
}

// governedProject is a row's value of its one column, or a core.Key of a
// value per column for several, as a lookup answers a projection.
func governedProject(table string, row map[string]any, columns []string) (any, error) {
	key := make(core.Key, len(columns))
	for i, c := range columns {
		v, ok := row[c]
		if !ok {
			err := fmt.Errorf("table %s has no column %q", table, c)
			return nil, err
		}
		key[i] = v
	}
	if len(key) == 1 {
		project := key[0]
		return project, nil
	}
	return key, nil
}

// Tenant columns of two types in one graph, both holding a UUID: a
// governed list compares each related row's tenant with the row's, by the
// UUID's text where a UUID column meets a string one. A pair table holds
// the owner's type.

type mixDevice[K any] struct {
	ID       string `json:"id"        db:"id"        quarry:"filter,sort"`
	TenantID K      `json:"tenant_id" db:"tenant_id"`
}

type mixCommand[K any] struct {
	ID       string `json:"id"        db:"id"        quarry:"filter,sort"`
	TenantID K      `json:"tenant_id" db:"tenant_id"`
	DeviceID string `json:"device_id" db:"device_id" quarry:"filter"`
	Status   string `json:"status"    db:"status"    quarry:"filter"`
}

type mixTag[K any] struct {
	ID       string `json:"id"        db:"id"        quarry:"filter,sort"`
	TenantID K      `json:"tenant_id" db:"tenant_id"`
	Name     string `json:"name"      db:"name"      quarry:"filter"`
}

const (
	mixU1 = "3f2504e0-4f89-41d3-9a0c-0305e82c3301"
	mixU2 = "6ba7b810-9dad-11d1-80b4-00c04fd430c8"
)

func mixRelations() []string {
	relations := []string{"commands", "tags"}
	return relations
}

// mixedDevices binds the graph under prefix on p.
func mixedDevices[O, R any](t *testing.T, p *quarry.Provider, prefix string) *quarry.Resource[mixDevice[O]] {
	t.Helper()
	devicesDef := quarry.MustDefine[mixDevice[O]](prefix+"devices", quarry.TenantColumn("tenant_id"))
	commands := quarry.MustDefine[mixCommand[R]](prefix+"commands", quarry.TenantColumn("tenant_id"))
	tags := quarry.MustDefine[mixTag[R]](prefix+"tags", quarry.TenantColumn("tenant_id"))
	model := quarry.MustModel(
		quarry.Related(devicesDef, "commands", quarry.HasMany(commands, "device_id", quarry.Indexed(), quarry.Includable(), quarry.Facetable(), quarry.OnDelete(quarry.Orphan))),
		quarry.Related(devicesDef, "tags", quarry.ManyToMany(tags,
			quarry.Junction{Table: prefix + "device_tags", Source: []string{"device_id"}, Target: []string{"tag_id"}, Tenant: "tenant_id"},
			quarry.Indexed(), quarry.Includable(), quarry.Facetable())),
	)
	bound := quarrytest.BindModel(t, model, p)
	devices := quarry.Of(bound, devicesDef)
	return devices
}

// loadMixed creates and fills the graph under prefix on db: the devices'
// and pairs' tenant columns hold an O, the related tables' an R. d2 is U2's,
// granted; d3 U2's, not. c3 and the pair d2-g1 are U1's rows on U2's
// device.
func loadMixed[O, R any](t *testing.T, b sqlBackend, db *sql.DB, prefix string) {
	t.Helper()
	text := func(name string) sqlColumn {
		text := column[string](name).required()
		return text
	}
	owner, related := column[O]("tenant_id").required(), column[R]("tenant_id").required()
	b.load(t, db, sqlTable{name: prefix + "devices", key: []string{"id"}, columns: []sqlColumn{text("id"), owner}},
		[][]any{{"d1", mixU1}, {"d2", mixU2}, {"d3", mixU2}})
	b.load(t, db, sqlTable{name: prefix + "commands", key: []string{"id"}, columns: []sqlColumn{text("id"), related, text("device_id"), text("status")}},
		[][]any{{"c1", mixU1, "d1", "sent"}, {"c2", mixU2, "d2", "sent"}, {"c3", mixU1, "d2", "sent"}, {"c4", mixU2, "d3", "sent"}})
	b.load(t, db, sqlTable{name: prefix + "tags", key: []string{"id"}, columns: []sqlColumn{text("id"), related, text("name")}},
		[][]any{{"g1", mixU1, "hot"}, {"g2", mixU2, "hot"}})
	b.load(t, db, sqlTable{name: prefix + "device_tags", columns: []sqlColumn{text("device_id"), text("tag_id"), owner}},
		[][]any{{"d1", "g1", mixU1}, {"d2", "g2", mixU2}, {"d2", "g1", mixU1}})
}

// runGovernedMixedTypes lists a governed graph whose tenant columns mix a
// UUID and a string type, both ways round.
func runGovernedMixedTypes(t *testing.T, b sqlBackend) {
	t.Helper()
	p, db := b.open(t)
	governance := &filter.PolicyConstraints{Or: []*filter.PolicyConstraints{quarrytest.GovEq("tenant_id", mixU1), quarrytest.GovEq("id", "d2")}}
	check := func(t *testing.T, list func(filterJSON string) governedResult) {
		t.Helper()
		for _, tc := range []struct {
			filter string
			want   []string
		}{
			{``, []string{"d1", "d2"}},
			{`{"commands":{"$some":{"status":"sent"}}}`, []string{"d1", "d2"}},
			{`{"commands":"c3"}`, nil},
			{`{"tags":"g1"}`, []string{"d1"}},
			{`{"tags":{"$some":{"name":"hot"}}}`, []string{"d1", "d2"}},
		} {
			assert.Equal(t, tc.want, list(tc.filter).ids, tc.filter)
		}
		got := list(``)
		assert.Equal(t, map[string]map[string][]string{
			"commands": {"d1": {"c1"}, "d2": {"c2"}},
			"tags":     {"d1": {"g1"}, "d2": {"g2"}},
		}, got.includes)
		assert.Equal(t, facetsOfIncludes(got.ids, got.includes, mixRelations()), got.facets)
	}

	t.Run("uuid owner, string related tables", func(t *testing.T) {
		loadMixed[uuid.UUID, string](t, b, db, "u_")
		r := mixedDevices[uuid.UUID, string](t, p, "u_")
		check(t, func(f string) governedResult {
			related := listRelated(t, b, r, f, quarry.Scope{Governance: governance}, mixRelations())
			return related
		})
	})
	t.Run("string owner, uuid related tables", func(t *testing.T) {
		loadMixed[string, uuid.UUID](t, b, db, "s_")
		r := mixedDevices[string, uuid.UUID](t, p, "s_")
		check(t, func(f string) governedResult {
			related := listRelated(t, b, r, f, quarry.Scope{Governance: governance}, mixRelations())
			return related
		})
	})
}

type gizmo struct {
	ID   int    `json:"id"   db:"id"   quarry:"filter,sort"`
	Name string `json:"name" db:"name" quarry:"filter,sort"`
	Rank int    `json:"rank" db:"rank" quarry:"filter,sort"`
}

// loadGizmos writes the gizmos into db.
func loadGizmos(t *testing.T, b sqlBackend, db *sql.DB) {
	t.Helper()
	table := sqlTable{name: "gizmos", key: []string{"id"}, columns: []sqlColumn{column[int64]("id"), column[string]("name").required(), column[int64]("rank").required()}}
	b.load(t, db, table, [][]any{
		{int64(1), "b", int64(3)}, {int64(2), "a", int64(1)}, {int64(3), "b", int64(2)}, {int64(4), "c", int64(5)},
		{int64(5), "a", int64(4)}, {int64(6), "b", int64(9)}, {int64(7), "z", int64(0)},
	})
}

func listBodyTransport(t *testing.T, engine Engine) {
	runOn(t, engine, runListBodyTransport)
}

func runListBodyTransport(t *testing.T, b sqlBackend) {
	p, db := b.open(t)
	loadGizmos(t, b, db)
	gizmos := quarry.MustNew[gizmo](p, "gizmos", quarry.PageSize(2, 10))
	const doc = `{"name":{"$in":["a","b","c"]}}`

	page := func(r *http.Request) *filter.Page[gizmo] {
		t.Helper()
		q, err := exchange.ParseQuery(r.URL.RawQuery)
		require.NoError(t, err)
		var req *quarry.ListRequest
		if r.Method == http.MethodPost {
			req, err = gizmos.ParseListPost(q, r.Header.Get("Content-Type"), r.Body)
		} else {
			req, err = gizmos.ParseList(q)
		}
		require.NoError(t, err)
		page := listPage(t, gizmos, req, quarry.Scope{})
		return page
	}
	get := func(cursor string) *http.Request {
		q := url.Values{filter.ParamFilter: {doc}, filter.ParamSort: {"name,-rank"}}
		if cursor != "" {
			q.Set(filter.ParamCursor, cursor)
		}
		requestWithContext := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/gizmos?"+q.Encode(), nil)
		return requestWithContext
	}
	post := func(cursor string) *http.Request {
		body := map[string]any{"filter": json.RawMessage(doc), "sort": "name,-rank"}
		if cursor != "" {
			body["cursor"] = cursor
		}
		b, err := json.Marshal(body)
		require.NoError(t, err)
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/gizmos", strings.NewReader(string(b)))
		r.Header.Set("Content-Type", "application/json")
		return r
	}
	ids := func(p *filter.Page[gizmo]) []int {
		ids := quarrytest.ItemIDs(p.Items, func(g gizmo) int { return g.ID })
		return ids
	}

	first := page(get(""))
	assert.Equal(t, ids(first), ids(page(post(""))), "both transports read the same first page")
	assert.Equal(t, first.PageInfo, page(post("")).PageInfo, "and mint the same cursors")

	// The walk alternates transports: each page continues the cursor the
	// other transport minted.
	var walked []int
	cursor, transports := "", []func(string) *http.Request{get, post}
	for i := range 10 {
		p := page(transports[i%2](cursor))
		walked = append(walked, ids(p)...)
		if !p.PageInfo.HasNextPage {
			break
		}
		cursor = string(p.PageInfo.EndCursor)
	}
	assert.Equal(t, []int{5, 2, 6, 1, 3, 4}, walked, "name ascending, then rank descending; z is filtered out")
}

// mustListQuery is the list query over fs and ss compiling for d.
func mustListQuery(t testing.TB, fs *filter.ResourceSchema, ss *filter.SortSchema, d filter.Dialect) *filter.ListQuery {
	t.Helper()
	lq, err := filter.NewListQuery(fs, ss, d)
	require.NoError(t, err)
	return lq
}

// A list's main fragment keeps the parameter offset it was asked for, while
// its count and facet statements, which run standalone, number their own
// parameters from the first: each runs as built.
func listOffsetDoesNotOffsetStandaloneQueries(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		bound := 50.0
		schema := &filter.ResourceSchema{Name: "items", PrimaryKey: []string{"id"}, SystemFields: map[string]*filter.FieldSchema{
			"id": {ExternalName: "id", Table: "items", Column: "id", DataType: core.FieldTypeString},
		}, Fields: map[string]*filter.FieldSchema{
			"status": {ExternalName: "status", Table: "items", Column: "status", DataType: core.FieldTypeString, AllowedOperators: []filter.FilterOperator{filter.OpEq}, Facetable: true},
			"price": {ExternalName: "price", Table: "items", Column: "price", DataType: core.FieldTypeFloat, Facetable: true, FacetSchema: &filter.FacetSchema{
				Type: filter.FacetTypeRange, Ranges: []filter.FacetRange{{Key: "low", Max: &bound}, {Key: "high", Min: &bound}},
			}},
		}}
		search := &filter.SearchSchema{Fields: []filter.SearchField{{Name: "status", Table: "items", Column: "status"}}}
		result, err := mustListQuery(t, schema, nil, b.dialect).WithSearchSchema(search).Build(
			filter.ListFilter(`{"status":"active"}`), filter.ListSearch("active"),
			filter.ListStartParam(3), filter.ListWithTotal(filter.TotalExact), filter.ListFacets("status", "price"),
		)
		require.NoError(t, err)
		require.Contains(t, result.Where, b.dialect.Placeholder(4), "main fragment preserves the requested offset")
		require.Contains(t, result.CountSQL, b.dialect.Placeholder(1))
		require.NotContains(t, result.CountSQL, b.dialect.Placeholder(4))

		db := b.db(t)
		dbtest.Exec(t, db,
			"CREATE TABLE items (id TEXT PRIMARY KEY, status TEXT, price REAL)",
			"INSERT INTO items VALUES ('a', 'active', 10), ('b', 'active', 60), ('c', 'inactive', 10)")
		require.Equal(t, []int64{2}, dbtest.QueryRows[int64](t, db, result.CountSQL, result.CountArgs...))
		facets := queryFacets(t, db, result.Facets.SQL, result.Facets.Args...)
		require.Equal(t, map[string]map[string]int64{"status": {"active": 2}, "price": {"low": 1, "high": 1}}, bucketCounts(facets))
	})
}
