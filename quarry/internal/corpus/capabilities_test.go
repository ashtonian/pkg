//go:build integration

package corpus

import (
	"flag"
	"go/ast"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/doctable"
	"github.com/ashtonian/pkg/quarry/patch"
)

// TestMain registers -update, with which TestCapabilityMatrix rewrites the
// capability matrix in docs/capabilities.md instead of comparing it.
func TestMain(m *testing.M) {
	flag.Bool("update", false, "rewrite the capability matrix in docs/capabilities.md from the code")
	flag.Parse()
	os.Exit(m.Run())
}

// matrixUpdate is the command, run in the quarry module, that rewrites the
// capability matrix, as each of its tables' opening line names it.
const matrixUpdate = "go test -tags=integration -run TestCapabilityMatrix -update ./internal/corpus/"

// kindTitle is the matrix's column heading for an engine of kind k: the
// provider it is.
func kindTitle(k Kind) string {
	switch k {
	case SQLite:
		return "SQLite"
	case Postgres:
		return "PostgreSQL"
	case Cockroach:
		return "CockroachDB"
	case Memory:
		return "Memory"
	}
	return ""
}

// TestCapabilityMatrix holds the matrix's declaration to the code it names
// (every field type, JSON Patch operation and operation a provider may
// lack is a row, and every case covers declared rows), and renders it into
// docs/capabilities.md: each cell is what its engine does with the row and
// links every case covering it there, so a row no case covers on an
// engine, and a renamed or moved case, fails until the guide is rewritten.
func TestCapabilityMatrix(t *testing.T) {
	tables := capabilityTables()
	cases := sqlCases()
	rows := map[Capability]capabilityRow{}
	for _, table := range tables {
		for _, row := range table.rows {
			_, twice := rows[row.capability]
			require.False(t, twice, "capability %q is declared twice", row.capability)
			rows[row.capability] = row
			for k, s := range row.support {
				assert.Contains(t, kinds(), k, "%q: no engine %q", row.capability, k)
				assert.Contains(t, []Support{Implemented, Experimental, Unsupported}, s, "%q on %s", row.capability, k)
			}
		}
	}
	for _, k := range kinds() {
		assert.NotEmpty(t, kindTitle(k), "the matrix has no column for %s", k)
	}

	t.Run("each field type's filters are a row", func(t *testing.T) {
		var declared []core.FieldType
		for _, s := range doctable.DeclaredConstants(t, "../../core", func(_ string, typ ast.Expr) bool {
			ident, ok := typ.(*ast.Ident)
			keep := ok && ident.Name == "FieldType"
			return keep
		}) {
			declared = append(declared, core.FieldType(s))
		}
		assert.Equal(t, declared, fieldTypes(), "fieldTypes are core's FieldType constants, in their order")
	})

	t.Run("each JSON Patch operation is a row", func(t *testing.T) {
		for _, op := range patch.Ops() {
			assert.Contains(t, rows, patchOp(op))
		}
	})

	t.Run("each operation a provider may lack is a row", func(t *testing.T) {
		for i := range 8 {
			lacked := backend.Capabilities(1) << i
			if !backend.AllCapabilities.Has(lacked) {
				continue
			}
			var named []Capability
			for _, row := range rows {
				if row.needs == lacked {
					named = append(named, row.capability)
				}
			}
			assert.Len(t, named, 1, "the rows that are %s", lacked)
		}
		for _, row := range rows {
			assert.True(t, row.needs == 0 || backend.AllCapabilities.Has(row.needs) && row.needs&(row.needs-1) == 0,
				"%q needs one operation a provider may lack", row.capability)
		}
	})

	t.Run("each case covers rows of the matrix", func(t *testing.T) {
		for _, c := range cases {
			for _, covered := range c.covers {
				assert.Contains(t, rows, covered, "%s covers a capability the matrix does not declare", c.name)
			}
		}
	})

	t.Run("capabilities-search-folds", func(t *testing.T) {
		header := []string{"Query", "SQLite, CockroachDB, memory"}
		for _, c := range searchCollations() {
			name := "`" + c.name + "`"
			if c.name == defaultCollation {
				name = "`en_US.utf8`, the database's default"
			}
			header = append(header, "PostgreSQL, "+name)
		}
		doctable.Check(t, doctable.Table{
			File: "../../docs/capabilities.md", Name: "capabilities-search-folds", Update: matrixUpdate, Header: header,
			Rows: func(_ *testing.T, _ doctable.Kept) [][]string {
				var out [][]string
				for _, c := range searchFoldCases() {
					cells := []string{"`" + c.query + "`", searchFoldCell(c.ids)}
					for _, collation := range searchCollations() {
						cells = append(cells, searchFoldCell(c.idsOn(Postgres, collation.name)))
					}
					out = append(out, cells)
				}
				return out
			},
		}, updating())
	})

	for _, table := range tables {
		t.Run(table.name, func(t *testing.T) {
			header := []string{table.header}
			for _, k := range kinds() {
				header = append(header, kindTitle(k))
			}
			doctable.Check(t, doctable.Table{
				File: "../../docs/capabilities.md", Name: table.name, Update: matrixUpdate, Header: header,
				Rows: func(t *testing.T, _ doctable.Kept) [][]string {
					var out [][]string
					for _, row := range table.rows {
						cells := []string{string(row.capability)}
						for _, k := range kinds() {
							cells = append(cells, matrixCell(t, row, k, cases))
						}
						out = append(out, cells)
					}
					return out
				},
			}, updating())
		})
	}
}

// matrixCell is what an engine of kind k does with row, then a link to each
// case covering it there.
func matrixCell(t *testing.T, row capabilityRow, k Kind, cases []sqlCase) string {
	t.Helper()
	var links []string
	for _, c := range cases {
		if c.runsOn(k) && slices.Contains(c.covers, row.capability) {
			links = append(links, "["+c.name+"](../internal/corpus/"+runFile(t, c)+")")
		}
	}
	if !assert.NotEmpty(t, links, "no case covers %q on %s: name it in the covers of a case that runs there", row.capability, k) {
		return ""
	}
	cell := string(row.on(k)) + ": " + strings.Join(links, ", ")
	return cell
}

// runFile is the name of the corpus file declaring c's run function.
func runFile(t *testing.T, c sqlCase) string {
	t.Helper()
	fn := runtime.FuncForPC(reflect.ValueOf(c.run).Pointer())
	require.NotNil(t, fn, c.name)
	file, _ := fn.FileLine(fn.Entry())
	base := filepath.Base(file)
	return base
}
