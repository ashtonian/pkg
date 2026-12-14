package filter

import (
	"cmp"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
)

// SearchField describes a single field a search matches.
// It searches Column of Table, quoted by the dialect, unless Expr is set,
// as a FieldSchema does.
type SearchField struct {
	Name  string
	Table string
	// Column is the row column the field searches, set by schema generation
	// as FieldSchema.Column is.
	Column string
	// Expr is the searched SQL when it is not Column of Table (a column
	// mapper's or a computed column's), emitted as written.
	Expr string
}

// RowColumn returns the row column the field searches; "" for a computed
// expression that names none.
func (f SearchField) RowColumn() string { return f.Column }

func (f SearchField) sql(d Dialect) string {
	sql := columnSQL(d, f.Table, f.Column, f.Expr)
	return sql
}

// CheckSearchLanguage refuses lang unless it names a text search
// configuration, optionally schema-qualified: it is written into a string
// literal, so it is held to identifiers.
func CheckSearchLanguage(lang string) error {
	schema, name, qualified := strings.Cut(lang, ".")
	ok := core.IsIdentifier(lang)
	if qualified {
		ok = core.IsIdentifier(schema) && core.IsIdentifier(name)
	}
	if !ok {
		err := fmt.Errorf("search language %q is not a text search configuration name", lang)
		return err
	}
	return nil
}

// SearchMode is how a search matches its fields, as the schema document
// names it.
type SearchMode string

const (
	// SearchModeSubstring matches a row when one of its fields holds the
	// query as one string, each character compared lower-cased by Unicode's
	// simple mapping: the field matches the query, its LIKE metacharacters
	// escaped and wrapped in `%`, as `$ilike` matches (MatchLike), so LIKE's
	// metacharacters in the query match themselves. SQLite renders it as instr over quarry_fold, PostgreSQL
	// and CockroachDB as their `$ilike`.
	SearchModeSubstring SearchMode = "substring"
	// SearchModeLanguage matches stemmed words under a PostgreSQL text
	// search configuration, to_tsvector @@ plainto_tsquery, on PostgreSQL
	// and CockroachDB; SQLite has none (ErrUnsupportedDialect).
	SearchModeLanguage SearchMode = "language"
)

// SearchesLanguage reports whether d compiles stemmed full-text search
// (SearchModeLanguage); every dialect compiles substring search.
func SearchesLanguage(d Dialect) bool {
	ok := d.languageSearch()
	return ok
}

// SearchSchema is a resource's free-text search: the fields it matches and
// how.
type SearchSchema struct {
	Fields []SearchField
	// Language is the text search configuration of stemmed full-text
	// search (SearchModeLanguage), such as "english"; empty searches by
	// substring (SearchModeSubstring).
	Language string
	// Param is the query-string parameter the free-text search box binds
	// to: GeneratorOptions.SearchParam, defaulting to ParamSearch — the
	// parameter list handlers read.
	Param string
}

// Mode is how s matches: SearchModeLanguage when it has a Language,
// SearchModeSubstring otherwise.
func (s *SearchSchema) Mode() SearchMode {
	if s.Language != "" {
		return SearchModeLanguage
	}
	return SearchModeSubstring
}

// GenerateSearchSchema generates a SearchSchema from struct tags on type T.
// It searches by substring; set Language for stemmed full text.
func GenerateSearchSchema[T any](g *core.SchemaGenerator) (*SearchSchema, error) {
	t := reflect.TypeFor[T]()
	kind := t.Kind()
	if kind == reflect.Pointer {
		t = t.Elem()
	}
	searchSchema, err := generateSearchSchema(g, t)
	return searchSchema, err
}

func generateSearchSchema(g *core.SchemaGenerator, t reflect.Type) (*SearchSchema, error) {
	kind := t.Kind()
	if kind != reflect.Struct {
		err := fmt.Errorf("expected struct type, got %s", t.Kind())
		return nil, err
	}

	tableName, err := g.TableName(t)
	if err != nil {
		return nil, err
	}
	walk, err := g.StructFields(t)
	if err != nil {
		return nil, err
	}
	var fields []SearchField

	for field := range walk.Fields() {
		tags := field.Tags()
		if !tags.Quarry.Search {
			continue
		}
		fieldName := field.External()
		if fieldName == "" {
			continue
		}
		info, err := g.FieldType(field)
		if err != nil {
			err = fmt.Errorf("field %s: %w", field.GoName(), err)
			return nil, err
		}
		fieldType := info.Type
		if fieldType != core.FieldTypeString && !g.MapsColumns() {
			// Search matches the column's text; a document, an array or a
			// number has none, and the query would fail at run time. A
			// ColumnMapper owns its expression and may make one.
			err = fmt.Errorf("field %s: only string fields are searchable, not %s", field.GoName(), fieldType)
			return nil, err
		}
		if info.Enum != nil {
			// A label is a value, compared whole as a pattern filter is
			// not (enumOperators); a search would match parts of it.
			err = fmt.Errorf("field %s: a database enum field is not searchable; filter it by its labels", field.GoName())
			return nil, err
		}
		expr, err := g.MappedExpr(tableName, fieldName, fieldType, field.Tags().Column)
		if err != nil {
			err = fmt.Errorf("field %s: %w", field.GoName(), err)
			return nil, err
		}

		column, err := rowColumn(g, field, fieldName, expr)
		if err != nil {
			err = fmt.Errorf("field %s: %w", field.GoName(), err)
			return nil, err
		}
		fields = append(fields, SearchField{Name: fieldName, Table: tableName, Column: column, Expr: expr})
	}

	if len(fields) == 0 {
		return nil, nil
	}

	param := g.SearchParam()
	if param == "" {
		param = ParamSearch
	}
	searchSchema := &SearchSchema{Fields: fields, Param: param}
	return searchSchema, nil
}

// searchCondition is the generated SQL for a search: a WHERE-only
// predicate (it never reorders results, so keyset pagination stays stable).
type searchCondition struct {
	Where string
	Args  []any
}

// andSearch ANDs a free-text search onto a WHERE fragment, numbering the
// search's placeholders after args (themselves after offset earlier
// placeholders). The fragment is parenthesized, so one whose top level is an
// OR stays one operand; an empty fragment, no condition, leaves the search
// alone. An empty query, or a schema with no searchable fields, returns the
// fragment unchanged. Count, list and facet queries fold search through
// it, so all three describe the same population.
func andSearch(schema *SearchSchema, d Dialect, where string, args []any, offset int, query string) (string, []any, error) {
	sc, err := buildSearchCondition(schema, d, query, offset+len(args))
	if err != nil || sc == nil {
		return where, args, err
	}
	combined := append(slices.Clone(args), sc.Args...)
	trimmed := strings.TrimSpace(where)
	if trimmed == "" {
		return sc.Where, combined, nil
	}
	s := "((" + where + ") AND " + sc.Where + ")"
	return s, combined, nil
}

// CheckSearchQuery refuses a search term a list cannot take: text that is
// not valid UTF-8 or holds U+0000 (core.CheckText), or one longer than
// config's MaxPatternLength characters, which PostgreSQL and CockroachDB
// match as an `$ilike` pattern. Either is E2073 naming the search's
// parameter (schema's Param, else ParamSearch). A nil config is
// core.DefaultConfig.
func CheckSearchQuery(schema *SearchSchema, query string, config *core.ParserConfig) error {
	err := core.CheckText(query)
	if err == nil {
		err = checkPatternLength(query, config)
	}
	if err == nil {
		return nil
	}
	err = searchTermError(schema, err)
	return err
}

// searchTermError is the E2073 of a search term refused for cause, naming
// schema's parameter.
func searchTermError(schema *SearchSchema, cause error) error {
	param := ParamSearch
	if schema != nil {
		param = cmp.Or(schema.Param, ParamSearch)
	}
	err := core.NewError(ECodeValueTypeMismatch, fmt.Sprintf("search term: %v", cause),
		core.WithParameter(param), core.WithCause(cause))
	return err
}

// buildSearchCondition generates the dialect's SQL for a search. It returns
// nil when there is nothing to search.
func buildSearchCondition(schema *SearchSchema, dialect Dialect, query string, startParamIdx int) (*searchCondition, error) {
	if schema == nil || query == "" || len(schema.Fields) == 0 {
		return nil, nil
	}
	err := core.CheckText(query)
	if err != nil {
		err = searchTermError(schema, err)
		return nil, err
	}

	condition, err := dialect.search(schema, query, startParamIdx)
	return condition, err
}

// buildLanguageSearch matches the fields' text search vector against the
// query's, under the schema's Language, which is emitted into SQL and so
// held to a (schema-qualified) identifier.
func buildLanguageSearch(schema *SearchSchema, d Dialect, query string, startIdx int) (*searchCondition, error) {
	err := CheckSearchLanguage(schema.Language)
	if err != nil {
		return nil, err
	}
	var tsvParts []string
	for _, f := range schema.Fields {
		tsvParts = append(tsvParts, fmt.Sprintf("coalesce(%s, '')", f.sql(d)))
	}
	tsvExpr := fmt.Sprintf("to_tsvector('%s', %s)", schema.Language, strings.Join(tsvParts, " || ' ' || "))
	tsqExpr := fmt.Sprintf("plainto_tsquery('%s', %s)", schema.Language, d.Placeholder(startIdx+1))
	languageSearch := &searchCondition{
		Where: fmt.Sprintf("%s @@ %s", tsvExpr, tsqExpr),
		Args:  []any{query},
	}
	return languageSearch, nil
}

// substringPattern is the `$ilike` pattern a field matches under
// substring search (SearchModeSubstring): query escaped (EscapeLike), so
// "50%" matches its own text, between % signs.
func substringPattern(query string) string {
	pattern := "%" + EscapeLike(query) + "%"
	return pattern
}

// buildFoldedLikeSearch is substring search on PostgreSQL and CockroachDB:
// each field rendered as `$ilike` renders it (foldedLike) against
// substringPattern, ORed, so search folds case as the dialect's `$ilike`
// does.
func buildFoldedLikeSearch(schema *SearchSchema, d postgresFamily, query string, startIdx int) *searchCondition {
	pattern := substringPattern(query)
	var args []any
	bind := func(v any) string {
		args = append(args, v)
		ph := d.Placeholder(startIdx + len(args))
		return ph
	}
	var parts []string
	for _, f := range schema.Fields {
		parts = append(parts, d.foldedLike(f.sql(d), pattern, bind))
	}
	foldedLikeSearch := &searchCondition{
		Where: "(" + strings.Join(parts, " OR ") + ")",
		Args:  args,
	}
	return foldedLikeSearch
}

// buildFoldSearch is substring search on SQLite: the query, folded in Go
// (core.FoldText), found in each field folded by quarry_fold, which applies
// the same mapping, as MatchLike compares substringPattern; SQLite's lower()
// and LIKE fold ASCII alone. instr takes the query as text, so it has no
// metacharacters to escape.
func buildFoldSearch(schema *SearchSchema, d SQLiteDialect, query string, startIdx int) *searchCondition {
	folded := core.FoldText(query)
	var parts []string
	var args []any
	for i, f := range schema.Fields {
		ph := d.Placeholder(startIdx + i + 1)
		parts = append(parts, "instr("+d.fold(f.sql(d))+", "+ph+") > 0")
		args = append(args, folded)
	}
	foldSearch := &searchCondition{
		Where: "(" + strings.Join(parts, " OR ") + ")",
		Args:  args,
	}
	return foldSearch
}
