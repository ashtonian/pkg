//go:build unit || integration

package quarrytest

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
)

// BenchOwner is a row of bench_owners, each owning benchChildren rows of
// bench_children.
type BenchOwner struct {
	ID   string `json:"id"   db:"id"   quarry:"filter,sort"`
	Name string `json:"name" db:"name" quarry:"filter,patch"`
}

// BenchChild is a row of bench_children: a state and a 200-byte note.
type BenchChild struct {
	ID      string `json:"id"       db:"id"       quarry:"filter,sort"`
	OwnerID string `json:"owner_id" db:"owner_id" quarry:"filter"`
	State   string `json:"state"    db:"state"    quarry:"filter"`
	Note    string `json:"note"     db:"note"`
}

const (
	benchOwners   = 1000
	benchChildren = 5
	// benchExpandPage is the page of owners the expansion benchmarks list:
	// at the default MaxExpandRows one expansion carries up to 10 rows an
	// owner of it, more than an owner has.
	benchExpandPage = 50
)

// ExpandBenchTables are bench_owners' and bench_children's CREATE TABLE
// and the index an include of the children reads each owner's first
// children by: the owner, then the child's key in the code-point order
// codePoint renders (filter.Dialect.CodePointOrder), the order an include
// takes them in.
func ExpandBenchTables(codePoint func(expr string) string) []string {
	tables := []string{
		"CREATE TABLE bench_owners (id TEXT PRIMARY KEY, name TEXT NOT NULL)",
		"CREATE TABLE bench_children (id TEXT PRIMARY KEY, owner_id TEXT NOT NULL, state TEXT NOT NULL, note TEXT NOT NULL)",
		"CREATE INDEX bench_children_owner ON bench_children (owner_id, " + codePoint("id") + ")",
	}
	return tables
}

// BenchTable is a table of the expansion benchmarks' rows: its columns
// and each row's values in their order.
type BenchTable struct {
	Name    string
	Columns []string
	Rows    [][]any
}

// ExpandBenchData are the owners and their children, as ExpandBenchTables
// declares them.
func ExpandBenchData() []BenchTable {
	owners := make([][]any, 0, benchOwners)
	children := make([][]any, 0, benchOwners*benchChildren)
	note := strings.Repeat("n", 200)
	for i := range benchOwners {
		owner := fmt.Sprintf("o%05d", i)
		owners = append(owners, []any{owner, "owner " + strconv.Itoa(i)})
		for c := range benchChildren {
			children = append(children, []any{fmt.Sprintf("%s-c%d", owner, c), owner, []string{"ok", "worn"}[c%2], note})
		}
	}
	tables := []BenchTable{
		{Name: "bench_owners", Columns: []string{"id", "name"}, Rows: owners},
		{Name: "bench_children", Columns: []string{"id", "owner_id", "state", "note"}, Rows: children},
	}
	return tables
}

// ExpandBenchRows are the INSERTs of ExpandBenchData's tables, each with
// its rows' values, their parameters written by placeholder (1-based).
func ExpandBenchRows(placeholder func(n int) string) map[string][][]any {
	rows := map[string][][]any{}
	for _, t := range ExpandBenchData() {
		params := make([]string, len(t.Columns))
		for i := range params {
			params[i] = placeholder(i + 1)
		}
		rows["INSERT INTO "+t.Name+" VALUES ("+strings.Join(params, ", ")+")"] = t.Rows
	}
	return rows
}

// BenchExpandLists benchmarks a page of owners on p, a provider over the
// tables ExpandBenchTables declares holding ExpandBenchRows, read with its
// children four ways, each page then encoded as a handler writes it:
//
//   - include: the children's keys alone (include=children);
//   - list then list: the page, then the children's own list of the page's
//     owners, as a client reads a has-many's rows without an expansion;
//   - expand: the keys and the rows in one list (expand=children);
//   - expand with fields: the same under the rows' mask
//     (fields[children]=state).
func BenchExpandLists(b *testing.B, p *quarry.Provider) {
	b.Helper()
	ctx := b.Context()
	ownersDef := quarry.MustDefine[BenchOwner]("bench_owners")
	childrenDef := quarry.MustDefine[BenchChild]("bench_children", quarry.PageSize(benchExpandPage, benchExpandPage*benchChildren))
	model := quarry.MustModel(quarry.Related(ownersDef, "children", quarry.HasMany(childrenDef, "owner_id", quarry.Indexed(), quarry.Includable(), quarry.Expandable(), quarry.OnDelete(quarry.Orphan))))
	bound := BindModel(b, model, p)
	owners := quarry.Of(bound, ownersDef)
	children := quarry.Of(bound, childrenDef)
	request := func(q url.Values) *quarry.ListRequest {
		q.Set(filter.ParamSort, "id")
		q.Set(filter.ParamPageSize, strconv.Itoa(benchExpandPage))
		req, err := owners.ParseList(q)
		if err != nil {
			b.Fatal(err)
		}
		return req
	}
	plain := request(url.Values{})
	included := request(url.Values{filter.ParamInclude: {"children"}})
	expanded := request(url.Values{filter.ParamExpand: {"children"}})
	masked := request(url.Values{filter.ParamExpand: {"children"}, filter.ExpandFieldsParam("children"): {"state"}})

	list := func(req *quarry.ListRequest) func() (int, error) {
		fn := func() (int, error) {
			page, err := owners.List(ctx, req, quarry.Scope{})
			if err != nil {
				return 0, err
			}
			data, err := json.Marshal(page)
			n := len(data)
			return n, err
		}
		return fn
	}
	followUp := func() (int, error) {
		page, err := owners.List(ctx, plain, quarry.Scope{})
		if err != nil {
			return 0, err
		}
		ids := make([]string, len(page.Items))
		for i, owner := range page.Items {
			ids[i] = owner.ID
		}
		doc, err := json.Marshal(map[string]any{"owner_id": map[string]any{"$in": ids}})
		if err != nil {
			return 0, err
		}
		req, err := children.ParseListInput(quarry.ListInput{Filter: string(doc), PageSize: len(ids) * benchChildren})
		if err != nil {
			return 0, err
		}
		rows, err := children.List(ctx, req, quarry.Scope{})
		if err != nil {
			return 0, err
		}
		first, err := json.Marshal(page)
		if err != nil {
			return 0, err
		}
		second, err := json.Marshal(rows)
		followUp := len(first) + len(second)
		return followUp, err
	}
	for _, bb := range []struct {
		name string
		read func() (int, error)
	}{
		{"include", list(included)},
		{"list then list", followUp},
		{"expand", list(expanded)},
		{"expand with fields", list(masked)},
	} {
		b.Run(bb.name, func(b *testing.B) {
			b.ReportAllocs()
			var size int
			for b.Loop() {
				n, err := bb.read()
				if err != nil {
					b.Fatal(err)
				}
				size = n
			}
			b.ReportMetric(float64(size), "B/page")
		})
	}
}
