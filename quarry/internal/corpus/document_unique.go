//go:build integration

package corpus

import (
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/patch"
)

// The cases holding a unique constraint over a JSON or array column to its
// values: two documents equal by value are one, whichever write stored each.

// uniqueDocument is a row of un_documents, each of whose document and array
// columns holds a unique constraint.
type uniqueDocument struct {
	ID    string          `json:"id"    db:"id"    quarry:"filter"`
	Attrs map[string]any  `json:"attrs" db:"attrs" quarry:"patch"`
	Raw   json.RawMessage `json:"raw"   db:"raw"   quarry:"patch"`
	Refs  []uuid.UUID     `json:"refs"  db:"refs"  quarry:"patch"`
}

func openUniqueDocuments(t *testing.T, b sqlBackend) (*quarry.Resource[uniqueDocument], *sql.DB) {
	t.Helper()
	provider, db := b.open(t)
	table := sqlTable{name: "un_documents", key: []string{"id"}, columns: []sqlColumn{
		column[string]("id").required(), column[map[string]any]("attrs"), column[json.RawMessage]("raw"), column[[]uuid.UUID]("refs"),
	}}
	members := []patch.PatchOp{patch.PatchOpAdd, patch.PatchOpReplace, patch.PatchOpRemove}
	options := []quarry.Option{quarry.ClientKeys(), quarry.CustomizeSchemas(func(s quarry.Schemas) error {
		err := s.Patch.AddPath("/attrs/**", &patch.PathSchema{AllowedOps: members, DataType: core.FieldTypeAny, SQLColumn: "attrs"})
		return err
	})}
	for _, name := range []string{"attrs", "raw", "refs"} {
		table.unique = append(table.unique, sqlUnique{name: "un_documents_" + name, columns: []string{name}})
	}
	b.create(t, db, table)
	r, err := quarry.New[uniqueDocument](provider, "un_documents", options...)
	require.NoError(t, err)
	require.NoError(t, provider.Check(t.Context()))
	return r, db
}

// documentWrite writes body to row b of un_documents, or creates it.
type documentWrite func(t *testing.T, r *quarry.Resource[uniqueDocument], body string) error

func mergeDocument(t *testing.T, r *quarry.Resource[uniqueDocument], body string) error {
	t.Helper()
	parsed, err := r.ParseMergePatch([]byte(body))
	require.NoError(t, err)
	_, err = r.Update(t.Context(), parsed, quarry.ByID("b"), quarry.Scope{})
	return err
}

func patchDocument(t *testing.T, r *quarry.Resource[uniqueDocument], body string) error {
	t.Helper()
	parsed, err := r.ParsePatch([]byte(body))
	require.NoError(t, err)
	_, err = r.Update(t.Context(), parsed, quarry.ByID("b"), quarry.Scope{})
	return err
}

func batchDocument(t *testing.T, r *quarry.Resource[uniqueDocument], body string) error {
	t.Helper()
	parsed, err := r.ParseMergePatch([]byte(body))
	require.NoError(t, err)
	_, err = r.UpdateBatch(t.Context(), []quarry.RowUpdate{{Key: quarry.Key{"b"}, Patch: parsed}}, quarry.Scope{})
	return err
}

func replaceDocument(t *testing.T, r *quarry.Resource[uniqueDocument], body string) error {
	t.Helper()
	parsed, err := r.ParseReplace([]byte(body))
	require.NoError(t, err)
	_, err = r.Replace(t.Context(), parsed, quarry.Key{"b"}, quarry.Scope{})
	return err
}

func createDocument(t *testing.T, r *quarry.Resource[uniqueDocument], body string) error {
	t.Helper()
	err := createDocumentWith(t, r, body)
	return err
}

func upsertDocument(t *testing.T, r *quarry.Resource[uniqueDocument], body string) error {
	t.Helper()
	err := createDocumentWith(t, r, body, quarry.OnConflict(quarry.KeyConflict, quarry.MergeExisting()))
	return err
}

func createDocumentWith(t *testing.T, r *quarry.Resource[uniqueDocument], body string, opts ...quarry.CreateOption) error {
	t.Helper()
	req, err := r.ParseCreate([]byte(body))
	require.NoError(t, err)
	_, err = r.Create(t.Context(), []*quarry.CreateRequest{req}, quarry.Scope{}, opts...)
	return err
}

// A write that makes a document, or an array, equal by value to another
// row's is refused by the column's unique constraint, whatever the order
// and the spelling it wrote its members in and whichever verb wrote it.
func uniqueDocumentsRefuseEqualValues(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		r, db := openUniqueDocuments(t, b)
		for _, tc := range []struct {
			name string
			// a and b are the rows' members before the write; an empty b
			// leaves the row to the write.
			a, b   string
			column string
			write  documentWrite
			body   string
		}{
			{"a merge adds a member before the stored one", `"attrs":{"a":1,"z":1}`, `"attrs":{"z":1}`, "attrs", mergeDocument, `{"attrs":{"a":1}}`},
			{"a merge writes a number with a fraction of zeros", `"attrs":{"a":1,"z":1}`, `"attrs":{"a":1,"z":2}`, "attrs", mergeDocument, `{"attrs":{"z":1.0}}`},
			{"a merge writes a number as an exponent", `"attrs":{"a":1200}`, `"attrs":{"a":1}`, "attrs", mergeDocument, `{"attrs":{"a":12e2}}`},
			{"a merge writes a fraction as an exponent", `"attrs":{"a":0.25}`, `"attrs":{"a":1}`, "attrs", mergeDocument, `{"attrs":{"a":2.50e-1}}`},
			{"a merge writes an integer past a float's digits", `"attrs":{"a":9007199254740993}`, `"attrs":{"a":1}`, "attrs", mergeDocument, `{"attrs":{"a":9007199254740993.0}}`},
			{"a merge writes a decimal past a float's digits", `"attrs":{"a":0.12345678901234567890123}`, `"attrs":{"a":1}`, "attrs", mergeDocument, `{"attrs":{"a":0.123456789012345678901230}}`},
			{"a merge writes a nested member", `"attrs":{"n":{"x":1,"y":[{"p":1,"q":2}]}}`, `"attrs":{"n":{"y":[{"q":2,"p":1}]}}`, "attrs", mergeDocument, `{"attrs":{"n":{"x":1.0}}}`},
			{"a merge removes a member", `"attrs":{"a":1}`, `"attrs":{"a":1.0,"z":1}`, "attrs", mergeDocument, `{"attrs":{"z":null}}`},
			{"a member is added", `"attrs":{"a":1,"z":1}`, `"attrs":{"z":1}`, "attrs", patchDocument, `[{"op":"add","path":"/attrs/a","value":1}]`},
			{"a member is replaced", `"attrs":{"a":1,"z":1}`, `"attrs":{"a":1,"z":2}`, "attrs", patchDocument, `[{"op":"replace","path":"/attrs/z","value":1.0}]`},
			{"members are written over one another", `"attrs":{"a":1,"m":{"k":2},"z":1}`, `"attrs":{"q":1,"z":1}`, "attrs", patchDocument,
				`[{"op":"add","path":"/attrs/m","value":{"k":1}},{"op":"replace","path":"/attrs/m/k","value":2.0},{"op":"add","path":"/attrs/a","value":1},{"op":"remove","path":"/attrs/q"}]`},
			{"a batch merges", `"attrs":{"a":1,"z":1}`, `"attrs":{"z":1}`, "attrs", batchDocument, `{"attrs":{"a":1.0}}`},
			{"an upsert merges", `"attrs":{"a":1,"z":1}`, `"attrs":{"z":1}`, "attrs", upsertDocument, `{"id":"b","attrs":{"a":1.0}}`},
			{"a create", `"attrs":{"a":1,"z":1}`, "", "attrs", createDocument, `{"id":"b","attrs":{"z":1.0,"a":1}}`},
			{"a create of a document as written", `"raw":{"a":1,"z":1}`, "", "raw", createDocument, `{"id":"b","raw":{"z":1.0,"a":1}}`},
			{"a replace", `"raw":{"a":1,"z":1}`, `"raw":{"z":1}`, "raw", replaceDocument, `{"raw":{"z":1.0,"a":1},"attrs":null,"refs":null}`},
			{"a document written whole", `"raw":{"a":1,"z":1}`, `"raw":{"z":1}`, "raw", patchDocument, `[{"op":"replace","path":"/raw","value":{"z":1.0,"a":1}}]`},
			{"an element is appended", `"refs":["0190a5b4-7c1e-7d8a-9b2c-3d4e5f6a7b8c"]`, `"refs":[]`, "refs", patchDocument,
				`[{"op":"array_append","path":"/refs","value":"0190A5B4-7C1E-7D8A-9B2C-3D4E5F6A7B8C"}]`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := db.ExecContext(t.Context(), "DELETE FROM un_documents")
				require.NoError(t, err)
				require.NoError(t, createDocument(t, r, `{"id":"a",`+tc.a+`}`))
				if tc.b != "" {
					require.NoError(t, createDocument(t, r, `{"id":"b",`+tc.b+`}`))
				}
				before := b.tableRows(t, db, "un_documents", "id", tc.column)
				err = tc.write(t, r, tc.body)
				require.ErrorIs(t, err, quarry.ErrConflict)
				violation, ok := errors.AsType[*quarry.ConstraintError](err)
				require.True(t, ok, "%v", err)
				assert.Equal(t, core.ConstraintUnique, violation.Kind)
				assert.ElementsMatch(t, before, b.tableRows(t, db, "un_documents", "id", tc.column), "nothing is written")
			})
		}
	})
}

// formDocument is a row of fm_documents: documents a map, raw JSON, a
// struct and a string hold, and typed arrays.
type formDocument struct {
	ID     string          `json:"id"     db:"id"     quarry:"filter"`
	Attrs  map[string]any  `json:"attrs"  db:"attrs"  quarry:"patch"`
	Raw    json.RawMessage `json:"raw"    db:"raw"    quarry:"patch"`
	Shape  *formShape      `json:"shape"  db:"shape"  quarry:"patch"`
	Note   *string         `json:"note"   db:"note"   quarry:"patch"`
	Ratios []float64       `json:"ratios" db:"ratios" quarry:"patch"`
	Refs   []uuid.UUID     `json:"refs"   db:"refs"   quarry:"patch"`
}

// formShape is a document whose fields are declared out of name order.
type formShape struct {
	Width float64 `json:"width"`
	Area  int64   `json:"area"`
	Label string  `json:"label,omitempty"`
}

func openFormDocuments(t *testing.T, b sqlBackend) (*quarry.Resource[formDocument], *sql.DB) {
	t.Helper()
	provider, db := b.open(t)
	b.create(t, db, sqlTable{name: "fm_documents", key: []string{"id"}, columns: []sqlColumn{
		column[string]("id").required(), column[map[string]any]("attrs"), column[json.RawMessage]("raw"), column[map[string]any]("shape"),
		column[map[string]any]("note"), column[[]float64]("ratios"), column[[]uuid.UUID]("refs"),
	}})
	members := []patch.PatchOp{patch.PatchOpAdd, patch.PatchOpReplace, patch.PatchOpRemove}
	r, err := quarry.New[formDocument](provider, "fm_documents", quarry.ClientKeys(), quarry.ColumnType("note", core.SQLJSON),
		quarry.Default("shape", formShape{Width: 1.5, Area: 2}),
		quarry.CustomizeSchemas(func(s quarry.Schemas) error {
			for _, field := range []string{"attrs", "raw", "shape"} {
				err := s.Patch.AddPath("/"+field+"/**", &patch.PathSchema{AllowedOps: members, DataType: core.FieldTypeAny, SQLColumn: field})
				if err != nil {
					return err
				}
			}
			return nil
		}))
	require.NoError(t, err)
	require.NoError(t, provider.Check(t.Context()))
	return r, db
}

// assertHolds asserts that column of row id is the text want, "NULL" for
// NULL, as SQLite holds it: its spelling, not its value.
func assertHolds(t *testing.T, db *sql.DB, column, id, want string) {
	t.Helper()
	var text string
	query := `SELECT COALESCE("` + column + `", 'NULL') FROM fm_documents WHERE id = ?`
	require.NoError(t, db.QueryRowContext(t.Context(), query, id).Scan(&text), query)
	assert.Equal(t, want, text, "%s of row %s", column, id)
}

// SQLite holds a JSON column as text and compares it as text, so whichever
// write stores a document or an array stores the one text of its value.
func documentsStoreOneText(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		r, db := openFormDocuments(t, b)
		create := func(t *testing.T, bodies []string, opts ...quarry.CreateOption) {
			t.Helper()
			reqs := make([]*quarry.CreateRequest, len(bodies))
			for i, body := range bodies {
				req, err := r.ParseCreate([]byte(body))
				require.NoError(t, err, body)
				reqs[i] = req
			}
			_, err := r.Create(t.Context(), reqs, quarry.Scope{}, opts...)
			require.NoError(t, err)
		}
		update := func(t *testing.T, body string, opts ...quarry.UpdateOption) int {
			t.Helper()
			parse := r.ParseMergePatch
			if body[0] == '[' {
				parse = r.ParsePatch
			}
			parsed, err := parse([]byte(body))
			require.NoError(t, err, body)
			res, err := r.Update(t.Context(), parsed, quarry.ByID("a"), quarry.Scope{}, opts...)
			require.NoError(t, err, body)
			changed := len(res.Changed)
			return changed
		}
		batch := func(t *testing.T, body string) {
			t.Helper()
			parsed, err := r.ParseMergePatch([]byte(body))
			require.NoError(t, err)
			_, err = r.UpdateBatch(t.Context(), []quarry.RowUpdate{{Key: quarry.Key{"a"}, Patch: parsed}}, quarry.Scope{})
			require.NoError(t, err)
		}
		empty := func(t *testing.T) {
			t.Helper()
			_, err := db.ExecContext(t.Context(), "DELETE FROM fm_documents")
			require.NoError(t, err)
		}

		// Each leaves row a's column holding {"a":true,"z":value}, value as a
		// request spells it.
		writes := []struct {
			name  string
			write func(t *testing.T, column, value string)
			// mapOnly marks the operations SQL applies to no member of a
			// json.RawMessage.
			mapOnly bool
		}{
			{"a create", func(t *testing.T, column, value string) {
				create(t, []string{`{"id":"a","` + column + `":{"z":` + value + `,"a":true}}`})
			}, false},
			{"a create of two rows", func(t *testing.T, column, value string) {
				create(t, []string{`{"id":"b"}`, `{"id":"a","` + column + `":{"z":` + value + `,"a":true}}`})
			}, false},
			{"an upsert that inserts", func(t *testing.T, column, value string) {
				create(t, []string{`{"id":"a","` + column + `":{"z":` + value + `,"a":true}}`}, quarry.OnConflict(quarry.KeyConflict, quarry.MergeExisting()))
			}, false},
			{"an upsert that merges", func(t *testing.T, column, value string) {
				create(t, []string{`{"id":"a","` + column + `":{"z":2}}`})
				create(t, []string{`{"id":"a","` + column + `":{"z":` + value + `,"a":true}}`}, quarry.OnConflict(quarry.KeyConflict, quarry.MergeExisting()))
			}, false},
			{"a replace", func(t *testing.T, column, value string) {
				create(t, []string{`{"id":"a"}`})
				members := map[string]json.RawMessage{"attrs": nil, "raw": nil, "shape": nil, "note": nil, "ratios": nil, "refs": nil}
				members[column] = json.RawMessage(`{"z":` + value + `,"a":true}`)
				body, err := json.Marshal(members)
				require.NoError(t, err)
				parsed, err := r.ParseReplace(body)
				require.NoError(t, err)
				_, err = r.Replace(t.Context(), parsed, quarry.Key{"a"}, quarry.Scope{})
				require.NoError(t, err)
			}, false},
			{"a merge into NULL", func(t *testing.T, column, value string) {
				create(t, []string{`{"id":"a"}`})
				update(t, `{"`+column+`":{"z":`+value+`,"a":true}}`)
			}, false},
			{"a merge", func(t *testing.T, column, value string) {
				create(t, []string{`{"id":"a","` + column + `":{"z":` + value + `,"q":1}}`})
				update(t, `{"`+column+`":{"a":true,"q":null}}`)
			}, false},
			{"a merge in a batch", func(t *testing.T, column, value string) {
				create(t, []string{`{"id":"a","` + column + `":{"z":2}}`})
				batch(t, `{"`+column+`":{"z":`+value+`,"a":true}}`)
			}, false},
			{"a document written whole", func(t *testing.T, column, value string) {
				create(t, []string{`{"id":"a"}`})
				update(t, `[{"op":"replace","path":"/`+column+`","value":{"z":`+value+`,"a":true}}]`)
			}, false},
			{"member operations", func(t *testing.T, column, value string) {
				create(t, []string{`{"id":"a","` + column + `":{"z":2,"q":1}}`})
				update(t, `[{"op":"replace","path":"/`+column+`/z","value":`+value+`},{"op":"add","path":"/`+column+`/a","value":true},{"op":"remove","path":"/`+column+`/q"}]`)
			}, true},
		}
		for _, value := range []struct {
			name, text, want string
			// rawOnly marks a number no float64, and so no member of a
			// map, holds.
			rawOnly bool
		}{
			{"a fraction of zeros", `1.0`, `1`, false},
			{"an exponent", `1.50e2`, `150`, false},
			{"a negative zero", `-0.0`, `0`, false},
			{"a small fraction", `0.1e-8`, `1e-9`, false},
			{"a float of an integer's size", `1e21`, `1000000000000000000000`, false},
			{"an integer past a float's digits", `9007199254740993`, `9007199254740993`, false},
			{"an integer past 64 bits", `184467440737095516160.0`, `184467440737095516160`, false},
			{"a decimal past a float's digits", `0.123456789012345678901230`, `0.12345678901234567890123`, false},
			{"an exponent past a float's range", `10e999`, `1e+1000`, true},
			{"a string's escapes", `"\u00e9\/\u0001<&>\u2028"`, `"é/\u0001\u003c\u0026\u003e\u2028"`, false},
			{"a number in a string", `"1.0"`, `"1.0"`, false},
			{"a nested document", `{"y": [1.0, {"d":1, "c":null}], "x":{}}`, `{"x":{},"y":[1,{"c":null,"d":1}]}`, false},
		} {
			for _, w := range writes {
				for _, column := range []string{"attrs", "raw"} {
					if column == "attrs" && value.rawOnly || column == "raw" && w.mapOnly {
						continue
					}
					t.Run(value.name+", "+w.name+" of "+column, func(t *testing.T) {
						empty(t)
						w.write(t, column, value.text)
						assertHolds(t, db, column, "a", `{"a":true,"z":`+value.want+`}`)
					})
				}
			}
		}

		t.Run("a struct's fields, a default's and a JSON string", func(t *testing.T) {
			empty(t)
			create(t, []string{`{"id":"a","note":"<\/a>"}`, `{"id":"b","shape":{"width":2.50,"label":"l","area":3}}`})
			assertHolds(t, db, "shape", "a", `{"area":2,"width":1.5}`)
			assertHolds(t, db, "shape", "b", `{"area":3,"label":"l","width":2.5}`)
			assertHolds(t, db, "note", "a", `"\u003c/a\u003e"`)
			update(t, `[{"op":"replace","path":"/shape/width","value":1e2},{"op":"add","path":"/shape/label","value":"m"}]`)
			assertHolds(t, db, "shape", "a", `{"area":2,"label":"m","width":100}`)
		})

		// A typed array's element has its type's one text, as an append
		// and a whole array write it.
		t.Run("arrays", func(t *testing.T) {
			empty(t)
			const ref = `"0190a5b4-7c1e-7d8a-9b2c-3d4e5f6a7b8c"`
			create(t, []string{`{"id":"a","ratios":[1.0,1e2,0.1e-8],"refs":[]}`, `{"id":"b","ratios":[1.0],"refs":[` + strings.ToUpper(ref) + `]}`})
			assertHolds(t, db, "ratios", "a", `[1,100,1e-9]`)
			update(t, `[{"op":"replace","path":"/ratios","value":[1.0]},{"op":"array_append","path":"/ratios","value":1.50e1}]`)
			update(t, `[{"op":"array_append","path":"/ratios","value":2.0e1},{"op":"array_append","path":"/refs","value":`+strings.ToUpper(ref)+`}]`)
			assertHolds(t, db, "ratios", "a", `[1,15,20]`)
			assertHolds(t, db, "refs", "a", `[`+ref+`]`)
			assertHolds(t, db, "refs", "b", `[`+ref+`]`)
		})

		// Text another writer stored in another spelling is the same
		// document: a write that skips unchanged rows leaves it, any other
		// write of the column stores its one text, and the statement the
		// docs give rewrites it where it lies.
		const spelled, one = `{"z":1.0, "a":1e2}`, `{"a":100,"z":1}`
		respell := func(t *testing.T) {
			t.Helper()
			empty(t)
			create(t, []string{`{"id":"a","attrs":{"a":100,"z":1},"ratios":[1]}`, `{"id":"b","attrs":{"a":1}}`, `{"id":"c"}`})
			_, err := db.ExecContext(t.Context(), `UPDATE fm_documents SET attrs = ?, ratios = '[1.0]' WHERE id = 'a'`, spelled)
			require.NoError(t, err)
		}
		for _, body := range []string{
			`{"attrs":{"z":1}}`,
			`{"attrs":{"a":100.0}}`,
			`[{"op":"replace","path":"/attrs/z","value":1}]`,
			`[{"op":"replace","path":"/attrs","value":{"a":100,"z":1}}]`,
		} {
			t.Run("a document stored in another spelling, patched with "+body, func(t *testing.T) {
				respell(t)
				assert.Zero(t, update(t, body, quarry.SkipUnchanged()), "the document is unchanged")
				assertHolds(t, db, "attrs", "a", spelled)
				assert.Equal(t, 1, update(t, body))
				assertHolds(t, db, "attrs", "a", one)
			})
		}
		t.Run("documents stored in another spelling, rewritten by a statement", func(t *testing.T) {
			respell(t)
			for _, rewrite := range []struct {
				stmt string
				want string
			}{
				{`UPDATE fm_documents SET attrs = parse_canonical(attrs, 'document') WHERE attrs IS NOT parse_canonical(attrs, 'document')`, one},
				{`UPDATE fm_documents SET ratios = parse_canonical(ratios, 'array:float') WHERE ratios IS NOT parse_canonical(ratios, 'array:float')`, `[1]`},
			} {
				for _, want := range []int64{1, 0} {
					res, err := db.ExecContext(t.Context(), rewrite.stmt)
					require.NoError(t, err)
					n, err := res.RowsAffected()
					require.NoError(t, err)
					assert.Equal(t, want, n, "rows %s rewrites", rewrite.stmt)
				}
			}
			assertHolds(t, db, "attrs", "a", one)
			assertHolds(t, db, "ratios", "a", `[1]`)
			assertHolds(t, db, "attrs", "c", "NULL")
		})
		t.Run("rows holding one document in two spellings, found before the rewrite a unique index refuses", func(t *testing.T) {
			respell(t)
			rewrite := `UPDATE fm_documents SET attrs = parse_canonical(attrs, 'document') WHERE attrs IS NOT parse_canonical(attrs, 'document')`
			create(t, []string{`{"id":"d","attrs":{"a":100,"z":1}}`})
			_, err := db.ExecContext(t.Context(), `CREATE UNIQUE INDEX fm_documents_attrs ON fm_documents (attrs)`)
			require.NoError(t, err)
			var document string
			var rows int
			find := `SELECT parse_canonical(attrs, 'document'), count(*) FROM fm_documents WHERE attrs IS NOT NULL GROUP BY 1 HAVING count(*) > 1`
			require.NoError(t, db.QueryRowContext(t.Context(), find).Scan(&document, &rows))
			assert.Equal(t, one, document)
			assert.Equal(t, 2, rows)
			_, err = db.ExecContext(t.Context(), rewrite)
			require.ErrorContains(t, err, "UNIQUE constraint failed: fm_documents.attrs")
			assertHolds(t, db, "attrs", "a", spelled)
			_, err = db.ExecContext(t.Context(), `DELETE FROM fm_documents WHERE id = 'd'`)
			require.NoError(t, err)
			_, err = db.ExecContext(t.Context(), rewrite)
			require.NoError(t, err)
			assertHolds(t, db, "attrs", "a", one)
		})
	})
}

// codedRow is a row of fm_codes.
type codedRow struct {
	ID   string  `json:"id"   db:"id"   quarry:"filter"`
	Code rowCode `json:"code" db:"code" quarry:"patch"`
	Mark rowMark `json:"mark" db:"mark" quarry:"patch"`
}

// taggedRow is a row of fm_tags.
type taggedRow struct {
	ID   string  `json:"id"   db:"id"   quarry:"filter"`
	Tags rowTags `json:"tags" db:"tags" quarry:"patch"`
}

// rowCode is a struct that writes its column as text of its own, which can
// read as JSON and is none: "1.10" is another code than "1.1".
type rowCode struct{ text string }

func (c rowCode) Value() (driver.Value, error) { return c.text, nil }

func (c *rowCode) Scan(src any) error {
	text, ok := src.(string)
	if !ok {
		err := fmt.Errorf("a code is text, not %T", src)
		return err
	}
	c.text = text
	return nil
}

func (c rowCode) MarshalText() ([]byte, error) {
	text := []byte(c.text)
	return text, nil
}

func (c *rowCode) UnmarshalText(text []byte) error {
	c.text = string(text)
	return nil
}

// rowMark is rowCode with its driver.Valuer on the pointer.
type rowMark struct{ text string }

func (m *rowMark) Value() (driver.Value, error) { return m.text, nil }

func (m *rowMark) Scan(src any) error {
	var code rowCode
	err := code.Scan(src)
	m.text = code.text
	return err
}

func (m rowMark) MarshalText() ([]byte, error) {
	text := []byte(m.text)
	return text, nil
}

func (m *rowMark) UnmarshalText(text []byte) error {
	m.text = string(text)
	return nil
}

// rowTags is a map that writes its column as JSON itself.
type rowTags map[string]any

func (r rowTags) Value() (driver.Value, error) {
	text, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	value := string(text)
	return value, nil
}

func (r *rowTags) Scan(src any) error {
	text, ok := src.(string)
	if !ok {
		err := fmt.Errorf("tags are text, not %T", src)
		return err
	}
	err := json.Unmarshal([]byte(text), r)
	return err
}

// A type that writes its own column value (driver.Valuer) is no document of
// quarry's, whatever its text reads as: the column holds what it writes, and
// two texts are two values.
func valuersStoreTheirOwnText(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		provider, db := b.open(t)
		b.create(t, db, sqlTable{name: "fm_codes", key: []string{"id"}, columns: []sqlColumn{
			column[string]("id").required(), column[string]("code"), column[string]("mark"),
		}})
		r, err := quarry.New[codedRow](provider, "fm_codes", quarry.ClientKeys())
		require.NoError(t, err)
		update := func(t *testing.T, code string) int {
			t.Helper()
			quoted := strconv.Quote(code)
			parsed, err := r.ParseMergePatch([]byte(`{"code":` + quoted + `,"mark":` + quoted + `}`))
			require.NoError(t, err)
			res, err := r.Update(t.Context(), parsed, quarry.ByID(code), quarry.Scope{}, quarry.SkipUnchanged())
			require.NoError(t, err)
			changed := len(res.Changed)
			return changed
		}
		holds := func(t *testing.T, text string) {
			t.Helper()
			var code, mark string
			require.NoError(t, db.QueryRowContext(t.Context(), `SELECT code, mark FROM fm_codes WHERE id = ?`, text).Scan(&code, &mark))
			assert.Equal(t, text, code)
			assert.Equal(t, text, mark, "a driver.Valuer on the pointer")
		}
		for _, tc := range []struct{ code, other string }{
			{"1.10", "1.1"},
			{"1e2", "100"},
			{"v1", "v2"},
			{`{"b":1, "a":2}`, `{"a":2,"b":1}`},
		} {
			t.Run(tc.code, func(t *testing.T) {
				req, err := r.ServerCreate(codedRow{ID: tc.code, Code: rowCode{text: tc.code}, Mark: rowMark{text: tc.code}})
				require.NoError(t, err)
				_, err = r.Create(t.Context(), []*quarry.CreateRequest{req}, quarry.Scope{})
				require.NoError(t, err)
				holds(t, tc.code)
				_, err = db.ExecContext(t.Context(), `UPDATE fm_codes SET code = ?, mark = ? WHERE id = ?`, tc.other, tc.other, tc.code)
				require.NoError(t, err)
				assert.Equal(t, 1, update(t, tc.code), "it replaces %s", tc.other)
				holds(t, tc.code)
				assert.Zero(t, update(t, tc.code), "the row holds it")
			})
		}
	})
}

// A merge into the JSON such a type wrote makes a document of it, which is
// compared as one: spacing and member order are no change, on any database
// and to ComposedPatch.Apply alike.
func skipUnchangedMergesCompareDocuments(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		provider, db := b.open(t)
		b.create(t, db, sqlTable{name: "fm_tags", key: []string{"id"}, columns: []sqlColumn{column[string]("id").required(), column[string]("tags")}})
		r, err := quarry.New[taggedRow](provider, "fm_tags", quarry.ClientKeys())
		require.NoError(t, err)
		const stored = `{"b": 1, "a":2}`
		_, err = db.ExecContext(t.Context(), "INSERT INTO fm_tags (id, tags) VALUES ('a', "+b.dialect.Placeholder(1)+")", stored)
		require.NoError(t, err)
		for _, tc := range []struct {
			body    string
			changed bool
		}{
			{`{"tags":{"a":2}}`, false},
			{`{"tags":{"c":null}}`, false},
			{`{"tags":{"a":3}}`, true},
		} {
			t.Run(tc.body, func(t *testing.T) {
				parsed, err := r.ParseMergePatch([]byte(tc.body))
				require.NoError(t, err)
				composed, err := patch.ComposePatch(parsed)
				require.NoError(t, err)
				applied, err := composed.Apply(func(string) (any, bool) { return stored, true })
				require.NoError(t, err)
				assert.Equal(t, tc.changed, applied.Changed, "Apply's verdict")
				res, err := r.Update(t.Context(), parsed, quarry.ByID("a"), quarry.Scope{}, quarry.SkipUnchanged())
				require.NoError(t, err)
				assert.Equal(t, tc.changed, len(res.Changed) == 1, "the row is written")
			})
		}
	})
}

// What an in-place write makes of the JSON such a type wrote is quarry's
// document, in the one text encoding/json gives the value too.
func valuersJSONMergesIntoOneText(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		provider, db := b.open(t)
		b.create(t, db, sqlTable{
			name:    "fm_tags",
			columns: []sqlColumn{column[string]("id").required(), column[string]("tags")},
			key:     []string{"id"},
			unique:  []sqlUnique{{name: "fm_tags_tags", columns: []string{"tags"}}},
		})
		r, err := quarry.New[taggedRow](provider, "fm_tags", quarry.ClientKeys())
		require.NoError(t, err)
		for _, row := range []taggedRow{{ID: "a", Tags: rowTags{"b": 1, "a": 2}}, {ID: "b", Tags: rowTags{"b": 1}}} {
			req, err := r.ServerCreate(row)
			require.NoError(t, err)
			_, err = r.Create(t.Context(), []*quarry.CreateRequest{req}, quarry.Scope{})
			require.NoError(t, err)
		}
		parsed, err := r.ParseMergePatch([]byte(`{"tags":{"a":2}}`))
		require.NoError(t, err)
		_, err = r.Update(t.Context(), parsed, quarry.ByID("b"), quarry.Scope{})
		require.ErrorIs(t, err, quarry.ErrConflict)
	})
}
