//go:build unit

package quarry

import (
	"encoding/json"
	"errors"
	"flag"
	"maps"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
)

type capOwner struct {
	ID string `json:"id" db:"id" quarry:"filter,sort"`
}

type capItem struct {
	ID      string `json:"id"       db:"id"       quarry:"filter,sort"`
	OwnerID string `json:"owner_id" db:"owner_id" quarry:"filter"`
}

// expandConformancePath records the server's verdict on a table of list
// expansions, each as the GET a client sends of it reads, which
// quarry/client (Schema.ExpandPerItem) and the TypeScript client
// (expandPerItem, and the lists it checks before sending) read and must
// agree with.
// Regenerate it after an intentional change to how a page's expanded rows
// are shared:
//
//	go test -tags=unit -run TestEmitExpandConformance -update ./
const expandConformancePath = "testdata/expand_conformance.json"

// expandList is a resource's list bounds, as its schema document states
// them.
type expandList struct {
	DefaultPageSize int `json:"default_page_size"`
	MaxPageSize     int `json:"max_page_size"`
	MaxExpandRows   int `json:"max_expand_rows"`
}

// expandBounds are the PageBounds of the endpoint a list is sent to, which
// the resource's schema document does not state.
type expandBounds struct {
	Default int `json:"default"`
	Max     int `json:"max"`
}

// expandRefusal is the Error a list's expansions are refused with,
// and the field or the parameter it names.
type expandRefusal struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Field     string `json:"field,omitempty"`
	Parameter string `json:"parameter,omitempty"`
}

// expandCase is one case of expandConformancePath: a resource's list
// bounds and has-many relations, each expandable under its ExpandLimit,
// beside the key "id", a field that is no relation; a list's expansions,
// as a client's list parameters hold them, and page size, zero for the
// default; the page bounds of the endpoint it is sent to, nil for one that
// keeps the resource's; and the server's answer, the rows of the page it
// reads, and the rows each expanded relation's items carry or the refusal.
type expandCase struct {
	Name       string         `json:"name"`
	List       expandList     `json:"list"`
	PageBounds *expandBounds  `json:"page_bounds,omitempty"`
	Relations  map[string]int `json:"relations"`
	Expand     []string       `json:"expand"`
	PageSize   int            `json:"page_size"`
	PageRows   int            `json:"page_rows"`
	PerItem    map[string]int `json:"per_item,omitempty"`
	Error      *expandRefusal `json:"error,omitempty"`
}

// expandInputs are the table's cases, at the extremes of both caps: page
// size 1, the largest page size, fewer rows a page than items, names the
// server refuses before it shares the page's rows, names one element lists
// apart by commas, as the query a client sends lists every name, and
// endpoints whose own page sizes turn the resource's verdict either way.
func expandInputs() []expandCase {
	small := expandList{DefaultPageSize: 50, MaxPageSize: 200, MaxExpandRows: 500}
	mixed := map[string]int{"children": 20, "parent": 1, "tags": 20}
	one := map[string]int{"a": DefaultExpandLimit}
	three := map[string]int{"a": DefaultExpandLimit, "b": DefaultExpandLimit, "c": DefaultExpandLimit}
	bounds := func(maxPage, maxRows int) expandList {
		l := expandList{DefaultPageSize: 1, MaxPageSize: maxPage, MaxExpandRows: maxRows}
		return l
	}
	wide := expandList{DefaultPageSize: 200, MaxPageSize: 1000, MaxExpandRows: DefaultMaxExpandRows}
	usual := expandList{DefaultPageSize: 50, MaxPageSize: 1000, MaxExpandRows: DefaultMaxExpandRows}
	cases := []expandCase{
		{Name: "page size 1", List: bounds(1000, DefaultMaxExpandRows), Relations: one, Expand: []string{"a"}, PageSize: 1},
		{Name: "page size 1 over three relations", List: bounds(1000, DefaultMaxExpandRows), Relations: three, Expand: []string{"a", "b", "c"}, PageSize: 1},
		{Name: "the default page size", List: small, Relations: mixed, Expand: []string{"children"}},
		{Name: "the relation's limit below the share", List: small, Relations: mixed, Expand: []string{"children"}, PageSize: 10},
		{Name: "a share of two, the names read as the server reads them", List: small, Relations: mixed, Expand: []string{" children ", "tags", "tags", ""}, PageSize: 50},
		{Name: "a share of two, one element listing both names", List: small, Relations: mixed, Expand: []string{"children,tags"}, PageSize: 50},
		{Name: "each relation's own limit", List: small, Relations: mixed, Expand: []string{"children", "parent"}, PageSize: 10},
		{Name: "a page clamped to the maximum", List: small, Relations: mixed, Expand: []string{"children", "parent"}, PageSize: 1000},
		{Name: "the largest page at one row an item", List: bounds(500, DefaultMaxExpandRows), Relations: one, Expand: []string{"a"}, PageSize: 500},
		{Name: "the largest page at one row an item of three relations", List: bounds(166, DefaultMaxExpandRows), Relations: three, Expand: []string{"a", "b", "c"}, PageSize: 166},
		{Name: "the largest page clamping a larger request", List: bounds(250, DefaultMaxExpandRows), Relations: one, Expand: []string{"a"}, PageSize: 4000},
		{Name: "as many expanded rows as items", List: bounds(1000, 10), Relations: one, Expand: []string{"a"}, PageSize: 10},
		{Name: "page size 1 under fewer expanded rows than the limit", List: bounds(1000, 3), Relations: one, Expand: []string{"a"}, PageSize: 1},
		{Name: "the largest page, past one row an item", List: bounds(1000, DefaultMaxExpandRows), Relations: one, Expand: []string{"a"}, PageSize: 1000},
		{Name: "fewer expanded rows than items", List: bounds(1000, 10), Relations: one, Expand: []string{"a"}, PageSize: 50},
		{Name: "a clamped page too large for three relations", List: small, Relations: mixed, Expand: []string{"children", "parent", "tags"}, PageSize: 1000},
		{Name: "a field of no name", List: small, Relations: mixed, Expand: []string{"children", "nope"}, PageSize: 50},
		{Name: "a field that is no relation", List: small, Relations: mixed, Expand: []string{"children", "id"}, PageSize: 50},
		{Name: "a refused name before a page too large", List: small, Relations: mixed, Expand: []string{"children", "parent", "nope"}, PageSize: 1000},
		{Name: "a field of no name beside an expandable one in one element", List: small, Relations: mixed, Expand: []string{"children, nope"}, PageSize: 50},
		{Name: "an endpoint clamping a page too large for the resource", List: usual, PageBounds: &expandBounds{25, 100}, Relations: one, Expand: []string{"a"}, PageSize: 600},
		{Name: "an endpoint's default below a resource's too large", List: wide, PageBounds: &expandBounds{25, 100}, Relations: three, Expand: []string{"a", "b", "c"}},
		{Name: "an endpoint's default above the resource's", List: usual, PageBounds: &expandBounds{100, 1000}, Relations: one, Expand: []string{"a"}},
		{Name: "an endpoint's default too large", List: usual, PageBounds: &expandBounds{600, 1000}, Relations: one, Expand: []string{"a"}},
	}
	return cases
}

// verdict is the server's answer to the GET of c's list, its names joined
// by commas in one expand parameter as the clients send them: the rows
// each expanded relation's items carry, or the Error its expansions are
// refused with. Each item carries at most its relation's ExpandLimit, and
// the page's items together at most MaxExpandRows over every relation it
// expands.
func (c expandCase) verdict(t *testing.T) expandCase {
	t.Helper()
	p := compiling(t, filter.PostgresDialect{})
	ownersDef := MustDefine[capOwner]("cap_owners", PageSize(c.List.DefaultPageSize, c.List.MaxPageSize), MaxExpandRows(c.List.MaxExpandRows))
	items := MustDefine[capItem]("cap_items")
	var relations []ModelRelation
	for _, name := range slices.Sorted(maps.Keys(c.Relations)) {
		relations = append(relations, Related(ownersDef, name, HasMany(items, "owner_id", Expandable(), ExpandLimit(c.Relations[name]))))
	}
	model, err := NewModel(relations...)
	require.NoError(t, err)
	bound, err := model.Bind(p)
	require.NoError(t, err)
	owners := Of(bound, ownersDef)
	var bounds []ListParseOption
	if c.PageBounds != nil {
		bounds = append(bounds, PageBounds(c.PageBounds.Default, c.PageBounds.Max))
	}
	query := url.Values{}
	if c.PageSize != 0 {
		query.Set(filter.ParamPageSize, strconv.Itoa(c.PageSize))
	}
	plain, err := owners.ParseList(query, bounds...)
	require.NoError(t, err, "%s: the list without its expansions", c.Name)
	c.PageRows = plain.PageSize()
	if len(c.Expand) > 0 {
		query.Set(filter.ParamExpand, strings.Join(c.Expand, ","))
	}
	req, err := owners.ParseList(query, bounds...)
	if err != nil {
		pe, ok := errors.AsType[*core.Error](err)
		require.True(t, ok, "%s: refused with a server fault, not an Error: %v", c.Name, err)
		field, _ := pe.Details[core.DetailField].(string)
		parameter, _ := pe.Details[core.DetailParameter].(string)
		c.Error = &expandRefusal{Code: pe.Code, Message: pe.Message, Field: field, Parameter: parameter}
		return c
	}
	c.PerItem = make(map[string]int, len(req.expand))
	for _, e := range req.expand {
		c.PerItem[e.name] = e.perOwner
		assert.LessOrEqual(t, e.perOwner, c.Relations[e.name], "%s: %s's limit", c.Name, e.name)
		assert.LessOrEqual(t, req.pageSize*e.perOwner*len(req.expand), c.List.MaxExpandRows, "%s: the page's rows", c.Name)
	}
	return c
}

// The server shares a page's expanded rows evenly among its expansions:
// each item carries at most its relation's ExpandLimit and its share over
// the page size, a page that cannot carry one row an item is refused on
// page_size, and a name of no expandable relation is refused before the
// page is. TestEmitExpandConformance records each verdict for the clients
// and requires the file to hold them.
func TestEmitExpandConformance(t *testing.T) {
	var corpus struct {
		Cases []expandCase `json:"cases"`
	}
	for _, c := range expandInputs() {
		corpus.Cases = append(corpus.Cases, c.verdict(t))
	}
	got, err := json.MarshalIndent(corpus, "", "  ")
	require.NoError(t, err)
	got = append(got, '\n')
	update := flag.Lookup("update")
	matched := update != nil && update.Value.String() == "true"
	if matched {
		require.NoError(t, os.WriteFile(expandConformancePath, got, 0o644))
	}
	want, err := os.ReadFile(expandConformancePath)
	require.NoError(t, err, "missing table; regenerate with -run TestEmitExpandConformance -update")
	assert.Equal(t, string(want), string(got), "the expansion table is stale; regenerate with -run TestEmitExpandConformance -update")
}
