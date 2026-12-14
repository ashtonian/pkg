package patch

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/dialect"
)

// PatchSQLResult holds the generated SQL SET clause and arguments.
type PatchSQLResult struct {
	// SetClause is the comma-separated `"col" = $N` fragment ready to drop
	// into UPDATE … SET, each column quoted by the dialect. Empty when the
	// patch only touches relation fields (junction-only patches).
	SetClause string

	// Assignments are the same SET expressions before comma-separated rendering.
	// Expressions share Args and its placeholder numbering.
	Assignments []ColumnAssignment

	// Args are the bound values for SetClause placeholders, in $N order.
	Args []any

	// ParamCount is the number of placeholders SetClause and Precondition
	// consume. Callers append filter params starting at startParam +
	// ParamCount.
	ParamCount int

	// Precondition, set when the patch writes a member of a JSON document
	// (an add, replace or remove below a field), is true for a row whose
	// stored documents hold what RFC 6902 needs to apply those operations:
	// each member a replace or a remove names, and each object an add sets
	// a member of, where the patch's earlier operations do not settle it.
	// The UPDATE must AND it into its WHERE: SetClause sets a member
	// whether or not it exists, and its placeholders, which Args binds and
	// ParamCount counts, appear nowhere else. A target row it is false for
	// is one the patch does not apply to; Preconditions says which
	// operation fails there (RenderPreconditions).
	Precondition  string
	Preconditions []Precondition

	// ChangePredicate, rendered with WithChangePredicate, is true for a row
	// the SET clause's patch columns would change: a parenthesized OR of
	// null-safe comparisons of each column with the expression it is set to,
	// over the SET clause's own placeholders and no arguments of its own. It
	// leaves out the auto-timestamp and increments, so ANDed into an UPDATE's
	// WHERE it keeps them from moving on a row the patch leaves as it is.
	// Empty when SetClause is.
	ChangePredicate string

	// Empty is true when neither the column SET clause nor any relation
	// op produced output — the caller can short-circuit with no DB writes.
	Empty bool

	// RelationOps holds parsed-but-unrendered junction operations
	// extracted from the patch. The repository decorator
	// runs these alongside the owner UPDATE in a single transaction:
	// the UPDATE runs first (or is skipped when SetClause is empty),
	// then for each RelationOp the decorator emits a junction
	// DELETE / INSERT bound to the affected owner PKs returned by the
	// UPDATE … RETURNING clause.
	RelationOps []RelationPatchOp
}

// ColumnAssignment is one canonical folded column expression.
type ColumnAssignment struct {
	// Column is the column's name, unquoted; Expression reads the stored
	// column, where it does, quoted and unqualified, so it is the target's
	// own in an UPDATE of one table.
	Column, Expression string
}

// RelationVerb identifies how a relation patch op modifies junction
// membership. The wire-level op name (PatchOpReplace etc.)
// maps 1:1 to a verb at parse time.
type RelationVerb string

const (
	// RelationVerbReplace is full-diff: the relation becomes exactly the
	// supplied set. Implemented as a junction DELETE for rows whose
	// target is not in the new set, followed by an INSERT … ON CONFLICT
	// DO NOTHING for the supplied targets.
	RelationVerbReplace RelationVerb = "replace"
	// RelationVerbAdd unions the supplied targets into the existing set
	// (junction INSERT … ON CONFLICT DO NOTHING).
	RelationVerbAdd RelationVerb = "add"
	// RelationVerbRemove subtracts the supplied targets from the set
	// (junction DELETE WHERE target IN (…)).
	RelationVerbRemove RelationVerb = "remove"
)

// RelationPatchOp is a parsed junction-membership change extracted from
// a JSON Patch document. The repository decorator binds these to the
// owner PKs returned by the owner UPDATE and emits the junction SQL
// inside the same transaction.
type RelationPatchOp struct {
	// Field is the filter-API field name that the patch path resolved
	// to (e.g. "tags" for path "/tags"). Used for error messages and
	// audit logs.
	Field string

	// Schema is the junction descriptor (junction table, source/target
	// columns, optional tenant column).
	Schema *core.RelationSchema

	// Verb is the membership change verb derived from the wire op.
	Verb RelationVerb

	// Values is the list of target IDs the verb applies to: a value per
	// key of a one-column target key, a core.Key per key of a longer one.
	// Empty is valid for RelationVerbReplace (clears the relation) but not
	// for add / remove.
	Values []any
}

// PatchSQLOption configures BuildPatchSQL behavior.
type PatchSQLOption func(*patchSQLConfig)

type patchSQLConfig struct {
	startParam int
	table      string
	// sets are the columns the update writes as its own change, in the
	// order they were named.
	sets []setOption
	// stamps are the stamped columns, in the order they were named.
	stamps          []stampOption
	increments      []string
	timeFunc        func() time.Time
	changePredicate bool
}

// stampOption is a column a stamp option stamps: with at when fixed
// (WithAutoTimestampAt), with the later of at and the stored stamp plus
// step when monotonic (WithMonotonicTimestamp), with sql when it is set
// (WithAutoTimestampSQL), and otherwise with the configuration's clock
// (WithAutoTimestamp).
type stampOption struct {
	column, sql string
	at          time.Time
	fixed       bool
	monotonic   bool
	step        time.Duration
}

// setOption is a column the update writes as its own change: to NULL
// when null (WithSetNull), else to at (WithSetTimestamp).
type setOption struct {
	column string
	at     time.Time
	null   bool
}

// schema is the path schema the change predicate compares a set as: a
// timestamp, or NULL, which needs none.
func (s setOption) schema() *PathSchema {
	if s.null {
		return nil
	}
	schema := &PathSchema{DataType: core.FieldTypeTimestamp}
	return schema
}

// stored is the value a store writes the set as: the canonical timestamp
// text a stamp is written as (core.FormatTimestamp), or nil for NULL.
func (s setOption) stored() any {
	if s.null {
		return nil
	}
	stored := core.FormatTimestamp(s.at)
	return stored
}

// WithStartParam offsets the SET clause's placeholders by n: the first is
// n+1, as with filter.WithStartParam, so one zero-based offset composes
// both builders. Default 0 (first placeholder $1).
func WithStartParam(n int) PatchSQLOption {
	patchSQLOption := func(c *patchSQLConfig) { c.startParam = n }
	return patchSQLOption
}

// WithTable names the table whose columns the SET clause writes, so the
// dialect binds each value written whole as the table's column takes it
// (SQLDialect.AssignedParam). Without it each binds as the database types
// it, and a dialect that must be told a column's type
// (filter.CockroachDialect) refuses the write.
func WithTable(table string) PatchSQLOption {
	option := func(c *patchSQLConfig) { c.table = table }
	return option
}

// WithAutoTimestamp also sets col to the current time (WithTimeFunc), once,
// even if the patch sets it. Each stamp option (WithAutoTimestamp,
// WithAutoTimestampAt, WithAutoTimestampSQL) adds a column, and the clock
// is read once for every WithAutoTimestamp column of one update.
func WithAutoTimestamp(col string) PatchSQLOption {
	patchSQLOption := func(c *patchSQLConfig) { c.stamps = append(c.stamps, stampOption{column: col}) }
	return patchSQLOption
}

// WithAutoTimestampAt is WithAutoTimestamp with col set to at, whatever the
// clock reads: a time the caller read once for several writes.
func WithAutoTimestampAt(col string, at time.Time) PatchSQLOption {
	patchSQLOption := func(c *patchSQLConfig) {
		c.stamps = append(c.stamps, stampOption{column: col, at: at, fixed: true})
	}
	return patchSQLOption
}

// WithMonotonicTimestamp is WithAutoTimestampAt with col set to the later
// of at and one step past the stamp the row holds, at for a NULL one: each
// write of a row stamps it later than the last, whatever order the
// writers read their clocks in, evaluated on the row the update writes (an
// UPDATE that waited for the row's lock, on the version it locks). step
// is a positive whole number of microseconds; on a column coarser than
// that (timestamptz(3)) it must be the column's resolution, or the
// database rounds the stamp back to the one it holds. It renders as
// SQLDialect.MonotonicStamp, and ComposedPatch.Apply computes it alike
// (core.StampAfter).
func WithMonotonicTimestamp(col string, at time.Time, step time.Duration) PatchSQLOption {
	patchSQLOption := func(c *patchSQLConfig) {
		c.stamps = append(c.stamps, stampOption{column: col, at: at, fixed: true, monotonic: true, step: step})
	}
	return patchSQLOption
}

// WithAutoTimestampSQL is WithAutoTimestamp with the column set to a SQL
// expression — the database's clock, NOW() — instead of a bound time, for a
// repository whose other writes stamp the database's clock: two clocks make
// timestamps incomparable once they skew.
func WithAutoTimestampSQL(col, expr string) PatchSQLOption {
	patchSQLOption := func(c *patchSQLConfig) { c.stamps = append(c.stamps, stampOption{column: col, sql: expr}) }
	return patchSQLOption
}

// WithSetTimestamp also writes col, a timestamp column, to at, whatever
// the patch writes there, as a change the update makes itself: unlike a
// stamp, which is written only with a column the patch assigns, it is a
// column the update assigns, so an update whose patch assigns none still
// writes, stamps and counts the rows it reaches, and the change predicate
// compares it. A soft delete writes its deleted column so.
func WithSetTimestamp(col string, at time.Time) PatchSQLOption {
	patchSQLOption := func(c *patchSQLConfig) { c.sets = append(c.sets, setOption{column: col, at: at}) }
	return patchSQLOption
}

// WithSetNull is WithSetTimestamp with col written NULL, a column of any
// nullable type: a restore clears its deleted column so.
func WithSetNull(col string) PatchSQLOption {
	patchSQLOption := func(c *patchSQLConfig) { c.sets = append(c.sets, setOption{column: col, null: true}) }
	return patchSQLOption
}

// WithIncrement also sets col to one more than it holds — a version the
// server moves on every write (once, even if the patch sets it). Each
// WithIncrement adds a column.
func WithIncrement(col string) PatchSQLOption {
	patchSQLOption := func(c *patchSQLConfig) { c.increments = append(c.increments, col) }
	return patchSQLOption
}

// WithTimeFunc overrides the function used to generate timestamps.
func WithTimeFunc(fn func() time.Time) PatchSQLOption {
	patchSQLOption := func(c *patchSQLConfig) { c.timeFunc = fn }
	return patchSQLOption
}

// WithChangePredicate also renders PatchSQLResult.ChangePredicate, the
// condition under which the SET clause changes a row.
func WithChangePredicate() PatchSQLOption {
	patchSQLOption := func(c *patchSQLConfig) { c.changePredicate = true }
	return patchSQLOption
}

// newPatchSQLConfig is the configuration opts make.
func newPatchSQLConfig(opts []PatchSQLOption) *patchSQLConfig {
	cfg := &patchSQLConfig{}
	for _, opt := range opts {
		opt(cfg)
	}
	return cfg
}

// now is the time the configuration stamps a row with.
func (cfg *patchSQLConfig) now() time.Time {
	if cfg.timeFunc == nil {
		now := time.Now().UTC()
		return now
	}
	now := cfg.timeFunc()
	return now
}

// BuildPatchSQL converts a ParsedPatch into a SQL SET clause and a list
// of relation patch ops: the patch composed (ComposePatch) and rendered for
// dialect (ComposedPatch.SQL), under every option either takes.
//
// Scalar-column operations fold, in order, into ONE assignment per column:
// replace/add set the column to the value, remove sets it to NULL,
// array_append and an add at a native array's end ("/tags/-") append, and
// an RFC 7396 merge merges into whatever the column holds at that point in
// the sequence. One assignment per operation
// would lose every write but the last to a repeated column (SQLite keeps
// the last duplicate assignment). Operations before a column's final
// replace/add/remove are overwritten and bind no placeholder. Columns appear
// in first-touched order.
//
// Relation ops (PathSchema.Relation != nil) split off into the result's
// RelationOps slice; the repository decorator is responsible for emitting the
// junction SQL bound to the affected owner PKs in the same transaction as the
// owner UPDATE.
//
// WithChangePredicate also compiles the condition under which the patch's
// columns change a row (PatchSQLResult.ChangePredicate), for an UPDATE that
// writes, stamps and counts only the rows it changes.
//
// An add, replace or remove below a JSON document field compiles against
// the stored document (jsonb_set and #- on PostgreSQL, json_set and
// json_remove on SQLite), sibling members kept, with the RFC 6902
// preconditions the patch's earlier operations do not settle in
// Precondition; one they settle as failed is E2077, as the document path
// reports it.
//
// Operations SQL cannot express are rejected, never skipped: test (E2068),
// move/copy, an array element other than an add at a native array's end,
// and a member whose name reads as an array index where the document's
// type does not make its parent an object (E2070). Apply those through the typed document path instead. What the
// composition refuses is refused before anything is rendered, so a patch
// every store refuses is refused alike whatever dialect it is rendered for.
func BuildPatchSQL(patch *ParsedPatch, dialect SQLDialect, opts ...PatchSQLOption) (*PatchSQLResult, error) {
	cfg := newPatchSQLConfig(opts)
	c, err := compose(patch, cfg)
	if err != nil {
		return nil, err
	}
	patchSQL, err := c.render(dialect, cfg)
	return patchSQL, err
}

// SQL renders the update for d with the rendering options, WithStartParam,
// WithTable and WithChangePredicate: BuildPatchSQL's result for the patch
// and the options it was composed with. The composition options are
// ComposePatch's, and SQL refuses them.
func (c *ComposedPatch) SQL(d SQLDialect, opts ...PatchSQLOption) (*PatchSQLResult, error) {
	cfg := newPatchSQLConfig(opts)
	if len(cfg.sets) > 0 || len(cfg.stamps) > 0 || len(cfg.increments) > 0 || cfg.timeFunc != nil {
		err := errors.New("patch: ComposedPatch.SQL takes no composition option; pass WithAutoTimestamp, WithAutoTimestampSQL, WithIncrement and WithTimeFunc to ComposePatch")
		return nil, err
	}
	sql, err := c.render(d, cfg)
	return sql, err
}

// render is the update's SQL for d, its placeholders after cfg.startParam.
func (c *ComposedPatch) render(d SQLDialect, cfg *patchSQLConfig) (*PatchSQLResult, error) {
	if c.Empty() {
		empty := &PatchSQLResult{Empty: true}
		return empty, nil
	}
	b := &setBuilder{dialect: d, table: cfg.table, next: cfg.startParam + 1}
	var changes []string
	for _, ch := range c.columns {
		write, err := b.columnExpr(ch)
		if err != nil {
			return nil, err
		}
		b.assignments = append(b.assignments, ColumnAssignment{Column: ch.column, Expression: write.expr})
		if cfg.changePredicate {
			changed, err := changedSQL(d, d.QuoteIdent(ch.column), write)
			if err != nil {
				err = dialectError("change predicate", fieldPath(ch.ops[0]), err)
				return nil, err
			}
			changes = append(changes, changed)
		}
	}
	for _, set := range c.sets {
		value := "NULL"
		if !set.null {
			var err error
			value, err = b.assigned(set.column, core.FormatTimestamp(set.at))
			if err != nil {
				err = fmt.Errorf("set %s: %w", set.column, err)
				return nil, err
			}
		}
		b.assignments = append(b.assignments, ColumnAssignment{Column: set.column, Expression: value})
		if cfg.changePredicate {
			changed, err := changedSQL(d, d.QuoteIdent(set.column), columnWrite{expr: value, schema: set.schema()})
			if err != nil {
				err = fmt.Errorf("set %s: change predicate: %w", set.column, err)
				return nil, err
			}
			changes = append(changes, changed)
		}
	}
	var changePredicate string
	if len(changes) > 0 {
		changePredicate = "(" + strings.Join(changes, " OR ") + ")"
	}
	precondition, _, err := RenderPreconditions(d, c.preconditions, b.bind)
	if err != nil {
		return nil, err
	}
	stamps, increments := c.written()
	for _, stamp := range stamps {
		var value string
		value, err = b.stamp(stamp)
		if err != nil {
			err = fmt.Errorf("auto timestamp %s: %w", stamp.column, err)
			return nil, err
		}
		b.assignments = append(b.assignments, ColumnAssignment{Column: stamp.column, Expression: value})
	}
	for _, col := range increments {
		b.assignments = append(b.assignments, ColumnAssignment{Column: col, Expression: d.QuoteIdent(col) + " + 1"})
	}

	clauses := make([]string, len(b.assignments))
	for i, assignment := range b.assignments {
		clauses[i] = d.QuoteIdent(assignment.Column) + " = " + assignment.Expression
	}
	patchSQLResult := &PatchSQLResult{
		SetClause:       strings.Join(clauses, ", "),
		Assignments:     b.assignments,
		Args:            b.args,
		ParamCount:      b.next - cfg.startParam - 1,
		ChangePredicate: changePredicate,
		Precondition:    precondition,
		Preconditions:   slices.Clone(c.preconditions),
		Empty:           len(b.assignments) == 0 && len(c.relations) == 0,
		RelationOps:     slices.Clone(c.relations),
	}
	return patchSQLResult, nil
}

// changedSQL is the null-safe condition, one or more terms to OR, that col
// written as w reads back other than it does: set to NULL, that col holds
// a value.
func changedSQL(d SQLDialect, col string, w columnWrite) (string, error) {
	switch {
	case w.members:
		sql, err := d.ChangedDocumentCondition(col, w.expr)
		return sql, err
	case w.expr == "NULL":
		sql := col + " IS NOT NULL"
		return sql, nil
	}
	var t core.TypeInfo
	if w.schema != nil {
		t = pathType(w.schema)
	}
	sql, err := d.ChangedCondition(col, w.expr, t)
	return sql, err
}

// dialectError is err, which the dialect returned rendering what of the
// operation at path: a refusal (SQLDialect) as that path's E2070, anything
// else wrapped with what and path.
func dialectError(what, path string, err error) error {
	if !errors.Is(err, core.CodeOpNotSQLCompilable) {
		err = fmt.Errorf("%s for %s: %w", what, path, err)
		return err
	}
	why := err.Error()
	refusal, ok := errors.AsType[*core.Error](err)
	if ok {
		why = refusal.Message
	}
	pe := core.NewError(ECodeOpNotSQLCompilable, what+" for "+path+": "+why+" — apply via ApplyValidatedPatch",
		core.WithPath(path), core.WithCause(err))
	return pe
}

// storageError is err, from writing the value at path as its column stores
// it, as the write's error: a value no provider stores is the request's,
// naming path, before any statement runs, E2077 for an integer
// (core.ErrIntegerBeyondStorage) and E2074 for a document
// (core.ErrDocumentBeyondStorage); anything else is the server's.
func storageError(path string, err error) error {
	if errors.Is(err, core.ErrIntegerBeyondStorage) {
		err = core.NewError(ECodePatchValueInvalid, fmt.Sprintf("value for %s: %v", path, err),
			core.WithPath(path), core.WithCause(err))
		return err
	}
	if errors.Is(err, core.ErrDocumentBeyondStorage) {
		err = core.NewError(ECodePathTooDeep, fmt.Sprintf("value for %s: %v", path, err),
			core.WithPath(path), core.WithCause(err))
		return err
	}
	err = fmt.Errorf("marshaling value for %s: %w", path, err)
	return err
}

// fieldPath is the path of the field op writes, or a member of.
func fieldPath(op *PatchOperation) string {
	tokens, err := core.ParsePointer(op.Path)
	if err != nil || len(tokens) == 0 {
		return op.Path
	}
	path := core.FormatPointer(tokens[0])
	return path
}

// serverColumns are the columns the server writes on every update: the
// sets, the stamps and the counters, each an identifier named once.
func serverColumns(cfg *patchSQLConfig) (map[string]bool, error) {
	cols := map[string]bool{}
	add := func(col string) error {
		if !core.IsIdentifier(col) {
			err := fmt.Errorf("patch: server column %q is not an identifier", col)
			return err
		}
		if cols[col] {
			err := fmt.Errorf("patch: server column %q is named twice", col)
			return err
		}
		cols[col] = true
		return nil
	}
	for _, set := range cfg.sets {
		err := add(set.column)
		if err != nil {
			return nil, err
		}
	}
	for _, stamp := range cfg.stamps {
		err := add(stamp.column)
		if err != nil {
			return nil, err
		}
		err = stamp.checkStep()
		if err != nil {
			return nil, err
		}
	}
	for _, col := range cfg.increments {
		err := add(col)
		if err != nil {
			return nil, err
		}
	}
	return cols, nil
}

// checkStep refuses a monotonic stamp (WithMonotonicTimestamp) whose step
// is not a positive whole number of microseconds, the finest step the SQL
// databases store and render.
func (s stampOption) checkStep() error {
	if !s.monotonic {
		return nil
	}
	if s.step <= 0 || s.step%time.Microsecond != 0 {
		err := fmt.Errorf("patch: monotonic timestamp %s steps by %v, not a positive whole number of microseconds", s.column, s.step)
		return err
	}
	return nil
}

// checkSQLCompilable rejects operations a column SET clause cannot express.
func checkSQLCompilable(op *PatchOperation) error {
	switch op.Op {
	case PatchOpTest:
		// A caller sending [test, replace] means the replace to be
		// conditional, and the compiled UPDATE cannot make it so: dropping
		// the test would leave that intent unenforced, so it is refused.
		err := core.NewError(ECodeTestOpSQL, fmt.Sprintf("test op for %s cannot be compiled to SQL; conditional update is not supported — verify with a read or use ApplyValidatedPatch", op.Path),
			core.WithPath(op.Path))
		return err
	case PatchOpMove, PatchOpCopy:
		err := core.NewError(ECodeOpNotSQLCompilable, fmt.Sprintf("%s op for %s cannot be compiled to SQL — apply via ApplyValidatedPatch", op.Op, op.Path),
			core.WithPath(op.Path))
		return err
	case PatchOpReplace, PatchOpAdd, PatchOpRemove, PatchOpArrayAppend:
	default:
		err := core.NewError(ECodeOpNotSQLCompilable, fmt.Sprintf("op %q for %s cannot be compiled to SQL", op.Op, op.Path),
			core.WithPath(op.Path))
		return err
	}
	matched := op.Op == PatchOpArrayAppend && strings.Contains(strings.TrimPrefix(op.Path, "/"), "/")
	if matched {
		err := notCompilable(op, fmt.Sprintf("array_append on %s, below a field, compiles to SQL only for a native array column", op.Path))
		return err
	}
	return nil
}

// SQLDialect is the dialect BuildPatchSQL and RenderPreconditions write a
// patch's SQL for, and what a SQL provider implements for it: placeholders
// and quoting, value binding for composite types, and one method per piece
// of SQL whose form differs between databases. patch decides what a patch
// writes; the dialect decides how its database spells it, so a new provider
// is one type and patch names no database. The quarry/filter dialects
// implement it: PostgreSQL over jsonb and native arrays, SQLite over JSON
// text.
//
// Every method that binds takes bind, which appends one argument and
// returns its placeholder; a method binds in the order its SQL reads, so
// SQL text and arguments are built together and cannot disagree. A member
// is a JSON Pointer's tokens below the column, each an object member's
// name, never an array index, and valid UTF-8 without U+0000, which
// neither database holds in text: ParsePatch refuses a path holding it as
// E2075 (core.CheckText). doc is the expression MemberDocument renders, or
// one SetMember or RemoveMember returned for it.
//
// A method refuses what its database cannot write or test with a
// *core.Error whose Code is core.CodeOpNotSQLCompilable and whose
// Message says why: BuildPatchSQL reports it as the operation's E2070,
// naming its path, so the patch can be applied with ApplyValidatedPatch
// instead. Any other error is a failure to render the statement.
type SQLDialect interface {
	dialect.Dialect

	// MarshalValue converts a value to the form the dialect binds for a
	// column of type t: a PostgreSQL TEXT[] column takes a Go slice, a
	// SQLite array column JSON text. Requiring it in the signature makes
	// the wrong binding uncompilable instead of a runtime "malformed array
	// literal".
	MarshalValue(value any, t core.TypeInfo) (any, error)

	// AssignedParam is param, the placeholder of a value written whole to
	// column of table (WithTable; "" when unnamed), as the database must be
	// told it is typed to take it: the quarry/filter dialect a catalog types
	// casts what its database types otherwise (filter.Dialect.WithCatalog),
	// and refuses a table its catalog lacks, "" included, with an error
	// wrapping core.ErrCatalogUnchecked; any other dialect returns param.
	AssignedParam(table, column, param string) (string, error)

	// ChangedCondition is the null-safe condition, one or more terms to
	// OR, that column, written whole, set to expr reads back other than it
	// does; t is the column's type and declared storage as the patch's
	// path declares them. expr is never the NULL literal. A false
	// "changed" costs a write, a false "unchanged" drops one, so a type
	// whose equality is coarser than what a read returns compares by that.
	ChangedCondition(column, expr string, t core.TypeInfo) (string, error)
	// ChangedDocumentCondition is ChangedCondition for a JSON document
	// column whose members the patch writes over the stored document:
	// doc is the document the member methods built from MemberDocument's,
	// so it has the type MemberDocument reads the column as, whatever JSON
	// type, or text, the column is declared.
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
	// (WithTable; table "" when unnamed), so a dialect typed by its
	// database's catalog appends as the column's type takes it, and refuses
	// a table its catalog lacks as AssignedParam does.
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

	// MonotonicStamp is the expression that stamps column, a timestamp
	// column's quoted name, with the later of bound, the stamp's time as
	// the column takes it (AssignedParam), and the stamp the row holds
	// plus step; bound for a row that holds NULL. step is a positive whole
	// number of microseconds (WithMonotonicTimestamp).
	MonotonicStamp(column, bound string, step time.Duration) (string, error)
}

// setBuilder accumulates SET clauses and their bound arguments. Placeholders
// are numbered as they are bound, so Args is always in placeholder order.
// table is the table the clauses write (WithTable), "" when unnamed.
type setBuilder struct {
	dialect     SQLDialect
	table       string
	next        int
	assignments []ColumnAssignment
	args        []any
}

func (b *setBuilder) bind(v any) string {
	ph := b.dialect.Placeholder(b.next)
	b.next++
	b.args = append(b.args, v)
	return ph
}

// stamp is the expression s stamps its column with: its SQL; its time,
// canonical text, which SQLite compares as text and pgx binds to
// timestamptz, bound as the column takes it; or, for a monotonic stamp,
// the later of that time and the stored stamp plus its step
// (SQLDialect.MonotonicStamp).
func (b *setBuilder) stamp(s stampedColumn) (string, error) {
	if s.sql != "" {
		return s.sql, nil
	}
	bound, err := b.assigned(s.column, core.FormatTimestamp(s.at))
	if err != nil {
		return "", err
	}
	if s.step == 0 {
		return bound, nil
	}
	column := b.dialect.QuoteIdent(s.column)
	stamped, err := b.dialect.MonotonicStamp(column, bound, s.step)
	if err != nil {
		return "", err
	}
	return stamped, nil
}

// assigned binds v, the value column is written whole, as the column takes
// it (SQLDialect.AssignedParam).
func (b *setBuilder) assigned(column string, v any) (string, error) {
	ph := b.bind(v)
	typed, err := b.dialect.AssignedParam(b.table, column, ph)
	if err != nil {
		return "", err
	}
	return typed, nil
}

// columnWrite is what one column's operations fold to: the expression the
// SET clause assigns, and what the change predicate compares the column
// with it as.
type columnWrite struct {
	expr string
	// schema is the path schema of a column written whole, which it is
	// compared as (SQLDialect.ChangedCondition). members marks a document
	// whose members are written over the stored one, compared as such
	// (SQLDialect.ChangedDocumentCondition).
	schema  *PathSchema
	members bool
}

// columnExpr renders one column's change as the SQL expression the SET
// clause assigns it: a value bound as its path declares it, or NULL; a
// merge into, appends to or member writes over the stored column.
func (b *setBuilder) columnExpr(ch *columnChange) (columnWrite, error) {
	col := b.dialect.QuoteIdent(ch.column)
	switch ch.kind {
	case changeMerge:
		op := ch.ops[0]
		expr, err := b.dialect.MergePatch(col, ch.merge, b.bind)
		if err != nil {
			err = dialectError(string(op.Op), op.Path, err)
			return columnWrite{}, err
		}
		merged := columnWrite{expr: expr, schema: ch.schema}
		return merged, nil
	case changeAppend:
		expr := col
		array := pathType(ch.ops[0].columnSchema())
		elem := core.TypeInfo{Type: array.Elem, NumberKind: array.NumberKind}
		for _, op := range ch.appends {
			var err error
			expr, err = b.dialect.ArrayAppend(b.table, ch.column, expr, op.appended(), elem, b.bind)
			if errors.Is(err, core.ErrIntegerBeyondStorage) {
				err = storageError(op.Path, err)
				return columnWrite{}, err
			}
			if err != nil {
				err = dialectError(string(op.Op), op.Path, err)
				return columnWrite{}, err
			}
		}
		appended := columnWrite{expr: expr, schema: ch.schema}
		return appended, nil
	case changeMembers:
		doc, err := b.dialect.MemberDocument(col)
		if err != nil {
			err = dialectError("document", fieldPath(ch.ops[0]), err)
			return columnWrite{}, err
		}
		for _, e := range ch.edits {
			if e.op.Op == PatchOpRemove {
				doc, err = b.dialect.RemoveMember(doc, e.member, b.bind)
			} else {
				doc, err = b.dialect.SetMember(doc, e.member, e.value, b.bind)
			}
			if err != nil {
				err = dialectError(string(e.op.Op), e.op.Path, err)
				return columnWrite{}, err
			}
		}
		members := columnWrite{expr: doc, members: true}
		return members, nil
	}
	if ch.value == nil {
		cleared := columnWrite{expr: "NULL", schema: ch.schema}
		return cleared, nil
	}
	val, err := b.dialect.MarshalValue(ch.value, pathType(ch.base.Schema))
	if err != nil {
		err = storageError(ch.base.Path, err)
		return columnWrite{}, err
	}
	expr, err := b.assigned(ch.column, val)
	if err != nil {
		err = dialectError("write", ch.base.Path, err)
		return columnWrite{}, err
	}
	bound := columnWrite{expr: expr, schema: ch.schema}
	return bound, nil
}

// buildRelationPatchOp turns a parsed relation op into a RelationPatchOp.
// The parser decided its value: a list of keys, at least one for an add or
// remove (relationValue). A key no store holds
// (core.ErrIntegerBeyondStorage) is the request's E2077 naming the op's
// path, on every provider before any pair changes.
func buildRelationPatchOp(op *PatchOperation) (RelationPatchOp, error) {
	verb, err := relationVerbFromOp(op.Op)
	if err != nil {
		err = core.NewError(ECodeRelationVerbNotAllowed, fmt.Sprintf("op %q not allowed on relation path %q", op.Op, op.Path),
			core.WithPath(op.Path))
		return RelationPatchOp{}, err
	}
	values, _ := core.AnySlice(op.Value)
	relationPatchOp := RelationPatchOp{
		Field:  strings.TrimPrefix(op.Path, "/"),
		Schema: op.Schema.Relation,
		Verb:   verb,
		Values: values,
	}
	err = relationPatchOp.checkStored()
	if errors.Is(err, core.ErrIntegerBeyondStorage) {
		err = storageError(op.Path, err)
		return RelationPatchOp{}, err
	}
	if err != nil {
		return RelationPatchOp{}, err
	}
	return relationPatchOp, nil
}

func relationVerbFromOp(op PatchOp) (RelationVerb, error) {
	switch op {
	case PatchOpReplace:
		return RelationVerbReplace, nil
	case PatchOpAdd:
		return RelationVerbAdd, nil
	case PatchOpRemove:
		return RelationVerbRemove, nil
	default:
		err := fmt.Errorf("op %q has no relation-verb mapping", op)
		return "", err
	}
}

func columnName(op *PatchOperation) (string, error) {
	schema := op.columnSchema()
	if schema != nil && schema.SQLColumn != "" {
		return schema.SQLColumn, nil
	}
	// The request's path text is never a SQL identifier.
	err := fmt.Errorf("path %s: %w", op.Path, ErrSQLColumnMissing)
	return "", err
}
