package quarry

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/patch"
)

// JudgedRow is a target row of an update as the functions of its Judge
// options see it. It is read-only: the rows share memory with each other,
// with the patch and with the update's result, and changing one changes
// nothing the update writes.
type JudgedRow[T any] struct {
	// Key is the row's key, as Resource.Key reads it.
	Key Key
	// Stored is the row as it stands.
	Stored T
	// Patched is the row as the update leaves it, as its RETURNING would
	// read it, but for the columns the database computes, which hold the
	// stored value: a computed column (ReadExpr), the UpdatedAt column and a
	// Stamp's or StampSQL's, and the version and an Increment's. A column
	// whose type rewrites what it is given holds the patch's value before
	// that: a NUMERIC(12,2) its scale, and a document its numbers' spelling
	// and its members' order. An untyped document in a text column is the
	// same document in text of its own. A column the resource does not read
	// (ReadColumns) and a relation field, whose memberships no update's row
	// holds, are empty here as in Stored: what the patch does to them is in
	// Patch alone.
	Patched T
	// Patch is the patch the update applies to the row, an UpdateBatch's its
	// own (RowUpdate.Patch) and a replace's the one its body makes. Findings
	// are the declared constraints it breaks and the document members it could
	// leave as their type never writes them (WithPatchFindings), and
	// AffectedPaths the fields it writes.
	Patch *patch.ParsedPatch
}

// Judge holds the rows an update writes to fn before it writes any: every
// target row the scope admits, as it stands and as the patch would leave
// it, the ones the patch leaves unchanged included. An error from fn stops
// the update, which writes nothing, and is returned as fn returned it. Fn
// is called once, with every row of a filter's target or of a batch, in no
// set order (JudgedRow.Key names each), and not at all when the target
// holds no row. Each Judge adds a function; they run in the order given,
// and the first to refuse ends it. T is the resource's row type, and any
// other is refused before a statement runs.
//
// It applies to Update, UpdateBatch, Replace and Restore. An UpdateBatch's
// chunks are all read and judged before the first is written, so a refused
// row of the last leaves nothing to undo. The builds (BuildUpdate,
// BuildUpdateBatch, BuildReplace, BuildRestore) refuse it, since the caller
// runs their statements and nothing would call fn.
//
// With Judge an update takes a patch parsed with findings
// (WithPatchFindings), which fn then decides: nothing else refuses them,
// but for two kinds that stay refused after fn accepts the rows, with the
// finding's own error. They are a null for a column that holds none
// (patch.Finding.Null) and a member of a typed document that the patch could
// leave as the type never writes it (patch.Finding.Member): Patched holds
// the document the patch leaves, a missing member at its zero value, so fn
// can answer for it first.
//
// Fn runs inside the update's transaction, with its target rows locked. It
// must be quick, and must not use the resource's provider: a request of its
// own waits for a connection or a lock this update holds. What it needs
// from the database, read before the update. When the provider runs an
// update again after a serialization failure (RetryPolicy), fn is called
// again, with the rows as the new attempt read them, so it must do nothing
// another call would repeat. A refused update is never run again, whatever
// fn's error wraps. Inside Provider.Transact the error is the application's
// own to return, under Transact's rule.
//
// An update that already reads its targets apart from writing them
// (SkipUnchanged, a patch of document members, a filter's or several keys'
// target, a batch) sends no statement more for it; a one-key update sends
// one, the locking read (UpdatePlan.Current).
func Judge[T any](fn func(ctx context.Context, rows []JudgedRow[T]) error) UpdateOption {
	j := judge{row: reflect.TypeFor[T]()}
	if fn != nil {
		j.run = func(ctx context.Context, rows []judgedRow) error {
			typed := make([]JudgedRow[T], len(rows))
			for i, row := range rows {
				typed[i] = JudgedRow[T]{Key: row.key, Patch: row.patch}
				reflect.ValueOf(&typed[i].Stored).Elem().Set(row.stored)
				reflect.ValueOf(&typed[i].Patched).Elem().Set(row.patched)
			}
			err := fn(ctx, typed)
			return err
		}
	}
	option := updateOption(func(c *updateConfig) { c.judges = append(c.judges, j) })
	return option
}

// judge is one Judge option, its function over the core's untyped rows; run
// is nil for a nil function.
type judge struct {
	row reflect.Type
	run func(ctx context.Context, rows []judgedRow) error
}

// judgedRow is a JudgedRow as the core builds it, its rows of the
// resource's type (declaration.rowType).
type judgedRow struct {
	key             Key
	stored, patched reflect.Value
	patch           *patch.ParsedPatch
}

// check refuses a judge that cannot read r's rows.
func (j judge) check(r *resourceCore) error {
	if j.run == nil {
		err := fmt.Errorf("quarry: %s: Judge needs a function", r.table)
		return err
	}
	if j.row != r.rowType {
		err := fmt.Errorf("quarry: %s: Judge takes rows of %s, and the resource's are %s", r.table, gowalker.TypeText(j.row), gowalker.TypeText(r.rowType))
		return err
	}
	return nil
}

// errJudgeBuilt is a Judge given to a build of an update's statements.
var errJudgeBuilt = errors.New("a build runs nothing, so it cannot call Judge's function: judge the rows its statements read, or run the verb")

// unjudged refuses c for build, one of the builds, when it holds a judge.
func (c updateConfig) unjudged(table, build string) error {
	if len(c.judges) == 0 {
		return nil
	}
	err := fmt.Errorf("quarry: %s: %s: %w", table, build, errJudgeBuilt)
	return err
}

// rowPatch is the patch an update applies to one of its target rows.
type rowPatch func(row reflect.Value) (*patch.ParsedPatch, error)

// judging is the judgment, under ctx, of an update's target rows by c's
// judges, each row under its patch (patchOf) composed with options; nil
// without a judge.
func (r *resourceCore) judging(ctx context.Context, c updateConfig, options backend.UpdateOptions, patchOf rowPatch) func(targets rowSlice) error {
	if len(c.judges) == 0 {
		return nil
	}
	judging := func(targets rowSlice) error {
		none := targets.len() == 0
		if none {
			return nil
		}
		rows, err := r.judgedRows(targets, options, patchOf)
		if err != nil {
			return err
		}
		for _, j := range c.judges {
			err = j.run(ctx, rows)
			if err != nil {
				refusal := &backend.Refusal{Err: err}
				return refusal
			}
		}
		err = refusedFinding(rows)
		return err
	}
	return judging
}

// onePatch is the patch of every row of an update that has one.
func onePatch(p *patch.ParsedPatch) rowPatch {
	patchOf := func(reflect.Value) (*patch.ParsedPatch, error) { return p, nil }
	return patchOf
}

// batchJudging is judging of req's rows, each under its own patch, which
// its key names.
func (r *resourceCore) batchJudging(ctx context.Context, c updateConfig, req backend.UpdateBatchRequest) (func(targets rowSlice) error, error) {
	if len(c.judges) == 0 {
		return nil, nil
	}
	kc := r.keyColumns()
	patches := make(map[string]*patch.ParsedPatch, len(req.Rows))
	for _, row := range req.Rows {
		id, err := kc.identity(row.Key)
		if err != nil {
			err = fmt.Errorf("quarry: %s: update batch row key: %w", r.table, err)
			return nil, err
		}
		patches[id] = row.Patch
	}
	judging := r.judging(ctx, c, req.Options, func(row reflect.Value) (*patch.ParsedPatch, error) {
		id, err := r.rowKey(row)
		if err != nil {
			return nil, err
		}
		p := patches[id]
		return p, nil
	})
	return judging, nil
}

// judgedRows are targets as they stand and as their patches leave them.
func (r *resourceCore) judgedRows(targets rowSlice, options backend.UpdateOptions, patchOf rowPatch) ([]judgedRow, error) {
	// An update has one patch for every row, a batch one for each.
	composed := make(map[*patch.ParsedPatch]*patch.ComposedPatch)
	reads := patch.RowReads{Column: r.readsColumn, Text: targets.rules.leavesText, Time: r.heldTime}
	rows := make([]judgedRow, targets.len())
	for i := range rows {
		stored := targets.at(i)
		p, err := patchOf(stored)
		if err != nil {
			return nil, err
		}
		update, ok := composed[p]
		if !ok {
			update, err = options.Compose(p)
			if err != nil {
				return nil, err
			}
			composed[p] = update
		}
		key, err := r.storedKey(stored)
		if err != nil {
			return nil, err
		}
		patched, err := r.rowApplier.Apply(update, stored, reads)
		if err != nil {
			return nil, err
		}
		rows[i] = judgedRow{key: key, stored: stored, patched: patched, patch: p}
	}
	return rows, nil
}

// refusedFinding is the refusal of the first finding of the rows' patches
// that no judge can accept: a null for a column that holds none, or a
// document member left as its type never writes it.
func refusedFinding(rows []judgedRow) error {
	for _, row := range rows {
		for _, finding := range row.patch.Findings() {
			if finding.Null || finding.Member != "" {
				return finding.Err
			}
		}
	}
	return nil
}

// refusedBy is err, an update's failure, as its caller gets it: a judge's
// own error as the judge returned it, unless undoing the transaction failed
// too and is joined to it.
func refusedBy(err error) error {
	refusal, alone := err.(*backend.Refusal) //nolint:errorlint // a refusal joined to a failed rollback is returned with it
	if alone {
		return refusal.Err
	}
	return err
}

// readsColumn reports whether a row the resource reads holds column
// (ReadColumns).
func (r *resourceCore) readsColumn(column string) bool {
	reads := slices.Contains(r.read, column)
	return reads
}

// leavesText reports whether a scan leaves column, an interface field's, as
// the driver gives it: a document in a text column is then its text.
func (r *rowRules) leavesText(column string) bool {
	if r == nil {
		return false
	}
	leavesText := slices.ContainsFunc(r.columns, func(c rowColumn) bool {
		left := c.name == column && c.decode == decodeDriver && c.field.Type().Kind() == reflect.Interface
		return left
	})
	return leavesText
}

// heldTime is at as column of the resource's table holds it (patch.RowReads):
// at the database's precision (filter.Dialect.StoredKeyValue), or the
// column's own where the catalog check read a coarser one (stampStep).
func (r *resourceCore) heldTime(column string, at time.Time) (time.Time, error) {
	held, err := r.dialect.StoredKeyValue(core.TypeInfo{Type: core.FieldTypeTimestamp}, core.FormatTimestamp(at))
	if err != nil {
		return time.Time{}, err
	}
	text, ok := held.(string)
	if !ok {
		err = fmt.Errorf("the %s dialect holds a timestamp as %s, not text", r.provider.Name(), gowalker.TypeText(reflect.TypeOf(held)))
		return time.Time{}, err
	}
	stored, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return time.Time{}, err
	}
	declared, _ := r.provider.typing().Column(r.table, column)
	if declared.Resolution > time.Microsecond {
		stored = stored.Round(declared.Resolution)
	}
	return stored, nil
}
