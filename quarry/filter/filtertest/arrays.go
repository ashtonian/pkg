package filtertest

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
)

// ArrayRecord is the scalar-array fixture, a row as a store holds it: a
// document whose members are arrays of strings, integers, decimals,
// timestamps and booleans, three array columns, and a JSON array of
// objects whose elements hold an array of strings. Its table is
// "array_records". The resource declares Labels as []string (ArraySchema);
// a stored array column may still hold NULL elements, as a PostgreSQL
// text[] can whatever the Go type is, so a row holds pointers. Weights is a
// float8[] whose JSON text writes each element past float64's precision
// (FloatsPastPrecision).
type ArrayRecord struct {
	ID      string              `json:"id"      db:"id"      quarry:"filter" filter_ops:"eq,in"`
	Doc     json.RawMessage     `json:"doc"     db:"doc"     quarry:"filter" paths:"tags:[]string:filter+facet;counts:[]int;prices:[]decimal;seen:[]timestamp;flags:[]bool:facet"`
	Labels  []*string           `json:"labels"  db:"labels"  quarry:"filter,facet"`
	Scores  []int64             `json:"scores"  db:"scores"  quarry:"filter,facet"`
	Weights FloatsPastPrecision `json:"weights" db:"weights" quarry:"filter"`
	Lines   json.RawMessage     `json:"lines"   db:"lines"   quarry:"filter" elements:"sku:string;tags:[]string"`
}

// arrayResource is the resource ArrayRecords are rows of, as it declares
// them: ArrayRecord with Labels an array of strings and Weights of
// float64s. Every other field and every tag is ArrayRecord's.
type arrayResource struct {
	ID      string          `json:"id"      db:"id"      quarry:"filter" filter_ops:"eq,in"`
	Doc     json.RawMessage `json:"doc"     db:"doc"     quarry:"filter" paths:"tags:[]string:filter+facet;counts:[]int;prices:[]decimal;seen:[]timestamp;flags:[]bool:facet"`
	Labels  []string        `json:"labels"  db:"labels"  quarry:"filter,facet"`
	Scores  []int64         `json:"scores"  db:"scores"  quarry:"filter,facet"`
	Weights []float64       `json:"weights" db:"weights" quarry:"filter"`
	Lines   json.RawMessage `json:"lines"   db:"lines"   quarry:"filter" elements:"sku:string;tags:[]string"`
}

// FloatsPastPrecision is a float8[] column's elements whose JSON text
// writes each with digits past float64's precision — 1 as
// 1.0000000000000000001 — as a writer other than quarry may: a backend
// holding the array as that text (SQLite, or a Go store through
// filter.DecodeArray) reads each element as the float64 nearest it, as
// PostgreSQL reads the float8, never as the decimal the text spells, so
// `$contains [1]` holds.
type FloatsPastPrecision []float64

// MarshalJSON writes each element's shortest text with the digits
// pastPrecision appends.
func (f FloatsPastPrecision) MarshalJSON() ([]byte, error) {
	if f == nil {
		data := []byte("null")
		return data, nil
	}
	const pastPrecision = "0000000000000000001"
	out := []byte{'['}
	for i, x := range f {
		if i > 0 {
			out = append(out, ',')
		}
		text := strconv.FormatFloat(x, 'f', -1, 64)
		if !strings.Contains(text, ".") {
			text += "."
		}
		out = append(out, text+pastPrecision...)
	}
	out = append(out, ']')
	return out, nil
}

// ArrayRecords is the fixture data. An array member's value is its
// elements of its type, so these members hold none: c's empty arrays, d's
// JSON null and string, e's string and object, f's and j's NULL
// documents, h's absent counts, and i's [null]. g's elements are of mixed kinds: its tags
// hold one string ("A"), its counts 7.0 and 5.5, its prices 1e3 as a number
// (a string in exponent notation is no decimal). b's tags repeat an
// element. The array columns are NULL in d and j and empty in c and f. A line's
// tags follow the same rules: e's are a string, h's second line is no
// object, i's tags are empty, f's lines are no array and d's are NULL. j
// holds only lines, all scalars, so no line has members; one is a string
// holding the JSON text of a line with sku x and tag a, which only a reader
// decoding the string would see. k's labels hold a NULL element, which no
// backend reads as an element: it holds only x, and nothing else of k is
// set. Only a, b and c hold weights, c's empty.
func ArrayRecords() []ArrayRecord {
	arrayRecords := []ArrayRecord{
		{ID: "a", Doc: json.RawMessage(`{"tags":["a","b"],"counts":[1,20],"prices":[9.5,"10.50"],"seen":["2026-01-02T03:04:05Z","2026-01-02T03:04:05.5+00:00"],"flags":[true]}`),
			Labels: []*string{new("x"), new("y")}, Scores: []int64{1, 20}, Weights: FloatsPastPrecision{1, 2.5}, Lines: json.RawMessage(`[{"sku":"x","tags":["a","b"]},{"sku":"y","tags":["c"]}]`)},
		{ID: "b", Doc: json.RawMessage(`{"tags":["b","b","c"],"counts":[7],"prices":["9.50"],"seen":["2026-01-01T00:00:00.000000001Z"],"flags":[false,true]}`),
			Labels: []*string{new("y")}, Scores: []int64{7}, Weights: FloatsPastPrecision{2.5}, Lines: json.RawMessage(`[{"sku":"x","tags":["c"]}]`)},
		{ID: "c", Doc: json.RawMessage(`{"tags":[],"counts":[],"prices":[],"seen":[],"flags":[]}`), Labels: []*string{}, Scores: []int64{}, Weights: FloatsPastPrecision{}, Lines: json.RawMessage(`[]`)},
		{ID: "d", Doc: json.RawMessage(`{"tags":null,"counts":"7"}`)},
		{ID: "e", Doc: json.RawMessage(`{"tags":"a","counts":{"x":1}}`), Labels: []*string{new("a")}, Scores: []int64{3}, Lines: json.RawMessage(`[{"sku":"x","tags":"a"}]`)},
		{ID: "f", Labels: []*string{}, Scores: []int64{}, Lines: json.RawMessage(`{"sku":"x","tags":["a"]}`)},
		{ID: "g", Doc: json.RawMessage(`{"tags":[1,null,"A",{"x":"a"},["a"]],"counts":[7.0,"7",5.5],"prices":[1e3,"1e3",true]}`), Labels: []*string{new("z"), new("x")}, Scores: []int64{9},
			Lines: json.RawMessage(`[{"sku":"y","tags":[1,"a"]}]`)},
		{ID: "h", Doc: json.RawMessage(`{"tags":["a"]}`), Labels: []*string{new("a"), new("a")}, Scores: []int64{5, 9}, Lines: json.RawMessage(`[{"tags":["a"]},"x"]`)},
		{ID: "i", Doc: json.RawMessage(`{"tags":[null],"flags":["true"]}`), Labels: []*string{new("z")}, Scores: []int64{100}, Lines: json.RawMessage(`[{"sku":"x","tags":[]}]`)},
		{ID: "j", Lines: json.RawMessage(`["x","{\"sku\":\"x\",\"tags\":[\"a\"]}",7,true,null]`)},
		{ID: "k", Labels: []*string{nil, new("x")}},
	}
	return arrayRecords
}

// ArrayFacets are the buckets array facets count over ArrayRecords: each
// row once per distinct element of the array's type.
var ArrayFacets = map[string]map[string]int64{
	"doc.tags":  {"a": 2, "b": 2, "c": 1, "A": 1},
	"doc.flags": {"true": 2, "false": 1},
	"labels":    {"x": 3, "y": 2, "a": 2, "z": 2},
	"scores":    {"1": 1, "3": 1, "5": 1, "7": 1, "9": 2, "20": 1, "100": 1},
}

// ArrayFacetOrders are ArrayFacets' numeric terms facets cut through a
// tie, which by text would keep 100 before 3.
var ArrayFacetOrders = map[string]FacetOrder{
	"scores": {Limit: 3, Keys: []string{"9", "1", "3"}},
}

// arrayCase is a filter on ArrayRecords, the rows it selects and the rows
// on which it is Unknown; its negation selects the rest.
type arrayCase struct {
	name, filter, want, unknown string
}

var arrayCases = []arrayCase{
	{"path some eq", `{"doc.tags":{"$some":{"$eq":"a"}}}`, "ah", ""},
	{"path some in", `{"doc.tags":{"$some":{"$in":["a","c"]}}}`, "abh", ""},
	{"path some in none", `{"doc.tags":{"$some":{"$in":[]}}}`, "", ""},
	{"path some like", `{"doc.tags":{"$some":{"$like":"b%"}}}`, "ab", ""},
	{"path some ilike", `{"doc.tags":{"$some":{"$ilike":"a"}}}`, "agh", ""},
	{"path some ne", `{"doc.tags":{"$some":{"$ne":"a"}}}`, "abg", ""},
	{"path some nin", `{"doc.tags":{"$some":{"$nin":["a","b"]}}}`, "bg", ""},
	{"path elements equal under $or", `{"doc.tags":{"$some":{"$or":[{"$eq":"a"},{"$in":["c","z"]}]}}}`, "abh", ""},
	{"path none eq", `{"doc.tags":{"$none":{"$eq":"a"}}}`, "bcdefgijk", ""},
	{"path some any element", `{"doc.tags":{"$some":{}}}`, "abgh", ""},
	{"path none any element", `{"doc.tags":{"$none":{}}}`, "cdefijk", ""},
	{"path every element equal, elements of other kinds none", `{"doc.tags":{"$every":{"$eq":"a"}}}`, "cdefhijk", ""},
	{"path contains", `{"doc.tags":{"$contains":["a","b"]}}`, "a", "cdefijk"},
	{"path contains a repeated element", `{"doc.tags":{"$contains":["b"]}}`, "ab", "cdefijk"},
	{"path contains nothing", `{"doc.tags":{"$contains":[]}}`, "abgh", "cdefijk"},
	{"path null", `{"doc.tags":{"$null":true}}`, "cdefijk", ""},
	{"path not null", `{"doc.tags":{"$not_null":true}}`, "abgh", ""},
	{"path one element in a range", `{"doc.counts":{"$some":{"$gte":5,"$lt":10}}}`, "bg", ""},
	{"path elements on either side", `{"doc.counts":{"$some":{"$or":[{"$lt":2},{"$gt":15}]}}}`, "a", ""},
	{"path an element unequal", `{"doc.counts":{"$some":{"$not":{"$eq":7}}}}`, "ag", ""},
	{"path an element in a range and a set", `{"doc.counts":{"$some":{"$and":[{"$gte":1},{"$in":[1,7]}]}}}`, "abg", ""},
	{"path contains a number", `{"doc.counts":{"$contains":[7]}}`, "bg", "cdefhijk"},
	{"path decimal some eq", `{"doc.prices":{"$some":{"$eq":"10.5"}}}`, "a", ""},
	{"path decimal some gt", `{"doc.prices":{"$some":{"$gt":9.5}}}`, "ag", ""},
	{"path decimal some in", `{"doc.prices":{"$some":{"$in":["9.5",1000]}}}`, "abg", ""},
	{"path decimal contains", `{"doc.prices":{"$contains":["9.5","10.5"]}}`, "a", "cdefhijk"},
	{"path timestamp some gte", `{"doc.seen":{"$some":{"$gte":"2026-01-02T03:04:05Z"}}}`, "a", ""},
	{"path bool some eq", `{"doc.flags":{"$some":{"$eq":false}}}`, "b", ""},
	{"path bool none eq", `{"doc.flags":{"$none":{"$eq":true}}}`, "cdefghijk", ""},
	{"path bool contains", `{"doc.flags":{"$contains":[true]}}`, "ab", "cdefghijk"},

	{"column some eq", `{"labels":{"$some":{"$eq":"y"}}}`, "ab", ""},
	{"column some in", `{"labels":{"$some":{"$in":["a","z"]}}}`, "eghi", ""},
	{"column some like", `{"labels":{"$some":{"$like":"%"}}}`, "abeghik", ""},
	{"column some element unequal, a NULL element none", `{"labels":{"$some":{"$ne":"x"}}}`, "abeghi", ""},
	{"column none any element", `{"labels":{"$none":{}}}`, "cdfj", ""},
	{"column every element equal, a NULL element none", `{"labels":{"$every":{"$eq":"x"}}}`, "cdfjk", ""},
	{"column contains", `{"labels":{"$contains":["a"]}}`, "eh", "dj"},
	{"column one element in a range", `{"scores":{"$some":{"$gte":5,"$lt":10}}}`, "bgh", ""},
	{"column elements on either side", `{"scores":{"$some":{"$or":[{"$eq":1},{"$eq":9}]}}}`, "agh", ""},
	{"column every element in a range", `{"scores":{"$every":{"$gte":5,"$lt":10}}}`, "bcdfghjk", ""},
	{"column null", `{"labels":{"$null":true}}`, "dj", ""},
	{"column contains a float written past its precision", `{"weights":{"$contains":[1]}}`, "a", "defghijk"},
	{"column contains floats", `{"weights":{"$contains":[2.5,1]}}`, "a", "defghijk"},
	{"column some float element equal", `{"weights":{"$some":{"$eq":1}}}`, "a", ""},
	{"column some float element above", `{"weights":{"$some":{"$gt":1}}}`, "ab", ""},

	{"a line's sku", `{"lines":{"$some":{"sku":"x"}}}`, "abei", ""},
	{"a line's tag", `{"lines":{"$some":{"tags":{"$some":{"$eq":"a"}}}}}`, "agh", ""},
	{"one line's sku and tag", `{"lines":{"$some":{"sku":"x","tags":{"$some":{"$eq":"a"}}}}}`, "a", ""},
	{"a line without tags", `{"lines":{"$some":{"tags":{"$none":{}}}}}`, "ehij", ""},
	{"no line's tags contain", `{"lines":{"$none":{"tags":{"$contains":["a"]}}}}`, "bcdefijk", ""},
	// h's lines and j's hold elements without a sku, on which the filter is
	// unknown: each fails $every, and none is a row $none counts.
	{"every line's sku", `{"lines":{"$every":{"sku":"x"}}}`, "bcdefik", ""},
	{"no line the negation holds for", `{"lines":{"$none":{"$not":{"sku":"x"}}}}`, "bcdefhijk", ""},
	{"every line has a tag", `{"lines":{"$every":{"tags":{"$some":{"$eq":"a"}}}}}`, "cdfgk", ""},
}

// arrayIDs are ArrayRecords' ids.
const arrayIDs = "abcdefghijk"

// containsList is a `$contains` list on ArrayRecords: values whose holders
// are want, and a value outside them, which leaves absentWant.
type containsList struct {
	field            string
	held             []any
	absent           any
	want, absentWant string
	unknown          string
}

var containsLists = []containsList{
	{field: "doc.tags", held: []any{"a", "b"}, absent: "zz", want: "a", unknown: "cdefijk"},
	{field: "doc.counts", held: []any{int64(7)}, absent: int64(123456), want: "bg", unknown: "cdefhijk"},
	{field: "doc.prices", held: []any{"9.5", "10.5"}, absent: "0.125", want: "a", unknown: "cdefhijk"},
	{field: "doc.seen", held: []any{"2026-01-02T03:04:05Z"}, absent: "2000-01-01T00:00:00Z", want: "a", unknown: "cdefghijk"},
	{field: "doc.flags", held: []any{true}, absent: false, want: "ab", absentWant: "b", unknown: "cdefghijk"},
	{field: "labels", held: []any{"a"}, absent: "zz", want: "eh", unknown: "dj"},
	{field: "scores", held: []any{int64(9)}, absent: int64(123456), want: "gh", unknown: "djk"},
}

// largeContainsCases are `$contains` of lists of each SetSizes size above
// one, past SQLite's expression depth and PostgreSQL's parameter limit: the
// held values repeated to the list's size, and that list with its last
// value replaced by the absent one.
func largeContainsCases() []arrayCase {
	var out []arrayCase
	for _, l := range containsLists {
		for _, size := range SetSizes {
			if size < 2 {
				continue
			}
			list := make([]any, size)
			for i := range list {
				list[i] = l.held[i%len(l.held)]
			}
			out = append(out, arrayCase{fmt.Sprintf("%s contains %d held values", l.field, size), containsFilter(l.field, list), l.want, l.unknown})
			list[size-1] = l.absent
			out = append(out, arrayCase{fmt.Sprintf("%s contains %d values, one absent", l.field, size), containsFilter(l.field, list), l.absentWant, l.unknown})
		}
	}
	return out
}

func containsFilter(field string, list []any) string {
	body, err := json.Marshal(map[string]any{field: map[string]any{"$contains": list}})
	if err != nil {
		panic(fmt.Sprintf("filtertest: marshal %s $contains list: %v", field, err)) // fixture values always encode
	}
	s := string(body)
	return s
}

// ArrayCases are filters on ArrayRecords' array members and columns, each
// also under $not: `$some` and `$none` are never Unknown, `$contains` is on
// a NULL array. Parse them under SetConfig: some `$contains` lists hold
// 100,000 values.
func ArrayCases() []Case {
	cases := append(slices.Clone(arrayCases), largeContainsCases()...)
	refused := arrayCodedErrors()
	out := make([]Case, 0, 2*len(cases)+len(refused))
	for _, c := range cases {
		var negated strings.Builder
		for _, id := range arrayIDs {
			if !strings.ContainsRune(c.want, id) && !strings.ContainsRune(c.unknown, id) {
				negated.WriteRune(id)
			}
		}
		out = append(out,
			Case{Name: c.name, Filter: c.filter, Want: ids(c.want)},
			Case{Name: c.name + " under $not", Filter: `{"$not":` + c.filter + `}`, Want: ids(negated.String())})
	}
	out = append(out, refused...)
	return out
}

// arrayCodedErrors are element conditions the parser refuses.
func arrayCodedErrors() []Case {
	cases := []Case{
		{Name: "an element condition that is no object", Filter: `{"doc.tags":{"$some":"a"}}`, ParseErr: filter.ECodeInvalidJSON.String()},
		{Name: "an element's NULL test", Filter: `{"doc.tags":{"$some":{"$null":true}}}`, ParseErr: filter.ECodeInvalidOperator.String()},
		{Name: "an operator of another type", Filter: `{"doc.counts":{"$some":{"$like":"1%"}}}`, ParseErr: filter.ECodeInvalidOperator.String()},
		{Name: "a member of an element", Filter: `{"doc.tags":{"$some":{"x":"a"}}}`, ParseErr: filter.ECodeInvalidOperator.String()},
		{Name: "a value of another type", Filter: `{"doc.counts":{"$some":{"$eq":"seven"}}}`, ParseErr: filter.ECodeValueTypeMismatch.String()},
		{Name: "an empty $or", Filter: `{"doc.tags":{"$some":{"$or":[]}}}`, ParseErr: filter.ECodeInvalidJSON.String()},
		{Name: "an empty $not", Filter: `{"doc.tags":{"$some":{"$not":{}}}}`, ParseErr: filter.ECodeInvalidJSON.String()},
		{Name: "an element condition on a scalar", Filter: `{"id":{"$some":{"$eq":"a"}}}`, ParseErr: filter.ECodeInvalidOperator.String()},
	}
	return cases
}

// ArraySchema returns the filter schema of the resource ArrayRecords are
// rows of: Labels declared []string, its table "array_records".
func ArraySchema() (*filter.ResourceSchema, error) {
	arraySchema, err := filter.GenerateFilterSchema[arrayResource](core.NewSchemaGenerator(core.WithSQLTableName("array_records")))
	return arraySchema, err
}

// RunArrays evaluates every ArrayCases case on backend, which evaluates
// against ArrayRecords.
func RunArrays(t *testing.T, schema *filter.ResourceSchema, backend Backend) {
	cfg := SetConfig()
	cfg.MaxCost = 100 // an element predicate on a line's tags nests two
	run(t, filter.NewFilterParser(schema, cfg), ArrayCases(), backend)
}
