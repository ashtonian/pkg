// Package sqlwrite is the SQL quarry's writes render whose form differs
// between databases: a patch's SET clause, its change predicate and its
// preconditions, the rows a membership insert pairs, and the rows an
// insert writes. patch and the root's statement plans consume it; the
// quarry/filter dialects implement it beside their read-side SQL
// (filter.Dialect). It is internal so that write SQL is no part of
// filter.Dialect's or patch's exported contract: an application composes
// writes through patch.BuildPatchSQL and the relation renderers, which
// take a filter.Dialect.
package sqlwrite

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
)

// Every quarry/filter dialect renders write SQL; Of relies on it.
var (
	_ Dialect = filter.PostgresDialect{}
	_ Dialect = filter.CockroachDialect{}
	_ Dialect = filter.SQLiteDialect{}
)

// Dialect is a filter.Dialect with the SQL a write renders: one method per
// piece of write SQL whose form differs between databases. patch decides
// what a patch writes; the dialect decides how its database spells it, so
// a new provider is one type in quarry/filter and patch names no
// database. PostgreSQL writes over jsonb and native arrays, SQLite over
// JSON text.
//
// Every method that binds takes bind, which appends one argument and
// returns its placeholder; a method binds in the order its SQL reads, so
// SQL text and arguments are built together and cannot disagree. A member
// is a JSON Pointer's tokens below the column, each an object member's
// name, never an array index, and valid UTF-8 without U+0000, which
// neither database holds in text: patch.ParsePatch refuses a path holding
// it as E2075 (core.CheckText). doc is the expression MemberDocument
// renders, or one SetMember or RemoveMember returned for it.
//
// A method refuses what its database cannot write or test with a
// *core.Error whose Code is core.CodeOpNotSQLCompilable and whose Message
// says why: patch.BuildPatchSQL reports it as the operation's E2070,
// naming its path, so the patch can be applied with
// patch.ApplyValidatedPatch instead. Any other error is a failure to
// render the statement.
type Dialect interface {
	filter.Dialect

	// AssignedParam is param, the placeholder of a value written whole to
	// column of table (patch.WithTable; "" when unnamed), as the database
	// must be told it is typed to take it: the dialect a catalog types
	// casts what its database types otherwise (filter.Dialect.WithCatalog),
	// and refuses a table its catalog lacks, "" included, with an error
	// wrapping core.ErrCatalogUnchecked; any other dialect returns param.
	AssignedParam(table, column, param string) (string, error)

	// AssignedValue is value, written whole to column of table (patch.WithTable;
	// "" when unnamed), as AssignedParam's parameter binds it: MarshalValue's,
	// but the text a type that writes itself gives as bytes is a string where
	// the dialect's catalog declares the column json, jsonb or one of text,
	// since a driver writes bytes as it would to a column of bytes wherever it
	// is not told the parameter's type.
	AssignedValue(table, column string, value any, t core.TypeInfo) (any, error)

	// AssignedDocument is what the SET clause assigns column of table
	// (patch.WithTable; "" when unnamed), written in place: doc is the
	// finished document or array, of type t, that MergePatch, ArrayAppend or
	// the member methods built. A database that holds a document as text
	// stores the one text of its value, the form MarshalValue writes; one
	// that holds it by value returns doc, in the column's own type where the
	// dialect's catalog (filter.Dialect.WithCatalog) declares it another than
	// the methods build.
	AssignedDocument(table, column, doc string, t core.TypeInfo) string

	// ChangedCondition is the null-safe condition, one operand a caller
	// may AND or OR, that column, written whole, set to expr reads back
	// other than it does; t is the column's type and declared storage as
	// the patch's path declares them. expr is never the NULL literal. A
	// false "changed" costs a write, a false "unchanged" drops one, so a
	// type whose equality is coarser than what a read returns compares by
	// that.
	ChangedCondition(column, expr string, t core.TypeInfo) (string, error)
	// ChangedDocumentCondition is ChangedCondition for a JSON document
	// column whose members the patch writes over the stored document:
	// doc is the document MergePatch built, or the member methods from
	// MemberDocument's, so it has the type MemberDocument reads the column
	// as, whatever JSON type, or text, the column is declared.
	ChangedDocumentCondition(column, doc string) (string, error)

	// MergePatch merges the RFC 7396 patch object into the JSON document
	// column doc, read as MemberDocument reads it, whatever JSON type, or
	// text, the column is: patch members replace, nested objects merge,
	// nulls delete, and a target that is not an object, NULL included,
	// merges as {} (RFC 7396 §2).
	MergePatch(doc string, patch map[string]any, bind func(any) string) (string, error)

	// ArrayAppend appends element, a value of the array's element type t,
	// to the native array expression array, a NULL array as an empty one,
	// so the first append to a fresh column yields a one-element array.
	// array is column of table, or appends to it already rendered
	// (patch.WithTable; table "" when unnamed), so a dialect typed by its
	// database's catalog appends as the column's type takes it, and
	// refuses a table its catalog lacks as AssignedParam does.
	ArrayAppend(table, column, array string, element any, t core.TypeInfo, bind func(any) string) (string, error)

	// MemberDocument is the JSON document column expression expr holds,
	// as the member methods read and write it.
	MemberDocument(expr string) (string, error)
	// SetMember sets member of doc to value, a JSON text, whether or not
	// the member exists; its parent must be an object, which a
	// precondition holds the row to (IsObject).
	SetMember(doc string, member []string, value json.RawMessage, bind func(any) string) (string, error)
	// RemoveMember removes member from doc.
	RemoveMember(doc string, member []string, bind func(any) string) (string, error)
	// HasMember is true of a row whose doc holds member, and never NULL.
	HasMember(doc string, member []string, bind func(any) string) (string, error)
	// IsObject is true of a row whose doc's member, or doc itself when
	// member is empty, is an object, and never NULL.
	IsObject(doc string, member []string, bind func(any) string) (string, error)
	// DropEmptyMember is doc without member where member is an empty
	// object or an empty array, and doc otherwise: a map or a list a patch
	// may leave empty that its document's type leaves out when it is empty.
	// It reads doc once, however long the merge or the member writes that
	// built it.
	DropEmptyMember(doc string, member []string, bind func(any) string) (string, error)

	// MonotonicStamp is the expression that stamps column, a timestamp
	// column's quoted name, with the later of bound, the stamp's time as
	// the column takes it (AssignedParam), and the stamp the row holds
	// plus step; bound for a row that holds NULL. step is a positive whole
	// number of microseconds (patch.WithMonotonicTimestamp).
	MonotonicStamp(column, bound string, step time.Duration) (string, error)

	// RelationRows renders the rows an insert into rel.JoinTable selects
	// when no target table holds the values: owners, keys of
	// rel.SourceColumns, crossed with values, keys of rel.TargetColumns,
	// each set bound as one parameter whatever its size, and each key read
	// back as its column's type. tenant, when not nil, is the tenant of
	// rel.TenantColumn every pair is written for. The result names what
	// the select list writes each column from, which the statement repeats
	// (core.PairRows), and the conditions the statement's own are ANDed
	// after.
	RelationRows(rel *core.RelationSchema, owners, values []core.Key, tenant *core.PairTenant, bind func(any) string) (core.PairRows, error)
	// RelationPairRows renders the rows an insert into rel.JoinTable
	// selects for pairs, each a key of rel.SourceColumns followed by one of
	// rel.TargetColumns, bound as one set whatever its size, as
	// RelationRows renders its own: the pairs of owners that each relate
	// their own targets, which a create writes.
	RelationPairRows(rel *core.RelationSchema, pairs []core.Key, tenant *core.PairTenant, bind func(any) string) (core.PairRows, error)

	// InsertRows renders what an INSERT INTO table (columns, then a
	// column per exprs) writes: rows, each a value per column of the type
	// types names, in its storage form (core.StorageValue, as a patch
	// writes it), then exprs, expressions the database evaluates for every
	// row alike (the server's trusted SQL, such as NOW()), as a SELECT
	// reading one bound document (PostgreSQL, CockroachDB), whose text
	// names the columns alone, or a VALUES list of a parameter per value
	// (SQLite).
	InsertRows(table string, columns []string, types []core.TypeInfo, rows [][]any, exprs []string, bind func(any) string) (string, error)
	// InsertParams is how many parameters InsertRows binds for rows rows
	// of columns columns.
	InsertParams(columns, rows int) int
	// ReturnsInsertOrder reports whether the database's RETURNING reports
	// the rows in the order InsertRows lists them, which an insert whose
	// keys the database fills relies on to tell its rows apart.
	ReturnsInsertOrder() bool
}

// Of is d with its write SQL. Every quarry/filter dialect renders it, so
// only a nil d is refused.
func Of(d filter.Dialect) (Dialect, error) {
	if d == nil {
		err := errors.New("quarry: no SQL dialect to render a write for")
		return nil, err
	}
	w, ok := d.(Dialect)
	if !ok {
		err := fmt.Errorf("quarry: dialect %s renders no write SQL", gowalker.TypeText(reflect.TypeOf(d)))
		return nil, err
	}
	return w, nil
}
