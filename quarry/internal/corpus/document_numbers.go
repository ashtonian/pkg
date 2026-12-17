//go:build integration

package corpus

import (
	"database/sql"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
	"github.com/ashtonian/pkg/quarry/patch"
)

// numberedDoc is a row of number_docs, whose documents hold their numbers
// in an any: at the top, in a map, in a list, and nested in either under a
// type that names the rest.
type numberedDoc struct {
	ID     string                      `json:"id"     db:"id"     quarry:"filter,sort"`
	Attrs  map[string]any              `json:"attrs"  db:"attrs"  quarry:"filter,patch" paths:"n:decimal:filter+sort"`
	List   []any                       `json:"list"   db:"list"   quarry:"patch"`
	Loose  any                         `json:"loose"  db:"loose"  quarry:"patch"`
	Nested map[string][]map[string]any `json:"nested" db:"nested" quarry:"patch"`
	Typed  numberedMembers             `json:"typed"  db:"typed"  quarry:"patch"`
}

// numberedMembers is a document whose type decides every member but one.
type numberedMembers struct {
	Count int64   `json:"count"`
	Ratio float64 `json:"ratio"`
	Extra any     `json:"extra"`
}

// numberedText is numberedDoc's row with each document as its text.
type numberedText struct {
	ID     string          `db:"id"`
	Attrs  json.RawMessage `db:"attrs"`
	List   json.RawMessage `db:"list"`
	Loose  json.RawMessage `db:"loose"`
	Nested json.RawMessage `db:"nested"`
	Typed  json.RawMessage `db:"typed"`
}

// The numbers the documents hold: an integer past 2^53, one past 64 bits
// and a decimal of more digits than a float64 tells apart.
const (
	wideInteger  = "9007199254740993"
	hugeInteger  = "123456789012345678901234567890"
	longDecimal  = "0.1234567890123456789"
	otherDecimal = "0.1234567890123456788"
)

// numberedBody is the create body of a row holding those numbers in every
// document.
const numberedBody = `{"id":"a",
	"attrs":{"n":` + longDecimal + `,"huge":` + hugeInteger + `,"deep":{"list":[` + wideInteger + `,{"n":` + longDecimal + `}]}},
	"list":[` + wideInteger + `,[` + longDecimal + `],{"n":` + hugeInteger + `}],
	"loose":` + wideInteger + `,
	"nested":{"k":[{"n":` + wideInteger + `,"s":"9"}]},
	"typed":{"count":` + wideInteger + `,"ratio":0.5,"extra":{"n":` + longDecimal + `}}}`

// numberedRow is the row numberedBody creates, as every read of it answers.
func numberedRow() numberedDoc {
	row := numberedDoc{
		ID: "a",
		Attrs: map[string]any{
			"n": json.Number(longDecimal), "huge": json.Number(hugeInteger),
			"deep": map[string]any{"list": []any{json.Number(wideInteger), map[string]any{"n": json.Number(longDecimal)}}},
		},
		List:   []any{json.Number(wideInteger), []any{json.Number(longDecimal)}, map[string]any{"n": json.Number(hugeInteger)}},
		Loose:  json.Number(wideInteger),
		Nested: map[string][]map[string]any{"k": {{"n": json.Number(wideInteger), "s": "9"}}},
		Typed:  numberedMembers{Count: 9007199254740993, Ratio: 0.5, Extra: map[string]any{"n": json.Number(longDecimal)}},
	}
	return row
}

// numberedDocs is the resource of number_docs, created on b, and a handle
// on its database.
func numberedDocs(t *testing.T, b sqlBackend) (*quarry.Resource[numberedDoc], *quarry.Provider, *sql.DB) {
	t.Helper()
	p, db := b.open(t)
	b.create(t, db, sqlTable{name: "number_docs", key: []string{"id"}, columns: []sqlColumn{
		column[string]("id").required(), column[map[string]any]("attrs"), column[[]any]("list"), column[any]("loose"),
		column[map[string][]map[string]any]("nested"), column[numberedMembers]("typed").required(),
	}})
	members := quarry.CustomizeSchemas(func(s quarry.Schemas) error {
		for path, document := range map[string]string{"/attrs/*": "attrs", "/typed/extra": "typed"} {
			err := s.Patch.AddPath(path, &patch.PathSchema{
				AllowedOps: []patch.PatchOp{patch.PatchOpAdd, patch.PatchOpReplace}, DataType: core.FieldTypeAny, SQLColumn: document,
			})
			if err != nil {
				return err
			}
		}
		return nil
	})
	r := quarry.MustNew[numberedDoc](p, "number_docs", members)
	return r, p, db
}

// createNumbered creates the row of body and returns what the create
// answers.
func createNumbered(t *testing.T, r *quarry.Resource[numberedDoc], body string) numberedDoc {
	t.Helper()
	req, err := r.ParseCreate([]byte(body))
	require.NoError(t, err)
	created, err := r.Create(t.Context(), []*quarry.CreateRequest{req}, quarry.Scope{})
	require.NoError(t, err)
	require.Len(t, created.Created, 1)
	row := created.Created[0]
	return row
}

// requireStored requires the one row of number_docs to hold want's
// documents, each number by its digits.
func requireStored(t *testing.T, p *quarry.Provider, want numberedDoc) {
	t.Helper()
	texts := quarry.MustNew[numberedText](p, "number_docs")
	read, err := texts.Get(t.Context(), nil, quarry.Key{want.ID}, quarry.Scope{})
	require.NoError(t, err)
	for column, stored := range map[string]struct {
		text json.RawMessage
		want any
	}{
		"attrs": {read.Item.Attrs, want.Attrs}, "list": {read.Item.List, want.List}, "loose": {read.Item.Loose, want.Loose},
		"nested": {read.Item.Nested, want.Nested}, "typed": {read.Item.Typed, want.Typed},
	} {
		encoded, err := json.Marshal(stored.want)
		require.NoError(t, err)
		assert.Equal(t, documentMembers(t, string(encoded)), documentMembers(t, string(stored.text)), "column %s", column)
	}
}

// A number in an untyped document is read with the digits it is stored
// with, as a json.Number, wherever the row is read: what a create answers,
// a get, a list, a projection of one, a statement of the application's own
// and a RowScanner over its rows. A member whose Go type is a number is
// that number. The row encodes the same digits.
func documentNumbersKeepTheirDigits(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		r, p, db := numberedDocs(t, b)
		ctx := t.Context()
		want := numberedRow()
		created := createNumbered(t, r, numberedBody)
		assert.Equal(t, want, created, "the row a create answers")
		requireStored(t, p, want)

		got, err := r.Get(ctx, nil, quarry.Key{"a"}, quarry.Scope{})
		require.NoError(t, err)
		assert.Equal(t, want, got.Item, "a get")
		encoded, err := json.Marshal(got)
		require.NoError(t, err)
		assert.Equal(t, documentMembers(t, numberedBody), documentMembers(t, string(encoded)), "a get's JSON")

		page := listPage(t, r, nil, quarry.Scope{})
		assert.Equal(t, []numberedDoc{want}, page.Items, "a list")

		type projectedDoc struct {
			ID    string         `json:"id"`
			Attrs map[string]any `json:"attrs"`
		}
		projected, err := r.Query().Into[projectedDoc]().Page(ctx, quarry.Scope{})
		require.NoError(t, err)
		assert.Equal(t, []projectedDoc{{ID: want.ID, Attrs: want.Attrs}}, projected.Items, "a projection")

		assert.Equal(t, []numberedDoc{want}, readRows(t, b, r, "number_docs"), "a statement of the application's own")

		scanner, err := r.RowScanner(quarry.ScanJSON("attrs", "list", "loose", "nested", "typed"))
		require.NoError(t, err)
		scanned, err := scanner.Scan(db.QueryRowContext(ctx, `SELECT `+quarrytest.JoinColumns(r.Columns())+` FROM "number_docs"`).Scan)
		require.NoError(t, err)
		assert.Equal(t, want, scanned, "a RowScanner")
	})
}

// A patch of an untyped document answers with the digits it stores: those
// it writes and those it leaves, as the update reads its row back and as
// the patch applies in Go alike.
func documentNumbersKeepTheirDigitsThroughAPatch(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		for _, tt := range []struct {
			name  string
			body  string
			apply func(*numberedDoc)
		}{
			{"a member added", `[{"op":"add","path":"/attrs/more","value":[` + otherDecimal + `,` + hugeInteger + `]}]`, func(d *numberedDoc) {
				d.Attrs["more"] = []any{json.Number(otherDecimal), json.Number(hugeInteger)}
			}},
			{"a document merged", `{"attrs":{"more":` + wideInteger + `,"deep":null}}`, func(d *numberedDoc) {
				d.Attrs["more"] = json.Number(wideInteger)
				delete(d.Attrs, "deep")
			}},
			{"documents replaced", `{"list":[` + hugeInteger + `],"loose":` + otherDecimal + `}`, func(d *numberedDoc) {
				d.List, d.Loose = []any{json.Number(hugeInteger)}, json.Number(otherDecimal)
			}},
			{"a typed document's member", `[{"op":"replace","path":"/typed/extra","value":` + hugeInteger + `}]`, func(d *numberedDoc) {
				d.Typed.Extra = json.Number(hugeInteger)
			}},
		} {
			t.Run(tt.name, func(t *testing.T) {
				r, p, _ := numberedDocs(t, b)
				before := createNumbered(t, r, numberedBody)
				want := numberedRow()
				tt.apply(&want)

				parse := r.ParseMergePatch
				if tt.body[0] == '[' {
					parse = r.ParsePatch
				}
				parsed, err := parse([]byte(tt.body))
				require.NoError(t, err)
				applied, err := r.ApplyValidatedPatch(parsed, before)
				require.NoError(t, err)
				assert.Equal(t, want, applied, "the patch applied in Go")
				updated, err := r.Update(t.Context(), parsed, quarry.ByID("a"), quarry.Scope{})
				require.NoError(t, err)
				assert.Equal(t, []numberedDoc{want}, updated.Changed, "the row the update answers")
				requireStored(t, p, want)
			})
		}
	})
}

// An application that reads a row, changes a member and writes the row
// back stores every other number as it was.
func documentNumbersSurviveAReadAndAWrite(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		r, p, _ := numberedDocs(t, b)
		ctx := t.Context()
		createNumbered(t, r, numberedBody)
		read, err := r.Get(ctx, nil, quarry.Key{"a"}, quarry.Scope{})
		require.NoError(t, err)

		changed := read.Item
		changed.Attrs["note"] = "seen"
		want := numberedRow()
		want.Attrs["note"] = "seen"
		replace, err := r.ServerReplace(changed)
		require.NoError(t, err)
		replaced, err := r.Replace(ctx, replace, quarry.Key{"a"}, quarry.Scope{})
		require.NoError(t, err)
		assert.Equal(t, []numberedDoc{want}, replaced.Changed)
		requireStored(t, p, want)
	})
}

// A walk of a list sorted by a member of an untyped document visits each
// row once: a page's cursor carries the member its last row holds, not the
// float64 nearest it, so two members one float64 rounds to one number keep
// their order across pages.
func documentNumbersResumeAWalk(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		r, _, _ := numberedDocs(t, b)
		ids := []string{"d", "c", "b", "a"}
		for i, n := range []string{"0.1", "0.10000000000000001", "0.10000000000000002", "0.2"} {
			createNumbered(t, r, `{"id":"`+ids[i]+`","attrs":{"n":`+n+`},"typed":{"count":0,"ratio":0,"extra":0}}`)
		}
		query := url.Values{filter.ParamSort: {"attrs.n"}, filter.ParamPageSize: {"1"}}
		var walked []string
		for range len(ids) + 1 {
			req, err := r.ParseList(query)
			require.NoError(t, err)
			page := listPage(t, r, req, quarry.Scope{})
			for _, item := range page.Items {
				walked = append(walked, item.ID)
			}
			if !page.PageInfo.HasNextPage {
				break
			}
			query.Set(filter.ParamCursor, string(page.PageInfo.EndCursor))
		}
		assert.Equal(t, ids, walked)
	})
}

// documentMembers is text, one JSON value, decoded with each number as it is
// written.
func documentMembers(t *testing.T, text string) any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var members any
	err := dec.Decode(&members)
	require.NoError(t, err, text)
	return members
}
