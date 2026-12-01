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
	"github.com/ashtonian/pkg/quarry/internal/jsonmask"
)

// WideRow is a row of wide_rows, wider than the field masks a list reads it
// under: a name and a rank beside twelve 200-byte texts and a document of
// sixteen members, about 3 KiB a row, as an entity of a real catalog is.
// The benchmarks of a list under a field mask read it on each provider.
type WideRow struct {
	ID    string            `json:"id"    db:"id"    quarry:"filter,sort"`
	Name  string            `json:"name"  db:"name"  quarry:"filter,sort"`
	Rank  int64             `json:"rank"  db:"rank"  quarry:"filter,sort"`
	T01   string            `json:"t01"   db:"t01"`
	T02   string            `json:"t02"   db:"t02"`
	T03   string            `json:"t03"   db:"t03"`
	T04   string            `json:"t04"   db:"t04"`
	T05   string            `json:"t05"   db:"t05"`
	T06   string            `json:"t06"   db:"t06"`
	T07   string            `json:"t07"   db:"t07"`
	T08   string            `json:"t08"   db:"t08"`
	T09   string            `json:"t09"   db:"t09"`
	T10   string            `json:"t10"   db:"t10"`
	T11   string            `json:"t11"   db:"t11"`
	T12   string            `json:"t12"   db:"t12"`
	Attrs map[string]string `json:"attrs" db:"attrs"`
}

// wideTexts is the number of WideRow's text columns.
const wideTexts = 12

// WideTable is wide_rows' CREATE TABLE, its document column of type
// documentType (TEXT on SQLite, JSONB on PostgreSQL).
func WideTable(documentType string) string {
	columns := []string{"id TEXT PRIMARY KEY", "name TEXT NOT NULL", "rank BIGINT NOT NULL"}
	for i := range wideTexts {
		columns = append(columns, fmt.Sprintf("t%02d TEXT NOT NULL", i+1))
	}
	columns = append(columns, "attrs "+documentType+" NOT NULL")
	wideTable := "CREATE TABLE wide_rows (" + strings.Join(columns, ", ") + ")"
	return wideTable
}

// WideInsert is the INSERT of one wide_rows row, its parameters written by
// placeholder (1-based), with WideValues' arguments.
func WideInsert(placeholder func(n int) string) string {
	params := make([]string, 3+wideTexts+1)
	for i := range params {
		params[i] = placeholder(i + 1)
	}
	wideInsert := "INSERT INTO wide_rows VALUES (" + strings.Join(params, ", ") + ")"
	return wideInsert
}

// WideValues are row i's values in wide_rows' column order, its document
// as JSON text. Rows rank in the reverse of their ids' order.
func WideValues(tb testing.TB, i int) []any {
	tb.Helper()
	text := strings.Repeat(strconv.Itoa(i%10), 200)
	values := []any{fmt.Sprintf("w%05d", i), "row " + strconv.Itoa(i), int64(1_000_000 - i)}
	for range wideTexts {
		values = append(values, text)
	}
	attrs := make(map[string]string, 16)
	for k := range 16 {
		attrs[fmt.Sprintf("key%02d", k)] = fmt.Sprintf("value %d of row %d", k, i)
	}
	doc, err := json.Marshal(attrs)
	if err != nil {
		tb.Fatal(err)
	}
	values = append(values, string(doc))
	return values
}

// BenchWideLists benchmarks lists of r, a resource over wide_rows holding at
// least wideBenchPage rows: a page sorted by rank, read whole and under a
// mask of two of its sixteen fields, through List and through ListPartial,
// alone and encoded as a handler writes the page (List's page masked as
// a Partial item encodes, jsonmask.MaskPage). List reads every column under a mask too;
// ListPartial reads the mask's and the page's own.
func BenchWideLists(b *testing.B, r *quarry.Resource[WideRow]) {
	b.Helper()
	ctx := b.Context()
	whole := wideRequest(b, r, "")
	masked := wideRequest(b, r, "id,name")
	type read func() (any, error)
	list := func(req *quarry.ListRequest) read {
		fn := func() (any, error) {
			page, err := r.List(ctx, req, quarry.Scope{})
			failed := err != nil || len(req.Fields()) == 0
			if failed {
				return page, err
			}
			maskPage, err := jsonmask.MaskPage(page, req.FieldMembers())
			return maskPage, err
		}
		return fn
	}
	partial := func(req *quarry.ListRequest) read {
		partial := func() (any, error) {
			partial, err := r.ListPartial(ctx, req, quarry.Scope{})
			return partial, err
		}
		return partial
	}
	for _, bb := range []struct {
		name string
		read read
	}{
		{"List", list(whole)},
		{"List with fields", list(masked)},
		{"ListPartial", partial(whole)},
		{"ListPartial with fields", partial(masked)},
	} {
		b.Run(bb.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				page, err := bb.read()
				if err != nil {
					b.Fatal(err)
				}
				_, err = json.Marshal(page)
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// wideBenchPage is the page size BenchWideLists reads.
const wideBenchPage = 100

func wideRequest(b *testing.B, r *quarry.Resource[WideRow], fields string) *quarry.ListRequest {
	b.Helper()
	q := url.Values{filter.ParamSort: {"rank"}, filter.ParamPageSize: {strconv.Itoa(wideBenchPage)}}
	if fields != "" {
		q.Set(filter.ParamFields, fields)
	}
	req, err := r.ParseList(q)
	if err != nil {
		b.Fatal(err)
	}
	return req
}
