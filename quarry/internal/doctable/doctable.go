// Package doctable keeps a guide's tables in step with the code that
// determines them: a test renders each table's rows from the code and fails
// when the guide's copy differs, or rewrites the copy when asked to
// (-update). The root package's TestDocTables renders the operator, option
// and error tables this way, and the database corpus's TestCapabilityMatrix
// the capability matrix.
package doctable

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Table is a guide's table whose rows the code determines. It sits between
// the lines
//
//	<!-- BEGIN rendered NAME: edit the code, then UPDATE -->
//	<!-- END rendered NAME -->
//
// where UPDATE is the command that rewrites it. Cells the code holds are
// rendered; the others are prose, kept from the guide's row with the same
// key (Kept), so a guide reads as written while its values cannot drift. A
// row the code adds starts with its prose empty, which fails until someone
// writes it.
type Table struct {
	File, Name string
	// Update is the command that rewrites the table, as its opening line
	// names it.
	Update string
	Header []string
	// Rows renders the table's rows from the code and the guide's current
	// rows, whose prose cells a row keeps.
	Rows func(t *testing.T, kept Kept) [][]string
}

// Kept are a table's current rows in its guide, by their first cell.
type Kept map[string][]string

// Cell is column col of the row keyed key, "" when there is none.
func (k Kept) Cell(key string, col int) string {
	row, ok := k[key]
	if ok && col < len(row) {
		cell := row[col]
		return cell
	}
	return ""
}

// Check fails t unless table's copy in its guide is the one its rows
// render, and every cell holds something. With update it first rewrites
// the guide's copy, for its author to review.
func Check(t *testing.T, table Table, update bool) {
	t.Helper()
	raw, err := os.ReadFile(table.File)
	require.NoError(t, err)
	doc := string(raw)
	begin := fmt.Sprintf("<!-- BEGIN rendered %s: edit the code, then %s -->\n", table.Name, table.Update)
	end := fmt.Sprintf("<!-- END rendered %s -->\n", table.Name)
	before, rest, ok := strings.Cut(doc, begin)
	require.True(t, ok, "%s has no line %q", table.File, begin)
	current, after, ok := strings.Cut(rest, end)
	require.True(t, ok, "%s has no line %q", table.File, end)

	rows := table.Rows(t, parseRows(current))
	want := render(table.Header, rows)
	if update && current != want {
		require.NoError(t, os.WriteFile(table.File, []byte(before+begin+want+end+after), 0o644))
		current = want
	}
	assert.Equal(t, want, current, "%s's %s table differs from the code: run %s, then review the diff", table.File, table.Name, table.Update)
	for _, row := range rows {
		for i, c := range row {
			assert.NotEmpty(t, c, "%s: the %s row's %q cell is empty: write it", table.File, row[0], table.Header[i])
		}
	}
}

// DeclaredConstants are the values of the string constants the package in
// dir declares, in declaration order, whose name and declared type keep
// selects (the type is nil for an untyped constant), read from the
// package's source: what a package lists nowhere else, such as core's
// FieldType constants.
func DeclaredConstants(t *testing.T, dir string, keep func(name string, typ ast.Expr) bool) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	require.NoError(t, err)
	fset := token.NewFileSet()
	var values []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		require.NoError(t, err)
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, ident := range vs.Names {
					if i >= len(vs.Values) || !keep(ident.Name, vs.Type) {
						continue
					}
					lit, ok := vs.Values[i].(*ast.BasicLit)
					require.True(t, ok && lit.Kind == token.STRING, "%s: constant %s is no string literal", name, ident.Name)
					s, err := strconv.Unquote(lit.Value)
					require.NoError(t, err)
					values = append(values, s)
				}
			}
		}
	}
	require.NotEmpty(t, values, "no constant of %s matches", dir)
	return values
}

func render(header []string, rows [][]string) string {
	var b strings.Builder
	b.WriteString("\n| " + strings.Join(header, " | ") + " |\n|")
	b.WriteString(strings.Repeat("---|", len(header)) + "\n")
	for _, row := range rows {
		b.WriteString("| " + strings.Join(row, " | ") + " |\n")
	}
	b.WriteString("\n")
	bString := b.String()
	return bString
}

// parseRows reads a region's body rows, by their first cell.
func parseRows(region string) Kept {
	rows := Kept{}
	for i, line := range strings.Split(strings.TrimSpace(region), "\n") {
		if i < 2 || !strings.HasPrefix(line, "|") {
			continue
		}
		cells := splitRow(line)
		if len(cells) > 0 {
			rows[cells[0]] = cells
		}
	}
	return rows
}

// splitRow splits a Markdown table row at the pipes outside code spans and
// not escaped.
func splitRow(line string) []string {
	line = strings.TrimSpace(line)
	line = strings.TrimPrefix(line, "|")
	line = strings.TrimSuffix(line, "|")
	var cells []string
	var cell strings.Builder
	inCode := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case c == '\\' && i+1 < len(line):
			cell.WriteByte(c)
			cell.WriteByte(line[i+1])
			i++
		case c == '`':
			inCode = !inCode
			cell.WriteByte(c)
		case c == '|' && !inCode:
			cells = append(cells, strings.TrimSpace(cell.String()))
			cell.Reset()
		default:
			cell.WriteByte(c)
		}
	}
	cells = append(cells, strings.TrimSpace(cell.String()))
	return cells
}
