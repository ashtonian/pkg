//go:build integration

package corpus

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/dbtest"
)

// The cases of the builders of a get, an existence check and a replace
// (BuildGet, BuildExists, BuildReplace): each plan is the statements its
// verb runs, as the observer reports them and, on SQLite, whose driver
// reports each statement it sends, as the database ran them; and a
// replace's plan, run by an executor of the caller's own, writes what
// Replace writes and fails as Replace fails (replaceBy).

// sentStatements records the statements the SQLite driver reports to the
// hook dbtest.OnStatement puts in a context (hooked), but those that begin
// and settle a transaction or a savepoint, which no plan holds.
type sentStatements struct {
	sent []string
}

func (s *sentStatements) record(_ context.Context, query string) {
	for _, settles := range []string{"BEGIN", "COMMIT", "ROLLBACK", "SAVEPOINT", "RELEASE"} {
		if strings.HasPrefix(query, settles) {
			return
		}
	}
	s.sent = append(s.sent, query)
}

// ran holds the statements sent since the last call to want, on SQLite;
// the pgx providers' driver reports none.
func (s *sentStatements) ran(t *testing.T, b sqlBackend, want ...string) {
	t.Helper()
	if b.engine == SQLite {
		assert.Equal(t, want, s.sent)
	}
	s.sent = nil
}

// rowKeys are rows' keys (Resource.Key), in the rows' order.
func rowKeys[T any](r *quarry.Resource[T], rows []T) ([]quarry.Key, error) {
	keys := make([]quarry.Key, len(rows))
	for i, row := range rows {
		key, err := r.Key(row)
		if err != nil {
			return nil, err
		}
		keys[i] = key
	}
	return keys, nil
}

// buildGetDescribesWhatRuns: BuildGet compiles the statements Get and
// GetMany run, and BuildExists the one Exists runs: each plan describes
// the stages its verb reports, on SQLite its statements are the ones the
// database ran, and its includes are what IncludeQueries compiles for the
// rows' keys. ForUpdate's rows are read under the dialect's row lock. A
// provider that compiles no SQL refuses both.
func buildGetDescribesWhatRuns(t *testing.T, engine Engine) {
	recorder := &stageRecorder{}
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		r, _ := openExec(t, b)
		t1 := execScope()
		e1 := quarry.Key{"e1"}
		recorder.take(t)
		if !b.supports(SQLBuilders) {
			_, err := r.BuildGet(nil, []quarry.Key{e1}, t1)
			require.ErrorIs(t, err, quarry.ErrUnsupported)
			_, err = r.BuildExists(e1, t1)
			require.ErrorIs(t, err, quarry.ErrUnsupported)
			return
		}
		statements := &sentStatements{}
		ctx := dbtest.OnStatement(t.Context(), statements.record)
		req, err := r.ParseGet(url.Values{filter.ParamInclude: {"tags"}})
		require.NoError(t, err)

		t.Run("a get of one key and its includes", func(t *testing.T) {
			plan, err := r.BuildGet(req, []quarry.Key{e1}, t1)
			require.NoError(t, err)
			row, err := r.Get(ctx, req, e1, t1)
			require.NoError(t, err)
			assert.Equal(t, map[string][]string{"tags": {"red"}}, row.Relations)
			describesWhatRan(t, plan.Describe(), quarry.OperationGet, recorder.take(t))
			includes, err := r.IncludeQueries(plan, []quarry.Key{e1})
			require.NoError(t, err)
			require.Len(t, includes, 1)
			statements.ran(t, b, plan.Rows.SQL, includes[0].SQL)
		})

		t.Run("a get of many keys, a missing one and one named twice among them", func(t *testing.T) {
			keys := []quarry.Key{{"e2"}, {"nope"}, e1, {"e2"}}
			plan, err := r.BuildGet(req, keys, t1)
			require.NoError(t, err)
			assert.Equal(t, []quarry.Key{{"e2"}, {"nope"}, e1}, plan.Keys)
			res, err := r.GetMany(ctx, req, keys, t1)
			require.NoError(t, err)
			assert.Equal(t, []quarry.Key{{"nope"}}, res.Missing)
			describesWhatRan(t, plan.Describe(), quarry.OperationGet, recorder.take(t))
			found, err := rowKeys(r, res.Found)
			require.NoError(t, err)
			includes, err := r.IncludeQueries(plan, found)
			require.NoError(t, err)
			require.Len(t, includes, 1)
			statements.ran(t, b, plan.Rows.SQL, includes[0].SQL)
		})

		t.Run("an existence check", func(t *testing.T) {
			plan, err := r.BuildExists(e1, t1)
			require.NoError(t, err)
			found, err := r.Exists(ctx, e1, t1)
			require.NoError(t, err)
			assert.True(t, found)
			describesWhatRan(t, plan.Describe(), quarry.OperationExists, recorder.take(t))
			statements.ran(t, b, plan.Rows.SQL)
		})

		t.Run("a get that locks its row", func(t *testing.T) {
			plan, err := r.BuildGet(nil, []quarry.Key{e1}, t1, quarry.ForUpdate())
			require.NoError(t, err)
			if b.postgresFamily() {
				assert.True(t, strings.HasSuffix(plan.Rows.SQL, " FOR UPDATE"), plan.Rows.SQL)
			}
			tx, err := r.Provider().Begin(ctx)
			require.NoError(t, err)
			scoped, err := r.In(tx)
			require.NoError(t, err)
			_, err = scoped.Get(ctx, nil, e1, t1, quarry.ForUpdate())
			require.NoError(t, err)
			require.NoError(t, tx.Commit(ctx))
			describesWhatRan(t, plan.Describe(), quarry.OperationGet, recorder.take(t))
			statements.ran(t, b, plan.Rows.SQL)
		})
	}, observing(recorder), hooked())
}

// buildReplaceDescribesWhatRuns: BuildReplace compiles the statements
// Replace runs, under OperationReplace: a body of the members it writes,
// one naming a member it holds to the stored row, which the plan judges
// (Judges) and reads first (Current), and one SkipUnchanged leaves as
// stored. On SQLite its statements, Relations' for the rows Replace
// returned among them, are the ones the database ran. A provider that
// compiles no SQL refuses it.
func buildReplaceDescribesWhatRuns(t *testing.T, engine Engine) {
	recorder := &stageRecorder{}
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		r, _ := openExec(t, b)
		t1 := execScope()
		e1 := quarry.Key{"e1"}
		parsed := func(t *testing.T, body string) *quarry.ReplaceRequest {
			t.Helper()
			req, err := r.ParseReplace([]byte(body))
			require.NoError(t, err)
			return req
		}
		recorder.take(t)
		if !b.supports(SQLBuilders) {
			_, err := r.BuildReplace(t.Context(), parsed(t, `{"name":"x"}`), e1, t1)
			require.ErrorIs(t, err, quarry.ErrUnsupported)
			return
		}
		statements := &sentStatements{}
		ctx := dbtest.OnStatement(t.Context(), statements.record)
		for _, tc := range []struct {
			name, body string
			opts       []quarry.UpdateOption
			judges     bool
		}{
			{name: "the members it writes", body: `{"name":"renamed","tags":["blue"]}`},
			{name: "a member it holds to the stored row", body: `{"id":"e1","version":1,"name":"held","tags":["red"]}`, judges: true},
			{name: "a row it leaves as stored", body: `{"name":"held","tags":["red"]}`, opts: []quarry.UpdateOption{quarry.SkipUnchanged()}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				req := parsed(t, tc.body)
				plan, err := r.BuildReplace(ctx, req, e1, t1, tc.opts...)
				require.NoError(t, err)
				assert.Equal(t, tc.judges, plan.Judges())
				if tc.judges {
					require.NotNil(t, plan.Current, "a judged replace reads its row first")
				}
				statements.sent = nil
				res, err := r.Replace(ctx, req, e1, t1, tc.opts...)
				require.NoError(t, err)
				describesWhatRan(t, plan.Describe(), quarry.OperationReplace, recorder.take(t))
				owners, err := rowKeys(r, slices.Concat(res.Changed, res.Unchanged))
				require.NoError(t, err)
				relations, err := plan.Relations(owners)
				require.NoError(t, err)
				var want []string
				for _, stmt := range []*quarry.Statement{plan.Current, plan.Lock, plan.Conflict, &plan.Owner} {
					if stmt != nil {
						want = append(want, stmt.SQL)
					}
				}
				for _, stmt := range relations {
					want = append(want, stmt.SQL)
				}
				statements.ran(t, b, want...)
			})
		}
	}, observing(recorder), hooked())
}

// replaceBy is how a case of the replace corpus replaces a row: by
// Replace, or by the plan BuildReplace compiles, run by an executor of the
// caller's own (runReplacePlan). Each case runs both ways and holds them
// to the same rows stored and the same errors.
type replaceBy int

const (
	byReplace replaceBy = iota
	byPlan
)

// replacedBy runs the replace case run, replacing rows by by.
func replacedBy(by replaceBy, run func(t *testing.T, engine Engine, by replaceBy)) func(t *testing.T, engine Engine) {
	replaced := func(t *testing.T, engine Engine) {
		run(t, engine, by)
	}
	return replaced
}

// replacer replaces rows of r as by replaces them, a plan's on db, the
// database r's provider runs on.
type replacer[T any] struct {
	r  *quarry.Resource[T]
	db *sql.DB
	by replaceBy
}

func replacing[T any](by replaceBy, db *sql.DB, r *quarry.Resource[T]) replacer[T] {
	rp := replacer[T]{r: r, db: db, by: by}
	return rp
}

// Replace replaces the row of key under s, as Replace does or as the plan
// BuildReplace compiles runs.
func (rp replacer[T]) Replace(ctx context.Context, req *quarry.ReplaceRequest, key quarry.Key, s quarry.Scope, opts ...quarry.UpdateOption) (quarry.UpdateResult[T], error) {
	if rp.by == byReplace {
		res, err := rp.r.Replace(ctx, req, key, s, opts...)
		return res, err
	}
	plan, err := rp.r.BuildReplace(ctx, req, key, s, opts...)
	if err != nil {
		return quarry.UpdateResult[T]{}, err
	}
	res, err := runReplacePlan(ctx, rp.db, rp.r, plan)
	return res, err
}

// errReplaceConflicts is a replace plan with a Conflict statement, which
// a replace never has: it writes each member whole, so no operation of it
// has a precondition.
var errReplaceConflicts = errors.New("a replace plan with a conflict statement")

// runReplacePlan runs plan, a replace's, as an application that takes the
// statements and runs them itself: on db, in one transaction of its own,
// in the order BuildReplace gives, scanning rows with r's RowScanner. It
// returns what Replace returns: the row Changed when Owner writes it,
// Unchanged when Owner writes no column or SkipUnchanged leaves it,
// ErrNotFound when no statement returns it, and Judge's refusal before
// anything is written. A replace writes one row, so the relation
// statements are all that row's, and a version Bump follows them when they
// changed a pair of a row Owner left.
func runReplacePlan[T any](ctx context.Context, db *sql.DB, r *quarry.Resource[T], plan *quarry.ReplacePlan[T]) (quarry.UpdateResult[T], error) {
	if plan.Conflict != nil {
		return quarry.UpdateResult[T]{}, errReplaceConflicts
	}
	scanner, err := r.RowScanner()
	if err != nil {
		return quarry.UpdateResult[T]{}, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return quarry.UpdateResult[T]{}, err
	}
	res, err := replaceIn(ctx, tx, scanner, r, plan)
	if err != nil {
		rollbackErr := tx.Rollback()
		err = errors.Join(err, rollbackErr)
		return quarry.UpdateResult[T]{}, err
	}
	err = tx.Commit()
	if err != nil {
		return quarry.UpdateResult[T]{}, err
	}
	return res, nil
}

// replaceIn runs plan's statements in tx (runReplacePlan).
func replaceIn[T any](ctx context.Context, tx *sql.Tx, scanner *quarry.RowScanner[T], r *quarry.Resource[T], plan *quarry.ReplacePlan[T]) (quarry.UpdateResult[T], error) {
	query := func(stmt quarry.Statement) ([]T, error) {
		rows, err := tx.QueryContext(ctx, stmt.SQL, stmt.Args...)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		var out []T
		for rows.Next() {
			var item T
			item, err = scanner.Scan(rows.Scan)
			if err != nil {
				return nil, err
			}
			out = append(out, item)
		}
		err = rows.Err()
		return out, err
	}
	var current []T
	var err error
	if plan.Current != nil {
		current, err = query(*plan.Current)
		if err != nil {
			return quarry.UpdateResult[T]{}, err
		}
		err = plan.Judge(current)
		if err != nil {
			return quarry.UpdateResult[T]{}, err
		}
	}
	if plan.Lock != nil {
		_, err = tx.ExecContext(ctx, plan.Lock.SQL, plan.Lock.Args...)
		if err != nil {
			return quarry.UpdateResult[T]{}, err
		}
	}
	owner, err := query(plan.Owner)
	if err != nil {
		return quarry.UpdateResult[T]{}, err
	}
	var res quarry.UpdateResult[T]
	switch {
	case !plan.Assigns:
		res.Unchanged = owner
	case len(owner) == 0:
		res.Unchanged = current
	default:
		res.Changed = owner
	}
	if len(res.Changed)+len(res.Unchanged) == 0 {
		err = fmt.Errorf("replace: %w", quarry.ErrNotFound)
		return quarry.UpdateResult[T]{}, err
	}
	if plan.Current == nil {
		err = plan.Judge(owner)
		if err != nil {
			return quarry.UpdateResult[T]{}, err
		}
	}
	if !plan.HasRelations() {
		return res, nil
	}
	err = relateReplaced(ctx, tx, query, r, plan, &res)
	return res, err
}

// relateReplaced runs plan's relation statements for res's row, then the
// version bump of a row Owner left whose pairs they changed, then the
// reread (runReplacePlan).
func relateReplaced[T any](ctx context.Context, tx *sql.Tx, query func(quarry.Statement) ([]T, error), r *quarry.Resource[T], plan *quarry.ReplacePlan[T], res *quarry.UpdateResult[T]) error {
	owners, err := rowKeys(r, slices.Concat(res.Changed, res.Unchanged))
	if err != nil {
		return err
	}
	relations, err := plan.Relations(owners)
	if err != nil {
		return err
	}
	for _, stmt := range relations {
		var result sql.Result
		result, err = tx.ExecContext(ctx, stmt.SQL, stmt.Args...)
		if err != nil {
			return err
		}
		var n int64
		n, err = result.RowsAffected()
		if err != nil {
			return err
		}
		res.RelationRows += n
	}
	if len(res.Unchanged) > 0 && res.RelationRows > 0 {
		bump, bumpErr := plan.Bump(owners)
		if bumpErr != nil {
			return bumpErr
		}
		if bump != nil {
			res.Changed, err = query(*bump)
			if err != nil {
				return err
			}
			res.Unchanged = nil
		}
	}
	changed := res.Changed != nil
	reread, err := plan.Reread(owners)
	if err != nil || reread == nil {
		return err
	}
	rows, err := query(*reread)
	if err != nil {
		return err
	}
	if changed {
		res.Changed = rows
		return nil
	}
	res.Unchanged = rows
	return nil
}
