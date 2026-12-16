//go:build unit

package quarry_test

import (
	"cmp"
	"errors"
	"fmt"
	"go/ast"
	"go/doc"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/exchange"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/doctable"
	"github.com/ashtonian/pkg/quarry/patch"
)

// exampleMarker precedes a fenced block that shows what an example prints:
//
//	<!-- output of Example_jsonDocuments -->
//	<!-- output of quarrysql.Example_quickStart -->
//
// An example of this package is named alone, and one of a provider module's
// package by its directory first: an example that runs on a database is the
// provider's. The block is that example's Output under one elision rule:
// "…" stands for any run of characters, line breaks included, and nothing
// else is elided. The example's own Output comment is checked by go test,
// so a change to what the compiler prints fails the example, then the
// guide.
var exampleMarker = regexp.MustCompile(`^<!-- output of (?:(quarrysql|quarrypgx)\.)?(Example\w*) -->$`)

// compilerOutput is a line only compiler output holds: SQL, bound
// arguments' dialect labels, or a refused request's code.
var compilerOutput = regexp.MustCompile(`\b(SELECT|INSERT INTO|UPDATE|DELETE FROM|WHERE|SET)\b|^(postgres|sqlite)\b|\[E\d{4}\]`)

func TestGuideBlocksMatchTheirExamples(t *testing.T) {
	read := map[string]map[string]string{}
	examples := func(pkg string) (map[string]string, bool) {
		outputs, ok := read[pkg]
		if !ok {
			outputs = exampleOutputs(t, pkg)
			read[pkg] = outputs
		}
		matched := outputs != nil
		return outputs, matched
	}
	guides, err := filepath.Glob(filepath.Join("docs", "*.md"))
	require.NoError(t, err)
	for _, guide := range append([]string{"README.md"}, guides...) {
		raw, err := os.ReadFile(guide)
		require.NoError(t, err)
		for _, problem := range guideProblems(string(raw), examples) {
			t.Errorf("%s:%s", guide, problem)
		}
	}
}

// guideProblems are a guide's blocks that show compiler output without
// naming an example, name an example its package lacks, or are not its
// output. examples returns the Output of a package's examples by name ("" is
// this package), and false for a provider package whose module is not
// beside this one, as in this module's archive: its blocks are not checked.
func guideProblems(doc string, examples func(pkg string) (map[string]string, bool)) []string {
	var problems []string
	for _, b := range fencedBlocks(doc) {
		if b.example == "" {
			if b.lang != "go" && compilerOutput.MatchString(b.body) {
				problems = append(problems, fmt.Sprintf("%d: a block showing compiler output names no example: precede it with <!-- output of ExampleName -->", b.line))
			}
			continue
		}
		outputs, beside := examples(b.pkg)
		if !beside {
			continue
		}
		output, ok := outputs[b.example]
		if !ok {
			problems = append(problems, fmt.Sprintf("%d: %s is no example of %s with an Output comment", b.line, b.example, cmp.Or(b.pkg, "this package")))
			continue
		}
		p := elided(b.body)
		if !p.MatchString(output) {
			problems = append(problems, fmt.Sprintf("%d: the block is not %s's output, with … for any run of characters; the example prints:\n%s", b.line, b.example, output))
		}
	}
	return problems
}

func TestGuideProblems(t *testing.T) {
	outputs := map[string]string{"Example_x": "{\"a\":1}\npostgres WHERE (a = $1) ORDER BY id [1]\nsqlite   WHERE (a = ?1) ORDER BY id [1]"}
	examples := func(pkg string) (map[string]string, bool) {
		switch pkg {
		case "":
			return outputs, true
		case "quarrysql":
			provider := map[string]string{"Example_quickStart": "d1 switch"}
			return provider, true
		}
		return nil, false
	}
	pinned := func(body string) string {
		pinned := "Text.\n\n<!-- output of Example_x -->\n```text\n" + body + "\n```\n"
		return pinned
	}
	tests := []struct {
		name     string
		doc      string
		problems int
	}{
		{"the whole output", pinned("{\"a\":1}\npostgres WHERE (a = $1) ORDER BY id [1]\nsqlite   WHERE (a = ?1) ORDER BY id [1]"), 0},
		{"an elision within a line", pinned("{\"a\":1}\npostgres WHERE (a = $1) … [1]\nsqlite   WHERE (a = ?1) … [1]"), 0},
		{"an elision across lines", pinned("{\"a\":1}\npostgres WHERE (a = $1) …"), 0},
		{"trailing spaces", pinned("{\"a\":1}  \npostgres … [1]\t"), 0},
		{"a block that stops short", pinned("{\"a\":1}\npostgres WHERE (a = $1) ORDER BY id [1]"), 1},
		{"a block that starts late", pinned("postgres WHERE (a = $1) …"), 1},
		{"a changed character", pinned("{\"a\":1}\npostgres WHERE (a = $2) …"), 1},
		{"metacharacters are literal", pinned("{.\"a\":1}\npostgres WHERE (a = $1) …"), 1},
		{"an example the package lacks", "<!-- output of Example_y -->\n```text\nx\n```\n", 1},
		{"a provider's example", "<!-- output of quarrysql.Example_quickStart -->\n```text\nd1 switch\n```\n", 0},
		{"a provider's example it lacks", "<!-- output of quarrysql.Example_y -->\n```text\nd1 switch\n```\n", 1},
		{"a provider module not beside this one", "<!-- output of quarrypgx.Example_y -->\n```text\nx\n```\n", 0},
		{"a package that is no provider's", "<!-- output of core.Example_x -->\n```text\nWHERE x\n```\n", 1},
		{"compiler output with no marker", "```text\npostgres WHERE (a = $1)\n```\n", 1},
		{"a marker a line away from its block", "<!-- output of Example_x -->\n\n```sql\nSELECT 1\n```\n", 1},
		{"a refused request with no marker", "```text\n[E2071] field 'x' is not filterable\n```\n", 1},
		{"Go code is not output", "```go\nq := `SELECT 1 WHERE x`\n```\n", 0},
		{"requests are not output", "```text\n{\"tags\":{\"$some\":{}}}\n```\n", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Len(t, guideProblems(tt.doc, examples), tt.problems)
		})
	}
}

type fencedBlock struct {
	line    int // of the opening fence, 1-based
	lang    string
	pkg     string // the example's package: "" for this one
	example string
	body    string
}

// fencedBlocks are a Markdown file's fenced code blocks, each with the
// example the line before its fence names.
func fencedBlocks(doc string) []fencedBlock {
	lines := strings.Split(doc, "\n")
	var blocks []fencedBlock
	for i := 0; i < len(lines); i++ {
		fence, ok := strings.CutPrefix(lines[i], "```")
		if !ok {
			continue
		}
		b := fencedBlock{line: i + 1, lang: strings.TrimSpace(fence)}
		if i > 0 {
			m := exampleMarker.FindStringSubmatch(lines[i-1])
			if m != nil {
				b.pkg, b.example = m[1], m[2]
			}
		}
		var body []string
		for i++; i < len(lines) && !strings.HasPrefix(lines[i], "```"); i++ {
			body = append(body, lines[i])
		}
		b.body = strings.Join(body, "\n")
		blocks = append(blocks, b)
	}
	return blocks
}

// elided is the pattern a block's text stands for: itself, each "…" any run
// of characters. Trailing spaces are not compared, as go test compares an
// example's output.
func elided(block string) *regexp.Regexp {
	parts := strings.Split(trimLines(block), "…")
	for i, p := range parts {
		parts[i] = regexp.QuoteMeta(p)
	}
	p := regexp.MustCompile(`\A` + strings.Join(parts, `(?s:.*?)`) + `\z`)
	return p
}

func trimLines(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	joined := strings.Join(lines, "\n")
	return joined
}

// The statements the package documentation opens with are those of the
// example it names, which go test runs, so they compile and work as
// written.
func TestPackageDoc_ShowsItsExamplesStatements(t *testing.T) {
	example, err := os.ReadFile(filepath.Join("quarrysql", "example_test.go"))
	if errors.Is(err, fs.ErrNotExist) {
		t.Skip("quarrysql is a module of its own, in the repository beside this one; a module archive does not carry it")
	}
	require.NoError(t, err)
	_, body, found := strings.Cut(string(example), "func Example_configuredProvider() {")
	require.True(t, found)
	written := map[string]bool{}
	for line := range strings.Lines(body) {
		statement := strings.TrimSpace(line)
		written[statement] = true
	}

	text, err := os.ReadFile("doc.go")
	require.NoError(t, err)
	_, section, found := strings.Cut(string(text), "// # Provider and Resource")
	require.True(t, found)
	section, _, found = strings.Cut(section, "// # ")
	require.True(t, found)
	shown := 0
	for line := range strings.Lines(section) {
		statement, code := strings.CutPrefix(strings.TrimSpace(line), "//\t")
		if !code {
			continue
		}
		shown++
		assert.True(t, written[statement], "doc.go shows %q, which quarrysql's Example_configuredProvider does not run", statement)
	}
	assert.NotZero(t, shown)
}

// exampleOutputs are the Output comments of the examples of pkg ("" for
// this package), by function name, as go test reads them; nil when pkg's
// directory is not beside this module.
func exampleOutputs(t *testing.T, pkg string) map[string]string {
	t.Helper()
	dir := cmp.Or(pkg, ".")
	_, err := os.Stat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	require.NoError(t, err)
	names, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	require.NoError(t, err)
	fset := token.NewFileSet()
	var files []*ast.File
	for _, name := range names {
		f, err := parser.ParseFile(fset, name, nil, parser.ParseComments)
		require.NoError(t, err)
		files = append(files, f)
	}
	outputs := map[string]string{}
	for _, ex := range doc.Examples(files...) {
		if !ex.EmptyOutput && ex.Output != "" {
			outputs["Example"+ex.Name] = trimLines(ex.Output)
		}
	}
	return outputs
}

// docTablesUpdate is the command that rewrites the guides' tables
// TestDocTables renders, as each table's opening line names it.
const docTablesUpdate = "go test -tags=unit -run TestDocTables -update"

// TestDocTables holds the guides' tables that this package's code
// determines to it (doctable.Table).
func TestDocTables(t *testing.T) {
	tables := []doctable.Table{
		{File: "docs/queries.md", Name: "operators", Header: []string{"Type", "Operators", "Default when `filter_ops` is omitted", "As the key"}, Rows: operatorRows},
		{File: "docs/patches.md", Name: "patch-operations", Header: []string{"Type", "Default operations"}, Rows: patchOperationRows},
		{File: "docs/schema-configuration.md", Name: "parser-options", Header: []string{"Option", "Type", "Default", "Description"}, Rows: parserOptionRows},
		{File: "docs/http-errors.md", Name: "error-codes", Header: []string{"Code", "HTTP", "Meaning"}, Rows: errorCodeRows},
		{File: "docs/grammar-mapping.md", Name: "mapping-operators", Header: []string{"Operator", "Flat parameter", "PostgREST", "django-filter", "ent", "sqlc"}, Rows: mappingOperatorRows},
		{File: "docs/grammar-mapping.md", Name: "mapping-list-parameters", Header: []string{"Parameter", "PostgREST", "django-filter and DRF", "ent", "sqlc"}, Rows: mappingListParameterRows},
		{File: "docs/grammar-mapping.md", Name: "mapping-patch-operations", Header: []string{"Operation", "quarry", "PostgREST", "DRF", "ent", "sqlc"}, Rows: mappingPatchOperationRows},
	}
	for _, table := range tables {
		t.Run(table.Name, func(t *testing.T) {
			table.Update = docTablesUpdate
			doctable.Check(t, table, *updateRendered)
		})
	}
}

// operatorRows is a row per field type: the operators it may declare,
// those a bare quarry:"filter" field gets, and those a key column of the
// type takes.
func operatorRows(t *testing.T, kept doctable.Kept) [][]string {
	defaults := filter.DefaultFilterOps()
	var rows [][]string
	for _, ft := range fieldTypes(t) {
		key := "not a key"
		if core.IsKeyType(ft) {
			key = words(filter.KeyOperators(core.TypeInfo{Type: ft}))
		}
		rows = append(rows, []string{string(ft), words(filter.OperatorsFor(ft, false)), words(defaults[ft]), key})
		// The relation row says a relation compares its target's key with
		// the key type's operators but $contains.
		withoutContains := slices.DeleteFunc(filter.OperatorsFor(ft, false), func(op filter.FilterOperator) bool {
			del := op == filter.OpContains
			return del
		})
		assert.Equal(t, withoutContains, filter.OperatorsFor(ft, true), "relation operators on a %s key", ft)
	}
	schema, err := filter.GenerateFilterSchema[docRelationOwner](core.NewSchemaGenerator())
	require.NoError(t, err)
	level, ok := schema.RequestField("level")
	require.True(t, ok)
	levelKey := core.TypeInfo{Type: level.DataType, Enum: level.Enum}
	rows = append(rows, []string{"string, `storage:\"enum\"`", words(filter.FieldOperators(level)), words(level.AllowedOperators), words(filter.KeyOperators(levelKey))})
	tags, ok := schema.RequestField("tags")
	require.True(t, ok)
	rows = append(rows, []string{"relation", kept.Cell("relation", 1), words(tags.AllowedOperators), "not a key"})
	return rows
}

// patchOperationRows is a row per field type: the operations a bare
// quarry:"patch" field gets.
func patchOperationRows(t *testing.T, _ doctable.Kept) [][]string {
	defaults := patch.DefaultPatchOps()
	var rows [][]string
	for _, ft := range fieldTypes(t) {
		rows = append(rows, []string{string(ft), words(defaults[ft])})
	}
	schema, err := patch.GeneratePatchSchema[docRelationOwner](core.NewSchemaGenerator())
	require.NoError(t, err)
	tags, ok := schema.Path("/tags")
	require.True(t, ok)
	rows = append(rows, []string{"relation", words(tags.AllowedOps) + " (junction rows)"})
	return rows
}

// docRelationOwner has a relation the operator tables read their relation
// row from, and a database enum the operators table reads its row from.
type docRelationOwner struct {
	ID    string   `json:"id"    db:"id"`
	Tags  []string `json:"tags"  db:"-" quarry:"filter,patch" relation:"owner_tags,owner_id,tag_id"`
	Level string   `json:"level" db:"level" quarry:"filter" storage:"enum" enum:"low,high"`
}

// parserOption is a row of the parser options table: the option, and the
// option applied to a value, by which the test finds the field it sets.
type parserOption struct {
	cell string
	fn   any
	set  core.Option
}

var parserOptions = []parserOption{
	{"`WithMaxDepth(n)`", core.WithMaxDepth, core.WithMaxDepth(7)},
	{"`WithMaxCost(n)`", core.WithMaxCost, core.WithMaxCost(7)},
	{"`WithMaxInputSize(n)`", core.WithMaxInputSize, core.WithMaxInputSize(7)},
	{"`WithMaxListBodySize(n)`", core.WithMaxListBodySize, core.WithMaxListBodySize(7)},
	{"`WithMaxConditions(n)`", core.WithMaxConditions, core.WithMaxConditions(7)},
	{"`WithMaxArraySize(n)`", core.WithMaxArraySize, core.WithMaxArraySize(7)},
	{"`WithMaxDocumentDepth(n)`", core.WithMaxDocumentDepth, core.WithMaxDocumentDepth(7)},
	{"`WithMaxPatternLength(n)`", core.WithMaxPatternLength, core.WithMaxPatternLength(7)},
	{"`WithMaxPatchCopyBytes(n)`", core.WithMaxPatchCopyBytes, core.WithMaxPatchCopyBytes(7)},
	{"`WithJSONDecoder(d)`", core.WithJSONDecoder, core.WithJSONDecoder(core.StdlibJSON{})},
	{"`WithGeneratorOptions(o...)`", core.WithGeneratorOptions, core.WithGeneratorOptions(core.WithSQLTableName("t"))},
}

// parserOptionRows is a row per Option: its parameter's type, and the
// default DefaultConfig holds for a limit. The other defaults are fallbacks
// a nil field selects, described in prose.
func parserOptionRows(t *testing.T, kept doctable.Kept) [][]string {
	def := reflect.ValueOf(*core.DefaultConfig())
	configType := def.Type()
	setBy := map[string]string{}
	var rows [][]string
	for _, o := range parserOptions {
		var cfg core.ParserConfig
		o.set(&cfg)
		v := reflect.ValueOf(cfg)
		var fields []string
		for i := range configType.NumField() {
			field := v.Field(i)
			if !field.IsZero() {
				fields = append(fields, configType.Field(i).Name)
			}
		}
		require.Len(t, fields, 1, "%s sets one ParserConfig field", o.cell)
		field := fields[0]
		require.NotContains(t, setBy, field, "%s and %s both set %s", setBy[field], o.cell, field)
		setBy[field] = o.cell

		value := def.FieldByName(field)
		var dflt string
		switch {
		case value.CanInt() && value.Int() != 0:
			dflt = fmt.Sprintf("`%d`", value.Int())
		case value.CanInt() && field == "MaxListBodySize":
			cfg := core.DefaultConfig()
			unlimited := &core.ParserConfig{MaxInputSize: 0}
			dflt = fmt.Sprintf("`0`: derived, `MaxInputSize` + `%d` (`%d` at the default input size), or `%d` when `MaxInputSize` is unlimited",
				cfg.ListBodyLimit()-cfg.MaxInputSize, cfg.ListBodyLimit(), unlimited.ListBodyLimit())
		case value.IsZero():
			dflt = kept.Cell(o.cell, 2)
		default:
			t.Fatalf("DefaultConfig sets %s: render its default", field)
		}
		rows = append(rows, []string{o.cell, parameterType(reflect.TypeOf(o.fn)), dflt, kept.Cell(o.cell, 3)})
	}
	for i := range configType.NumField() {
		f := configType.Field(i)
		// A resource's clock is Bind's (WithClock), so no Option sets it.
		if f.IsExported() && f.Name != "Clock" {
			assert.Contains(t, setBy, f.Name, "no row's option sets ParserConfig.%s", f.Name)
		}
	}
	return rows
}

// parameterType is an option's parameter type as the table writes it: a
// basic type bare, any other in code, core's types unqualified.
func parameterType(fn reflect.Type) string {
	p := fn.In(0)
	if fn.IsVariadic() {
		s := "`..." + strings.TrimPrefix(p.Elem().String(), "core.") + "`"
		return s
	}
	matched := p.PkgPath() == "" && p.Kind() <= reflect.Complex128
	if matched {
		pString := p.String()
		return pString
	}
	s := "`" + strings.TrimPrefix(p.String(), "core.") + "`"
	return s
}

// errorCodeRows is a row per code: its HTTP status, and its meaning in
// prose, starting from the code's default message.
func errorCodeRows(_ *testing.T, kept doctable.Kept) [][]string {
	var rows [][]string
	for _, c := range quarry.Codes() {
		meaning := kept.Cell(c.String(), 2)
		if meaning == "" {
			r, size := utf8.DecodeRuneInString(c.ErrorMessage())
			meaning = string(unicode.ToUpper(r)) + c.ErrorMessage()[size:]
		}
		rows = append(rows, []string{c.String(), strconv.Itoa(exchange.Status(c)), meaning})
	}
	return rows
}

// mappingOperatorRows is a row per operator of the filter grammar: its flat
// parameter, and its counterparts in prose.
func mappingOperatorRows(_ *testing.T, kept doctable.Kept) [][]string {
	var rows [][]string
	for _, op := range grammarOperators() {
		key := "`$" + string(op) + "`"
		rows = append(rows, []string{key, flatParameter(op), kept.Cell(key, 2), kept.Cell(key, 3), kept.Cell(key, 4), kept.Cell(key, 5)})
	}
	return rows
}

// grammarOperators are the operators the filter grammar reads, in the order
// its vocabulary is documented (filter.OperatorKeys): those a field may
// declare, then the relation predicates and the logical operators.
func grammarOperators() []filter.FilterOperator {
	keys := filter.OperatorKeys()
	ops := make([]filter.FilterOperator, len(keys))
	for i, key := range keys {
		ops[i] = filter.FilterOperator(strings.TrimPrefix(key, "$"))
	}
	return ops
}

// flatParameter is the query parameter that filters a field f with op. A
// bare field name is equality; any other operator with a flat form is the
// name followed by "_" and the operator's name, the suffix FlatParamFields
// strips to find the field.
func flatParameter(op filter.FilterOperator) string {
	if op == filter.OpEq {
		return "`f`"
	}
	param := "f_" + string(op)
	flatParamFields := filter.FlatParamFields(param)
	if slices.Contains(flatParamFields, "f") {
		parameter := "`" + param + "`"
		return parameter
	}
	return "—"
}

// mappingListParameterRows is a row per list request parameter
// (filter.Param*), with its counterparts in prose.
func mappingListParameterRows(t *testing.T, kept doctable.Kept) [][]string {
	var rows [][]string
	for _, name := range doctable.DeclaredConstants(t, "filter", func(name string, _ ast.Expr) bool {
		keep := strings.HasPrefix(name, "Param")
		return keep
	}) {
		require.True(t, filter.IsListParam(name), "filter.Param* %q is no list parameter", name)
		key := "`" + name + "`"
		rows = append(rows, []string{key, kept.Cell(key, 1), kept.Cell(key, 2), kept.Cell(key, 3), kept.Cell(key, 4)})
	}
	return rows
}

// mappingPatchOperationRows is a row per patch operation, with what it does
// in quarry and its counterparts in prose.
func mappingPatchOperationRows(_ *testing.T, kept doctable.Kept) [][]string {
	var rows [][]string
	for _, op := range patch.Ops() {
		key := "`" + string(op) + "`"
		rows = append(rows, []string{key, kept.Cell(key, 1), kept.Cell(key, 2), kept.Cell(key, 3), kept.Cell(key, 4), kept.Cell(key, 5)})
	}
	return rows
}

// fieldTypes are core's FieldType constants in declaration order: core lists
// them nowhere else.
func fieldTypes(t *testing.T) []core.FieldType {
	var types []core.FieldType
	for _, s := range doctable.DeclaredConstants(t, "core", func(_ string, typ ast.Expr) bool {
		ident, ok := typ.(*ast.Ident)
		keep := ok && ident.Name == "FieldType"
		return keep
	}) {
		types = append(types, core.FieldType(s))
	}
	return types
}

// words is a list of operators as the tables write it, "none" for none.
func words[S ~string](ops []S) string {
	if len(ops) == 0 {
		return "none"
	}
	out := make([]string, len(ops))
	for i, op := range ops {
		out[i] = string(op)
	}
	joined := strings.Join(out, " ")
	return joined
}
