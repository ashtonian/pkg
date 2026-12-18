//go:build integration

package corpus

import (
	"database/sql"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/patch"
)

// The cases holding a column that is a list of structs, which the database
// holds as a JSON array, to its element counts, minitems and maxitems, as
// an array column is held to them.

// ccRow's lines are one or two structs. A JSON Patch may append to them and
// reach each line (ccLinePaths); note is a column their writes leave.
type ccRow struct {
	ID    string   `json:"id"    db:"id"    quarry:"filter"`
	Lines []ccLine `json:"lines" db:"lines" quarry:"patch" patch_ops:"replace,add,array_append" minitems:"1" maxitems:"2"`
	Note  *string  `json:"note"  db:"note"  quarry:"patch"`
}

type ccLine struct {
	SKU string `json:"sku"`
}

// ccSeed is the lines row a holds before each write.
const ccSeed = `[{"sku":"s"}]`

// ccLinePaths makes each of ccRow's lines patchable by JSON Patch, as an
// application declares a document's members.
func ccLinePaths() quarry.Option {
	option := quarry.CustomizeSchemas(func(s quarry.Schemas) error {
		ops := []patch.PatchOp{patch.PatchOpAdd, patch.PatchOpReplace, patch.PatchOpRemove}
		err := s.Patch.AddPath("/lines/**", &patch.PathSchema{AllowedOps: ops, DataType: core.FieldTypeAny, SQLColumn: "lines"})
		return err
	})
	return option
}

// ccFixture is cc_rows over a backend and the resource over it.
type ccFixture struct {
	b  sqlBackend
	db *sql.DB
	r  *quarry.Resource[ccRow]
}

func ccTable() sqlTable {
	table := sqlTable{name: "cc_rows", key: []string{"id"}, columns: []sqlColumn{
		column[string]("id").required(), column[[]ccLine]("lines"), column[*string]("note"),
	}}
	return table
}

func newCCFixture(t *testing.T, b sqlBackend) ccFixture {
	t.Helper()
	provider, db := b.open(t)
	b.create(t, db, ccTable())
	r, err := quarry.New[ccRow](provider, "cc_rows", quarry.ClientKeys(), ccLinePaths())
	require.NoError(t, err)
	f := ccFixture{b: b, db: db, r: r}
	return f
}

// seed empties cc_rows, then stores row a holding ccSeed and ruleNote.
func (f ccFixture) seed(t *testing.T) {
	t.Helper()
	table := f.b.dialect.QuoteIdent("cc_rows")
	_, err := f.db.ExecContext(t.Context(), "DELETE FROM "+table)
	require.NoError(t, err)
	values := f.b.dialect.Placeholder(1) + ", " + f.b.placeholder(2, ccTable().columns[1]) + ", " + f.b.dialect.Placeholder(3)
	_, err = f.db.ExecContext(t.Context(), "INSERT INTO "+table+" (id, lines, note) VALUES ("+values+")", "a", ccSeed, ruleNote)
	require.NoError(t, err)
}

// stored is every row cc_rows holds, as a read answers them, by id.
func (f ccFixture) stored(t *testing.T) map[string]string {
	t.Helper()
	page, err := f.r.List(t.Context(), nil, quarry.Scope{})
	require.NoError(t, err)
	rows := make(map[string]string, len(page.Items))
	for _, row := range page.Items {
		encoded, err := json.Marshal(row)
		require.NoError(t, err)
		rows[row.ID] = string(encoded)
	}
	return rows
}

// lines is what a read answers of row id's lines.
func (f ccFixture) lines(t *testing.T, id string) string {
	t.Helper()
	row, err := f.r.Get(t.Context(), nil, quarry.Key{id}, quarry.Scope{})
	require.NoError(t, err)
	encoded, err := json.Marshal(row.Item.Lines)
	require.NoError(t, err)
	lines := string(encoded)
	return lines
}

// row is the row a server's code decodes from body.
func (f ccFixture) row(t *testing.T, body string) ccRow {
	t.Helper()
	var row ccRow
	require.NoError(t, json.Unmarshal([]byte(body), &row))
	return row
}

// members is body as a server's code decodes it into members, its numbers
// kept as written.
func (f ccFixture) members(t *testing.T, body string) map[string]any {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(body))
	decoder.UseNumber()
	var members map[string]any
	require.NoError(t, decoder.Decode(&members))
	return members
}

// update updates row a with the patch parse gives, or returns its refusal.
func (f ccFixture) update(t *testing.T, parsed *patch.ParsedPatch, err error) error {
	if err != nil {
		return err
	}
	_, err = f.r.Update(t.Context(), parsed, quarry.ByID("a"), quarry.Scope{})
	return err
}

// ccWrite is a write that sets the lines of row id whole: a create of row
// b, or a write over the seeded row a.
type ccWrite struct {
	name, id string
	write    func(t *testing.T, f ccFixture, lines string) error
}

// ccWrites are the writes that set a row's lines whole: the creates of row
// b, from a body, a batch, the Go client's body, the server's members and
// Go value, and an upsert's insert; and over row a, the replace and
// ServerReplace, the upserts from a body and a Go value, a merge patch and
// ServerMergePatchMap, and a JSON Patch replace and add of the column.
func ccWrites() []ccWrite {
	created := func(t *testing.T, f ccFixture, body []byte, opts ...quarry.CreateOption) error {
		req, err := f.r.ParseCreate(body)
		if err != nil {
			return err
		}
		_, err = f.r.Create(t.Context(), []*quarry.CreateRequest{req}, quarry.Scope{}, opts...)
		return err
	}
	server := func(t *testing.T, f ccFixture, req *quarry.CreateRequest, err error, opts ...quarry.CreateOption) error {
		if err != nil {
			return err
		}
		_, err = f.r.Create(t.Context(), []*quarry.CreateRequest{req}, quarry.Scope{}, opts...)
		return err
	}
	upsert := quarry.OnConflict(quarry.KeyConflict, quarry.MergeExisting())
	jsonPatch := func(op string) func(t *testing.T, f ccFixture, lines string) error {
		write := func(t *testing.T, f ccFixture, lines string) error {
			parsed, err := f.r.ParsePatch([]byte(`[{"op":"` + op + `","path":"/lines","value":` + lines + `}]`))
			err = f.update(t, parsed, err)
			return err
		}
		return write
	}
	writes := []ccWrite{
		{name: "create", id: "b", write: func(t *testing.T, f ccFixture, lines string) error {
			err := created(t, f, []byte(`{"id":"b","lines":`+lines+`}`))
			return err
		}},
		{name: "batch create", id: "b", write: func(t *testing.T, f ccFixture, lines string) error {
			reqs, err := f.r.ParseCreateBatch([]byte(`[{"id":"b","lines":` + lines + `}]`))
			if err != nil {
				return err
			}
			_, err = f.r.Create(t.Context(), reqs, quarry.Scope{})
			return err
		}},
		{name: "Go client create", id: "b", write: func(t *testing.T, f ccFixture, lines string) error {
			// quarryclient's Create sends json.Marshal of its body.
			body, err := json.Marshal(f.row(t, `{"id":"b","lines":`+lines+`}`))
			require.NoError(t, err)
			err = created(t, f, body)
			return err
		}},
		{name: "ServerCreateMap", id: "b", write: func(t *testing.T, f ccFixture, lines string) error {
			req, err := f.r.ServerCreateMap(f.members(t, `{"id":"b","lines":`+lines+`}`))
			err = server(t, f, req, err)
			return err
		}},
		{name: "ServerCreate", id: "b", write: func(t *testing.T, f ccFixture, lines string) error {
			req, err := f.r.ServerCreate(f.row(t, `{"id":"b","lines":`+lines+`}`))
			err = server(t, f, req, err)
			return err
		}},
		{name: "upsert insert", id: "b", write: func(t *testing.T, f ccFixture, lines string) error {
			err := created(t, f, []byte(`{"id":"b","lines":`+lines+`}`), upsert)
			return err
		}},
		{name: "replace", id: "a", write: func(t *testing.T, f ccFixture, lines string) error {
			req, err := f.r.ParseReplace([]byte(`{"lines":` + lines + `}`))
			if err != nil {
				return err
			}
			_, err = f.r.Replace(t.Context(), req, quarry.Key{"a"}, quarry.Scope{})
			return err
		}},
		{name: "ServerReplace", id: "a", write: func(t *testing.T, f ccFixture, lines string) error {
			req, err := f.r.ServerReplace(f.row(t, `{"id":"a","lines":`+lines+`}`))
			if err != nil {
				return err
			}
			_, err = f.r.Replace(t.Context(), req, quarry.Key{"a"}, quarry.Scope{})
			return err
		}},
		{name: "body upsert", id: "a", write: func(t *testing.T, f ccFixture, lines string) error {
			err := created(t, f, []byte(`{"id":"a","lines":`+lines+`}`), upsert)
			return err
		}},
		{name: "ServerCreate upsert", id: "a", write: func(t *testing.T, f ccFixture, lines string) error {
			row := f.row(t, `{"id":"a","lines":`+lines+`}`)
			row.Note = new(ruleNote)
			req, err := f.r.ServerCreate(row)
			err = server(t, f, req, err, upsert)
			return err
		}},
		{name: "merge patch", id: "a", write: func(t *testing.T, f ccFixture, lines string) error {
			parsed, err := f.r.ParseMergePatch([]byte(`{"lines":` + lines + `}`))
			err = f.update(t, parsed, err)
			return err
		}},
		{name: "ServerMergePatchMap", id: "a", write: func(t *testing.T, f ccFixture, lines string) error {
			parsed, err := f.r.ServerMergePatchMap(map[string]any{"lines": f.row(t, `{"lines":`+lines+`}`).Lines})
			err = f.update(t, parsed, err)
			return err
		}},
		{name: "JSON Patch replace", id: "a", write: jsonPatch("replace")},
		{name: "JSON Patch add", id: "a", write: jsonPatch("add")},
	}
	return writes
}

// columnRulesCountAListOfStructs holds a column that is a list of structs to
// its minitems and maxitems on every write that sets it whole, as an array
// column is held: a create, a replace, an upsert, a merge patch and a JSON
// Patch replace or add of the column, from a body or a Go value. Fewer or
// more lines, or a null, which would empty the list, are E2077 at the
// column's path, a constraint error of the count, and nothing is written;
// under WithPatchFindings a patch's are findings of the count. A JSON Patch
// changes the number of lines no other way: the column offers no remove,
// which would empty it, and SQL writes no line of the list, so an append to
// it and an add or a remove of one line are E2070 whatever the count. Define
// refuses the counts on a map.
func columnRulesCountAListOfStructs(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		f := newCCFixture(t, b)

		for _, lines := range []string{`[{"sku":"x"}]`, `[{"sku":"x"},{"sku":"y"}]`} {
			t.Run("within the counts "+lines, func(t *testing.T) {
				for _, write := range ccWrites() {
					t.Run(write.name, func(t *testing.T) {
						f.seed(t)
						require.NoError(t, write.write(t, f, lines))
						assert.JSONEq(t, lines, f.lines(t, write.id))
					})
				}
			})
		}

		violations := []mrViolation{
			{name: "minitems", body: `[]`, constraint: core.ConstraintMinItems, limit: "1"},
			{name: "maxitems", body: `[{"sku":"x"},{"sku":"y"},{"sku":"z"}]`, constraint: core.ConstraintMaxItems, limit: "2"},
			{name: "minitems of a null", body: `null`, constraint: core.ConstraintMinItems, limit: "1"},
		}
		for _, violation := range violations {
			violation.member = "/lines"
			t.Run(violation.name, func(t *testing.T) {
				for _, write := range ccWrites() {
					t.Run(write.name, func(t *testing.T) {
						f.seed(t)
						before := f.stored(t)
						err := write.write(t, f, violation.body)
						assertViolation(t, err, violation)
						assert.Equal(t, before, f.stored(t), "nothing is written")
					})
				}
				for _, body := range []string{`{"lines":` + violation.body + `}`, `[{"op":"replace","path":"/lines","value":` + violation.body + `}]`} {
					t.Run("a finding of "+body, func(t *testing.T) {
						parse := f.r.ParsePatch
						if strings.HasPrefix(body, "{") {
							parse = f.r.ParseMergePatch
						}
						parsed, err := parse([]byte(body), quarry.WithPatchFindings())
						require.NoError(t, err)
						findings := parsed.Findings()
						require.Len(t, findings, 1)
						assert.Equal(t, violation.constraint, findings[0].Constraint)
						assert.Equal(t, violation.limit, findings[0].Limit)
						assert.Equal(t, "/lines", findings[0].Path)
					})
				}
			})
		}

		t.Run("a JSON Patch remove of the column", func(t *testing.T) {
			f.seed(t)
			before := f.stored(t)
			parsed, err := f.r.ParsePatch([]byte(`[{"op":"remove","path":"/lines"}]`))
			err = f.update(t, parsed, err)
			assertCode(t, err, patch.ECodeOpNotAllowed)
			assert.Equal(t, before, f.stored(t), "nothing is written")
		})

		lineOps := []struct{ name, seed, ops string }{
			{"an append within the counts", ccSeed, `[{"op":"array_append","path":"/lines","value":{"sku":"x"}}]`},
			{"an append past maxitems", `[{"sku":"s"},{"sku":"t"}]`, `[{"op":"array_append","path":"/lines","value":{"sku":"x"}}]`},
			{"an add at the end past maxitems", `[{"sku":"s"},{"sku":"t"}]`, `[{"op":"add","path":"/lines/-","value":{"sku":"x"}}]`},
			{"a line removed past minitems", ccSeed, `[{"op":"remove","path":"/lines/0"}]`},
		}
		for _, op := range lineOps {
			t.Run(op.name, func(t *testing.T) {
				f.seed(t)
				replaced, err := f.r.ParsePatch([]byte(`[{"op":"replace","path":"/lines","value":` + op.seed + `}]`))
				require.NoError(t, f.update(t, replaced, err))
				before := f.stored(t)
				parsed, err := f.r.ParsePatch([]byte(op.ops))
				require.NoError(t, err, "the parser does not see the list a line joins or leaves")
				err = f.update(t, parsed, nil)
				assertCode(t, err, core.CodeOpNotSQLCompilable)
				assert.Equal(t, before, f.stored(t), "nothing is written")
			})
		}

		t.Run("an element count on a map", func(t *testing.T) {
			type countedMap struct {
				ID    string            `json:"id"    db:"id"`
				Lines map[string]ccLine `json:"lines" db:"lines" quarry:"patch" minitems:"1"`
			}
			_, err := quarry.Define[countedMap]("cc_rows")
			assert.ErrorContains(t, err, "field Lines: minitems and maxitems bound arrays, not json")
		})
	})
}
