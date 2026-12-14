//go:build unit

package quarry_test

import (
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
)

// noRowsConformancePath records the server's verdict on lists for no rows
// beside each list parameter; quarry/client's ListParams and the
// TypeScript client's list refuse what it refuses, as it refuses it.
const noRowsConformancePath = "testdata/no_rows_conformance.json"

// noRowsCase is a list request as a client's list parameters hold it (Go
// client.ListParams, TS ListOptions), its names without commas so the GET
// a client sends carries them as given, and the server's verdict on it:
// no error, or the refusal.
type noRowsCase struct {
	Name         string              `json:"name"`
	NoRows       bool                `json:"no_rows,omitempty"`
	PageSize     int                 `json:"page_size,omitempty"`
	Cursor       string              `json:"cursor,omitempty"`
	Sort         string              `json:"sort,omitempty"`
	Include      []string            `json:"include,omitempty"`
	Fields       []string            `json:"fields,omitempty"`
	Expand       []string            `json:"expand,omitempty"`
	ExpandFields map[string][]string `json:"expand_fields,omitempty"`
	Facets       []string            `json:"facets,omitempty"`
	IncludeTotal filter.Total        `json:"include_total,omitempty"`
	Error        *noRowsRefusal      `json:"error,omitempty"`
}

// noRowsRefusal is the Error a list is refused with: its code, message and
// the parameter it names.
type noRowsRefusal struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Parameter string `json:"parameter"`
}

// noRowsInputs are a list for no rows beside each parameter that shapes
// rows, alone and with others to show which the server names first, with
// nothing to answer, and with facets or a total alone, which it answers;
// and lists for rows beside them, which the rule leaves alone.
func noRowsInputs() []noRowsCase {
	cases := []noRowsCase{
		{Name: "no rows with facets", NoRows: true, Facets: []string{"status"}},
		{Name: "no rows with a total", NoRows: true, IncludeTotal: filter.TotalExact},
		{Name: "no rows with facets and an estimated total", NoRows: true, Facets: []string{"status"}, IncludeTotal: filter.TotalEstimated},
		{Name: "no rows with nothing to answer", NoRows: true},
		{Name: "no rows and a page size", NoRows: true, PageSize: 10, IncludeTotal: filter.TotalExact},
		{Name: "no rows and a cursor", NoRows: true, Cursor: "c1", IncludeTotal: filter.TotalExact},
		{Name: "no rows and a sort", NoRows: true, Sort: "name", Facets: []string{"status"}},
		{Name: "no rows and an include", NoRows: true, Include: []string{"parts"}, Facets: []string{"status"}},
		{Name: "no rows and a field mask", NoRows: true, Fields: []string{"id"}, IncludeTotal: filter.TotalExact},
		{Name: "no rows and an expansion", NoRows: true, Expand: []string{"parts"}, IncludeTotal: filter.TotalExact},
		{Name: "no rows and an expanded relation's mask alone", NoRows: true, ExpandFields: map[string][]string{"parts": {"id"}}, IncludeTotal: filter.TotalExact},
		{Name: "no rows, a cursor and a sort: the cursor first", NoRows: true, Cursor: "c1", Sort: "name", IncludeTotal: filter.TotalExact},
		{Name: "no rows, an include and a field mask: the include first", NoRows: true, Include: []string{"parts"}, Fields: []string{"id"}, Facets: []string{"status"}},
		{Name: "no rows beside every parameter that shapes rows: the page size first", NoRows: true, PageSize: 10, Cursor: "c1", Sort: "name", Include: []string{"parts"}, Fields: []string{"id"}, Expand: []string{"parts"}, IncludeTotal: filter.TotalExact},
		{Name: "no rows, a sort and nothing to answer: the sort first", NoRows: true, Sort: "name"},
		{Name: "rows with a page size, a sort, an include, a field mask, facets and a total", PageSize: 10, Sort: "name", Include: []string{"parts"}, Fields: []string{"id"}, Facets: []string{"status"}, IncludeTotal: filter.TotalExact},
		{Name: "a list naming nothing"},
	}
	return cases
}

// input is c as the server's ListInput holds it.
func (c noRowsCase) input() quarry.ListInput {
	in := quarry.ListInput{
		NoRows: c.NoRows, PageSize: c.PageSize, Cursor: c.Cursor, Sort: c.Sort,
		Include: c.Include, Fields: c.Fields, Expand: c.Expand, ExpandFields: c.ExpandFields,
		Facets: c.Facets, IncludeTotal: c.IncludeTotal,
	}
	return in
}

// query is the GET a client sends of c: each name list joined by commas,
// and page_size 0 for no rows. A list for no rows beside a page size has
// none, since the GET carries one page_size.
func (c noRowsCase) query() (url.Values, bool) {
	if c.NoRows && c.PageSize != 0 {
		return nil, false
	}
	q := url.Values{}
	set := func(name, value string) {
		if value != "" {
			q.Set(name, value)
		}
	}
	set(filter.ParamCursor, c.Cursor)
	set(filter.ParamSort, c.Sort)
	set(filter.ParamInclude, strings.Join(c.Include, ","))
	set(filter.ParamFields, strings.Join(c.Fields, ","))
	set(filter.ParamExpand, strings.Join(c.Expand, ","))
	for relation, fields := range c.ExpandFields {
		set(filter.ExpandFieldsParam(relation), strings.Join(fields, ","))
	}
	set(filter.ParamFacets, strings.Join(c.Facets, ","))
	set(filter.ParamIncludeTotal, string(c.IncludeTotal))
	if c.PageSize != 0 {
		q.Set(filter.ParamPageSize, strconv.Itoa(c.PageSize))
	}
	if c.NoRows {
		q.Set(filter.ParamPageSize, "0")
	}
	return q, true
}

// noRowsVerdict is the refusal err is, nil for none. A request is never
// refused with a server fault.
func noRowsVerdict(t *testing.T, name string, err error) *noRowsRefusal {
	t.Helper()
	if err == nil {
		return nil
	}
	pe, ok := errors.AsType[*core.Error](err)
	require.True(t, ok, "%s: refused with a server fault, not an Error: %v", name, err)
	parameter, _ := pe.Details[core.DetailParameter].(string)
	refusal := &noRowsRefusal{Code: pe.Code, Message: pe.Message, Parameter: parameter}
	return refusal
}

// The server refuses a list for no rows beside a parameter that shapes
// rows, naming the first in its order, and one asking for neither facets
// nor a total; ParseList refuses the GET a client sends of each as
// ParseListInput refuses the list. TestEmitNoRowsConformance records each
// verdict for the clients and requires the file to hold them.
func TestEmitNoRowsConformance(t *testing.T) {
	entities := confResources(t).entities
	var corpus struct {
		Cases []noRowsCase `json:"cases"`
	}
	for _, c := range noRowsInputs() {
		_, err := entities.ParseListInput(c.input())
		c.Error = noRowsVerdict(t, c.Name, err)
		q, sendable := c.query()
		if sendable {
			_, err = entities.ParseList(q)
			assert.Equal(t, c.Error, noRowsVerdict(t, c.Name, err), "%s: the GET a client sends", c.Name)
		}
		corpus.Cases = append(corpus.Cases, c)
	}
	got, err := json.MarshalIndent(corpus, "", "  ")
	require.NoError(t, err)
	got = append(got, '\n')
	if *updateRendered {
		require.NoError(t, os.WriteFile(noRowsConformancePath, got, 0o644))
	}
	want, err := os.ReadFile(noRowsConformancePath)
	require.NoError(t, err, "missing table; regenerate with -run TestEmitNoRowsConformance -update")
	assert.Equal(t, string(want), string(got), "the no-rows table is stale; regenerate with -run TestEmitNoRowsConformance -update")
}
