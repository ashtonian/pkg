//go:build integration

package corpus

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/exchange"
	"github.com/ashtonian/pkg/quarry/exchange/exchangetest"
	"github.com/ashtonian/pkg/quarry/internal/canonical"
	"github.com/ashtonian/pkg/quarry/patch"
)

// The cases of quarry.Judge: an application's function holds the rows an
// update leaves to its own rules before any is written, with the
// constraints their patches break left to it (quarry.WithPatchFindings).

// judgedItem is a row of jd_items: a column per kind of constraint a patch
// declares, a document, timestamps, and the columns quarry writes itself.
type judgedItem struct {
	ID        string         `json:"id"         db:"id"         quarry:"filter,sort"`
	TenantID  string         `json:"-"          db:"tenant_id"`
	Name      string         `json:"name"       db:"name"       quarry:"filter,patch" maxlen:"8"`
	Mode      string         `json:"mode"       db:"mode"       quarry:"patch" enum:"on,off"`
	Rank      int64          `json:"rank"       db:"rank"       quarry:"patch" min:"1" max:"9"`
	Tags      []string       `json:"tags"       db:"tags"       quarry:"patch" minitems:"1"`
	Attrs     map[string]any `json:"attrs"      db:"attrs"      quarry:"patch"`
	DueAt     *time.Time     `json:"due_at"     db:"due_at"     quarry:"patch"`
	Seen      []time.Time    `json:"seen"       db:"seen"       quarry:"patch"`
	Version   int64          `json:"version"    db:"version"`
	UpdatedAt *time.Time     `json:"updated_at" db:"updated_at"`
	DeletedAt *time.Time     `json:"deleted_at" db:"deleted_at"`
}

const judgedItems = 6

func judgedItemID(item judgedItem) string { return item.ID }

// openJudged opens jd_items on b: j1 to j6 of tenant t1, the last deleted.
func openJudged(t *testing.T, b sqlBackend) (*quarry.Resource[judgedItem], *sql.DB) {
	t.Helper()
	p, db := b.open(t)
	rows := sqlTable{name: "jd_items", key: []string{"id"}, columns: []sqlColumn{
		column[string]("id"), column[string]("tenant_id").required(), column[string]("name").required(), column[string]("mode").required(),
		column[int64]("rank").required(), column[[]string]("tags").required(), column[map[string]any]("attrs").required(),
		column[time.Time]("due_at"), column[[]time.Time]("seen").required(),
		column[int64]("version").required(), column[time.Time]("updated_at"), column[time.Time]("deleted_at"),
	}}
	deleted := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
	seeds := make([][]any, judgedItems)
	for i := range seeds {
		seeds[i] = []any{fmt.Sprintf("j%d", i+1), "t1", "old", "on", int64(i + 1), []string{"a"}, `{"color":"red","size":{"w":1}}`, nil, []time.Time{}, int64(1), nil, nil}
	}
	seeds[judgedItems-1][11] = deleted
	b.load(t, db, rows, seeds)
	r, err := quarry.New[judgedItem](p, "jd_items", quarry.TenantColumn("tenant_id"), quarry.DeletedColumn("deleted_at"),
		quarry.UpdatedAt("updated_at"), quarry.VersionColumn("version"), quarry.CustomizeSchemas(func(s quarry.Schemas) error {
			ops := []patch.PatchOp{patch.PatchOpAdd, patch.PatchOpReplace, patch.PatchOpRemove}
			err := s.Patch.AddPath("/attrs/**", &patch.PathSchema{AllowedOps: ops, DataType: core.FieldTypeAny, SQLColumn: "attrs"})
			return err
		}))
	require.NoError(t, err)
	require.NoError(t, p.Check(t.Context()))
	return r, db
}

// judgedPatch is body, a merge patch or a JSON Patch of jd_items, parsed
// with its broken constraints kept.
func judgedPatch(t *testing.T, r *quarry.Resource[judgedItem], body string) *patch.ParsedPatch {
	t.Helper()
	parse := r.ParseMergePatch
	if strings.HasPrefix(body, "[") {
		parse = r.ParsePatch
	}
	parsed, err := parse([]byte(body), quarry.WithPatchFindings())
	require.NoError(t, err, body)
	return parsed
}

// judgments records what a Judge's function was called with, and refuses
// with err what refuses says.
type judgments[T any] struct {
	calls   [][]quarry.JudgedRow[T]
	err     error
	refuses func(row quarry.JudgedRow[T]) bool
}

func (j *judgments[T]) judge(_ context.Context, rows []quarry.JudgedRow[T]) error {
	j.calls = append(j.calls, rows)
	if j.refuses == nil {
		return j.err
	}
	if slices.ContainsFunc(rows, j.refuses) {
		return j.err
	}
	return nil
}

// keys are the keys of call's rows, in order.
func (j *judgments[T]) keys(call int) []string {
	var keys []string
	for _, row := range j.calls[call] {
		keys = append(keys, fmt.Sprint(row.Key...))
	}
	slices.Sort(keys)
	return keys
}

// judgeRefusalWritesNothing: an update whose judge refuses one of its rows
// writes none of them, whatever it targets, and returns the judge's error
// as it is: no write wraps it, and no provider joins the rollback to it. A
// batch is judged whole, every chunk read, before its first row is
// written.
func judgeRefusalWritesNothing(t *testing.T, engine Engine) {
	recorder := &stageRecorder{}
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		r, db := openJudged(t, b)
		ctx := t.Context()
		t1 := quarry.Scope{Tenant: "t1"}
		rename := judgedPatch(t, r, `{"name":"new"}`)
		batch := func() []quarry.RowUpdate {
			rows := make([]quarry.RowUpdate, judgedItems-1)
			for i := range rows {
				rows[i] = quarry.RowUpdate{Key: quarry.Key{fmt.Sprintf("j%d", i+1)}, Patch: judgedPatch(t, r, fmt.Sprintf(`{"name":"new %d"}`, i+1))}
			}
			return rows
		}
		replacement, err := r.ParseReplace([]byte(`{"name":"new","mode":"off","rank":2,"tags":["b"],"attrs":{},"seen":[]}`))
		require.NoError(t, err)
		live := []string{"j1", "j2", "j3", "j4", "j5"}
		byFilter, err := r.ParseFilter(`{"name":"old"}`)
		require.NoError(t, err)
		tests := []struct {
			name    string
			refused string
			judged  []string
			update  func(opts ...quarry.UpdateOption) (quarry.UpdateResult[judgedItem], error)
		}{
			{"a key", "j5", []string{"j5"}, func(opts ...quarry.UpdateOption) (quarry.UpdateResult[judgedItem], error) {
				res, err := r.Update(ctx, rename, quarry.ByID("j5"), t1, opts...)
				return res, err
			}},
			{"keys", "j5", []string{"j1", "j5"}, func(opts ...quarry.UpdateOption) (quarry.UpdateResult[judgedItem], error) {
				res, err := r.Update(ctx, rename, quarry.ByIDs("j1", "j5"), t1, opts...)
				return res, err
			}},
			{"a filter", "j5", live, func(opts ...quarry.UpdateOption) (quarry.UpdateResult[judgedItem], error) {
				res, err := r.Update(ctx, rename, quarry.ByFilter(byFilter), t1, opts...)
				return res, err
			}},
			{"a batch", "j5", live, func(opts ...quarry.UpdateOption) (quarry.UpdateResult[judgedItem], error) {
				res, err := r.UpdateBatch(ctx, batch(), t1, opts...)
				return res, err
			}},
			{"a batch's later chunk", "j5", live, func(opts ...quarry.UpdateOption) (quarry.UpdateResult[judgedItem], error) {
				limited := append(slices.Clone(opts), quarry.WithLimits(quarry.Limits{MaxParameters: 16}))
				res, err := r.UpdateBatch(ctx, batch(), t1, limited...)
				return res, err
			}},
			{"a replace", "j5", []string{"j5"}, func(opts ...quarry.UpdateOption) (quarry.UpdateResult[judgedItem], error) {
				res, err := r.Replace(ctx, replacement, quarry.Key{"j5"}, t1, opts...)
				return res, err
			}},
			{"a restore", "j6", []string{"j6"}, func(opts ...quarry.UpdateOption) (quarry.UpdateResult[judgedItem], error) {
				res, err := r.Restore(ctx, quarry.ByID("j6"), t1, opts...)
				return res, err
			}},
		}
		for _, tt := range tests {
			for _, skip := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, skipping unchanged rows %t", tt.name, skip), func(t *testing.T) {
					var opts []quarry.UpdateOption
					if skip {
						opts = append(opts, quarry.SkipUnchanged())
					}
					before := b.tableRows(t, db, "jd_items", "id", "name", "mode", "version", "updated_at", "deleted_at")
					judged := &judgments[judgedItem]{err: &judgeRefused{id: tt.refused}, refuses: func(row quarry.JudgedRow[judgedItem]) bool {
						refused := row.Stored.ID == tt.refused
						return refused
					}}
					recorder.take(t)
					res, err := tt.update(append(opts, quarry.Judge(judged.judge))...)
					stages := recorder.take(t)
					assert.Same(t, judged.err, err, "the judge's error, as it is")
					assert.Empty(t, res)
					assert.Equal(t, before, b.tableRows(t, db, "jd_items", "id", "name", "mode", "version", "updated_at", "deleted_at"), "nothing is written")
					assert.NotContains(t, stageNames(stages), "owner", "nothing is sent to write")
					require.Len(t, judged.calls, 1, "one call for every row")
					assert.Equal(t, tt.judged, judged.keys(0))
				})
			}
		}

		t.Run("a batch's later chunk is one", func(t *testing.T) {
			plan, err := r.BuildUpdateBatch(batch(), t1, quarry.WithLimits(quarry.Limits{MaxParameters: 16}))
			require.NoError(t, err)
			assert.Greater(t, len(plan.Chunks), 1)
		})

		t.Run("no target, no call", func(t *testing.T) {
			judged := &judgments[judgedItem]{err: errors.New("called")}
			res, err := r.Update(ctx, rename, quarry.ByID("absent"), t1, quarry.Judge(judged.judge))
			require.NoError(t, err)
			assert.Empty(t, res)
			assert.Empty(t, judged.calls)
		})

		t.Run("each judge runs in turn until one refuses", func(t *testing.T) {
			first, second, third := &judgments[judgedItem]{}, &judgments[judgedItem]{err: errors.New("second")}, &judgments[judgedItem]{}
			_, err := r.Update(ctx, rename, quarry.ByID("j1"), t1, quarry.Judge(first.judge), quarry.Judge(second.judge), quarry.Judge(third.judge))
			assert.Same(t, second.err, err)
			assert.Len(t, first.calls, 1)
			assert.Len(t, second.calls, 1)
			assert.Empty(t, third.calls)
		})

		t.Run("in an application's transaction, which goes on", func(t *testing.T) {
			judged := &judgments[judgedItem]{err: errors.New("refused")}
			err := r.Provider().Transact(ctx, func(ctx context.Context, tx *quarry.Tx) error {
				in, err := r.In(tx)
				if err != nil {
					return err
				}
				_, err = in.Update(ctx, judgedPatch(t, r, `{"name":"kept"}`), quarry.ByID("j1"), t1)
				if err != nil {
					return err
				}
				_, err = in.Update(ctx, rename, quarry.ByIDs("j1", "j2"), t1, quarry.Judge(judged.judge))
				assert.Same(t, judged.err, err)
				return nil
			})
			require.NoError(t, err)
			require.Len(t, judged.calls, 1)
			names := map[string]string{}
			for _, row := range judged.calls[0] {
				names[row.Stored.ID] = row.Stored.Name
			}
			assert.Equal(t, map[string]string{"j1": "kept", "j2": "old"}, names, "the rows as the transaction holds them")
			got, err := r.Get(ctx, nil, quarry.Key{"j1"}, t1)
			require.NoError(t, err)
			assert.Equal(t, "kept", got.Item.Name)
		})
	}, observing(recorder))
}

// judgeRefused is an application's error, told apart by its identity.
type judgeRefused struct{ id string }

func (e *judgeRefused) Error() string {
	text := "refused " + e.id
	return text
}

// judgeSeesTheRowsTheUpdateReturns runs each stored patch case judged: the
// row the judge is shown is the one the update returns, but for the stamp
// and the counters, which it is shown as stored, and a decimal's scale; an
// update the stored row refuses fails as it does unjudged.
func judgeSeesTheRowsTheUpdateReturns(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		f := newStoredPatchFixture(t, b)
		require.NoError(t, f.r.Provider().Check(t.Context()))
		for _, tc := range storedPatchCases(t) {
			if tc.only != "" && tc.only != b.engine {
				continue
			}
			t.Run(tc.name, func(t *testing.T) {
				ctx := t.Context()
				parsed := f.parse(t, tc.body)
				f.reset(t, tc)
				stored, err := f.r.Get(ctx, nil, quarry.Key{int64(1)}, quarry.Scope{})
				require.NoError(t, err)
				judged := &judgments[storedPatchRow]{}
				res, err := f.r.Update(ctx, parsed, quarry.ByID(int64(1)), quarry.Scope{}, append(f.options(tc), quarry.Judge(judged.judge))...)
				if tc.refused != "" {
					require.Error(t, err)
					_, unjudged := f.r.Update(ctx, parsed, quarry.ByID(int64(1)), quarry.Scope{}, f.options(tc)...)
					require.Error(t, unjudged)
					assert.Equal(t, unjudged.Error(), err.Error())
					return
				}
				require.NoError(t, err)
				require.Len(t, judged.calls, 1)
				require.Len(t, judged.calls[0], 1)
				row := judged.calls[0][0]
				assert.Equal(t, quarry.Key{int64(1)}, row.Key)
				assert.Same(t, parsed, row.Patch)
				sameRow(t, stored.Item, row.Stored, "the row as it stands")

				returned := slices.Concat(res.Changed, res.Unchanged)
				require.Len(t, returned, 1)
				want := returned[0]
				server := append([]string{"updated_at", "version"}, tc.increments...)
				sameRow(t, want, row.Patched, "the row the update returns", server...)
				sameRow(t, row.Stored, row.Patched, "the server's columns as stored", otherColumns(want, server)...)
			})
		}
	})
}

// otherColumns are row's columns but those named.
func otherColumns(row any, named []string) []string {
	var others []string
	for f := range reflect.TypeOf(row).Fields() {
		name := f.Tag.Get("db")
		if !slices.Contains(named, name) {
			others = append(others, name)
		}
	}
	return others
}

// sameRow asserts that got holds want's value in every column but except's:
// a time by its instant, a decimal by its value, and a document's text and
// its numbers by what they say, wherever the field holds them.
func sameRow(t *testing.T, want, got any, what string, except ...string) {
	t.Helper()
	wanted, held := reflect.ValueOf(want), reflect.ValueOf(got)
	for f, value := range wanted.Fields() {
		name := f.Tag.Get("db")
		if slices.Contains(except, name) {
			continue
		}
		text, isText := value.Interface().(string)
		isText = isText && f.Type.Kind() == reflect.Interface && json.Valid([]byte(text))
		if isText {
			// An untyped document the driver read from a text column as text.
			gotText, _ := held.FieldByIndex(f.Index).Interface().(string)
			assert.Equal(t, documentValue(t, text), documentValue(t, gotText), "%s: column %s", what, name)
			continue
		}
		assert.Equal(t, compared(t, value), compared(t, held.FieldByIndex(f.Index)), "%s: column %s", what, name)
	}
}

// compared is v, a row's field, as sameRow compares it.
func compared(t *testing.T, v reflect.Value) any {
	t.Helper()
	switch held := v.Interface().(type) {
	case time.Time:
		text := core.FormatTimestamp(held)
		return text
	case decimal.Decimal:
		text := held.Rat().RatString()
		return text
	case json.RawMessage:
		if held == nil {
			return nil
		}
		document := []any{"a document", documentValue(t, string(held))}
		return document
	case json.Number:
		value := documentValue(t, held.String())
		return value
	}
	kind := v.Kind()
	switch kind {
	case reflect.Interface:
		if v.IsNil() {
			return nil
		}
		dynamic := compared(t, v.Elem())
		return dynamic
	case reflect.Map:
		if v.IsNil() {
			return nil
		}
		members := make(map[string]any, v.Len())
		for key, value := range v.Seq2() {
			members[key.String()] = compared(t, value)
		}
		return members
	case reflect.Pointer:
		if v.IsNil() {
			return nil
		}
		pointed := []any{"a pointer", compared(t, v.Elem())}
		return pointed
	case reflect.Slice:
		if v.IsNil() {
			return nil
		}
		elems := make([]any, v.Len())
		for i := range elems {
			elems[i] = compared(t, v.Index(i))
		}
		return elems
	case reflect.Struct:
		_, wrapped := core.NullWrapperOf(v.Type())
		if wrapped {
			fields := []any{compared(t, v.Field(0)), compared(t, v.Field(1))}
			return fields
		}
	}
	value := v.Interface()
	return value
}

// documentValue is the one text of the JSON value text holds: a number by its
// value, every digit counted, since a judge is shown the patch's spelling and
// the returned row holds the database's.
func documentValue(t *testing.T, text string) string {
	t.Helper()
	value, err := canonical.Text(canonical.Document, text)
	require.NoError(t, err, text)
	return value
}

// judgeSeesTimestampsAsTheDatabaseHoldsThem: a timestamp sent finer than
// the column keeps, or in another zone, is judged as the one the update
// returns, in a column of its own type, of a coarser one, and in an array;
// in a document it stays the text it was sent as.
func judgeSeesTimestampsAsTheDatabaseHoldsThem(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		backends := map[string]sqlBackend{"as declared": b}
		if b.postgresFamily() {
			backends["to the millisecond"] = b.with(storing(core.FieldTypeTimestamp, "TIMESTAMPTZ(3)"))
		}
		for name, on := range backends {
			t.Run(name, func(t *testing.T) {
				r, _ := openJudged(t, on)
				for _, sent := range []string{"2026-11-27T12:00:00.1234565Z", "2026-11-27T12:00:00.9999999Z", "2026-11-27T12:00:00.1235+02:00", "2026-11-27T12:00:00.0015005Z"} {
					judged := &judgments[judgedItem]{}
					body := fmt.Sprintf(`{"due_at":%[1]q,"seen":[%[1]q],"attrs":{"at":%[1]q}}`, sent)
					res, err := r.Update(t.Context(), judgedPatch(t, r, body), quarry.ByID("j1"), quarry.Scope{Tenant: "t1"}, quarry.Judge(judged.judge))
					require.NoError(t, err)
					require.Len(t, res.Changed, 1)
					require.Len(t, judged.calls, 1)
					sameRow(t, res.Changed[0], judged.calls[0][0].Patched, sent, "updated_at", "version")
				}
			})
		}
	})
}

// judgeHoldsWritersOneAfterTheOther: two updates of one row at once are
// judged one after the other, the second on the row the first left: the
// first holds the row's lock while its judge runs.
func judgeHoldsWritersOneAfterTheOther(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		r, db := openJudged(t, b)
		ctx := t.Context()
		t1 := quarry.Scope{Tenant: "t1"}
		judging, release := make(chan struct{}), make(chan struct{})
		firstDone, secondDone := make(chan error, 1), make(chan error, 1)
		first := func(_ context.Context, rows []quarry.JudgedRow[judgedItem]) error {
			close(judging)
			<-release
			return nil
		}
		// The second is judged again where its transaction runs again, so its
		// last call is the one that let it write.
		second := &judgments[judgedItem]{}
		firstPatch, secondPatch := judgedPatch(t, r, `{"name":"first"}`), judgedPatch(t, r, `{"rank":7}`)
		go func() {
			_, err := r.Update(ctx, firstPatch, quarry.ByID("j1"), t1, quarry.Judge(first))
			firstDone <- err
		}()
		select {
		case <-judging:
		case err := <-firstDone:
			require.FailNow(t, "the first update ended unjudged", "%v", err)
		}
		update := func() {
			_, err := r.Update(ctx, secondPatch, quarry.ByID("j1"), t1, quarry.Judge(second.judge))
			secondDone <- err
		}
		go update()
		if b.postgresFamily() {
			awaitRowLockWaiter(t, b, db, "jd_items")
		}
		select {
		case err := <-secondDone:
			assert.Fail(t, "the second update ended while the first was judged", "%v", err)
		default:
		}
		close(release)
		require.NoError(t, <-firstDone)
		require.NoError(t, <-secondDone)
		require.NotEmpty(t, second.calls)
		row := second.calls[len(second.calls)-1][0]
		assert.Equal(t, "first", row.Stored.Name, "the second is judged on the row the first left")
		assert.Equal(t, int64(2), row.Stored.Version)
		assert.Equal(t, "first", row.Patched.Name)
		assert.Equal(t, int64(7), row.Patched.Rank)
	})
}

// judgeSendsNoStatementMore: an update that reads its targets before it
// writes them, as SkipUnchanged does, sends the same statements judged and
// not; one that writes a row by its key alone reads it first.
func judgeSendsNoStatementMore(t *testing.T, engine Engine) {
	recorder := &stageRecorder{}
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		r, _ := openJudged(t, b)
		ctx := t.Context()
		t1 := quarry.Scope{Tenant: "t1"}
		byFilter, err := r.ParseFilter(`{"id":{"$in":["j1","j2"]}}`)
		require.NoError(t, err)
		accept := quarry.Judge(func(context.Context, []quarry.JudgedRow[judgedItem]) error { return nil })
		statements := func(t *testing.T, body string, target quarry.Target, opts ...quarry.UpdateOption) []string {
			t.Helper()
			parsed := judgedPatch(t, r, body)
			recorder.take(t)
			_, err := r.Update(ctx, parsed, target, t1, opts...)
			require.NoError(t, err)
			stages := recorder.take(t)
			var sent []string
			for _, name := range stageNames(stages) {
				if name != "acquire" {
					sent = append(sent, name)
				}
			}
			return sent
		}
		written := []string{"begin", "current", "owner", "commit"}
		for _, tt := range []struct {
			name, body     string
			target         quarry.Target
			opts           []quarry.UpdateOption
			plain, judging []string
		}{
			{"a key, skipping unchanged rows", `{"name":"%d"}`, quarry.ByID("j1"), []quarry.UpdateOption{quarry.SkipUnchanged()}, written, written},
			{"keys, skipping unchanged rows", `{"name":"%d"}`, quarry.ByIDs("j1", "j2"), []quarry.UpdateOption{quarry.SkipUnchanged()}, written, written},
			{"a filter, skipping unchanged rows", `{"name":"%d"}`, quarry.ByFilter(byFilter), []quarry.UpdateOption{quarry.SkipUnchanged()}, written, written},
			{"a filter", `{"name":"%d"}`, quarry.ByFilter(byFilter), nil, []string{"begin", "lock", "owner", "commit"}, written},
			{"a document's member", `[{"op":"replace","path":"/attrs/color","value":"%d"}]`, quarry.ByID("j1"), nil,
				[]string{"begin", "current", "conflict", "owner", "commit"}, []string{"begin", "current", "conflict", "owner", "commit"}},
			{"a key", `{"name":"%d"}`, quarry.ByID("j1"), nil, []string{"begin", "owner", "commit"}, written},
			{"an empty patch", `{}`, quarry.ByID("j1"), nil, []string{"begin", "owner", "commit"}, []string{"begin", "owner", "commit"}},
		} {
			t.Run(tt.name, func(t *testing.T) {
				plain := statements(t, strings.ReplaceAll(tt.body, "%d", "1"), tt.target, tt.opts...)
				judging := statements(t, strings.ReplaceAll(tt.body, "%d", "2"), tt.target, append(tt.opts, accept)...)
				assert.Equal(t, tt.plain, plain, "unjudged")
				assert.Equal(t, tt.judging, judging, "judged")
			})
		}
		t.Run("a batch", func(t *testing.T) {
			batch := func(name string) []quarry.RowUpdate {
				rows := []quarry.RowUpdate{
					{Key: quarry.Key{"j1"}, Patch: judgedPatch(t, r, `{"name":"`+name+`"}`)},
					{Key: quarry.Key{"j2"}, Patch: judgedPatch(t, r, `{"rank":4}`)},
				}
				return rows
			}
			recorder.take(t)
			_, err := r.UpdateBatch(ctx, batch("plain"), t1)
			require.NoError(t, err)
			plain := stageNames(recorder.take(t))
			_, err = r.UpdateBatch(ctx, batch("judged"), t1, accept)
			require.NoError(t, err)
			assert.Equal(t, plain, stageNames(recorder.take(t)))
		})
	}, observing(recorder))
}

// judgeDecidesFindings: a patch parsed with the constraints it breaks is
// written by a judged update alone. Every other write refuses it with
// nothing written (quarry.ErrUnjudged), and so does every build; the judge
// is shown each constraint of each row's patch, and what it accepts is
// written, but for a null its column cannot hold.
func judgeDecidesFindings(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		r, db := openJudged(t, b)
		ctx := t.Context()
		t1 := quarry.Scope{Tenant: "t1"}
		const body = `{"mode":"idle","name":"far too long","rank":12,"tags":[]}`
		_, err := r.ParseMergePatch([]byte(body))
		assert.Equal(t, patch.ECodePatchValueInvalid.String(), codeOf(t, err))
		broken := judgedPatch(t, r, body)
		batch := []quarry.RowUpdate{{Key: quarry.Key{"j1"}, Patch: judgedPatch(t, r, `{"name":"ok"}`)}, {Key: quarry.Key{"j2"}, Patch: broken}}
		byFilter, err := r.ParseFilter(`{"name":"old"}`)
		require.NoError(t, err)
		columns := []string{"id", "name", "mode", "rank", "version"}
		before := b.tableRows(t, db, "jd_items", columns...)
		accept := quarry.Judge(func(context.Context, []quarry.JudgedRow[judgedItem]) error { return nil })
		for name, write := range map[string]func() error{
			"Update by key": func() error {
				_, err := r.Update(ctx, broken, quarry.ByID("j1"), t1)
				return err
			},
			"Update by filter": func() error {
				_, err := r.Update(ctx, broken, quarry.ByFilter(byFilter), t1, quarry.SkipUnchanged())
				return err
			},
			"UpdateBatch": func() error {
				_, err := r.UpdateBatch(ctx, batch, t1)
				return err
			},
			"BuildUpdate": func() error {
				_, err := r.BuildUpdate(broken, quarry.ByID("j1"), t1)
				return err
			},
			"BuildUpdateBatch": func() error {
				_, err := r.BuildUpdateBatch(batch, t1)
				return err
			},
			"ApplyValidatedPatch": func() error {
				_, err := r.ApplyValidatedPatch(broken, judgedItem{})
				return err
			},
		} {
			require.ErrorIs(t, write(), quarry.ErrUnjudged, name)
		}
		for name, build := range map[string]func() error{
			"BuildUpdate": func() error {
				_, err := r.BuildUpdate(broken, quarry.ByID("j1"), t1, accept)
				return err
			},
			"BuildUpdateBatch": func() error {
				_, err := r.BuildUpdateBatch(batch, t1, accept)
				return err
			},
			"BuildRestore": func() error {
				_, err := r.BuildRestore(quarry.ByID("j6"), t1, accept)
				return err
			},
			"BuildReplace": func() error {
				req, err := r.ParseReplace([]byte(`{"name":"new","mode":"off","rank":2,"tags":["b"],"attrs":{},"seen":[]}`))
				require.NoError(t, err)
				_, err = r.BuildReplace(ctx, req, quarry.Key{"j1"}, t1, accept)
				return err
			},
		} {
			require.ErrorContains(t, build(), "quarry: jd_items: "+name+": a build runs nothing, so it cannot call Judge's function", name)
		}
		_, err = r.Update(ctx, broken, quarry.ByID("j1"), t1, quarry.Judge(func(context.Context, []quarry.JudgedRow[stampedRow]) error { return nil }))
		require.ErrorContains(t, err, "Judge takes rows of corpus.stampedRow, and the resource's are corpus.judgedItem")
		_, err = r.Update(ctx, broken, quarry.ByID("j1"), t1, quarry.Judge[judgedItem](nil))
		require.ErrorContains(t, err, "Judge needs a function")

		null := judgedPatch(t, r, `{"mode":null,"rank":12}`)
		judged := &judgments[judgedItem]{}
		_, err = r.Update(ctx, null, quarry.ByID("j1"), t1, quarry.Judge(judged.judge))
		assert.Equal(t, patch.ECodePatchValueInvalid.String(), codeOf(t, err))
		require.ErrorContains(t, err, "/mode")
		require.Len(t, judged.calls, 1, "the judge is shown the null")
		assert.Equal(t, before, b.tableRows(t, db, "jd_items", columns...), "nothing is written")

		judged = &judgments[judgedItem]{}
		res, err := r.UpdateBatch(ctx, batch, t1, quarry.Judge(judged.judge))
		require.NoError(t, err)
		require.Len(t, res.Changed, 2)
		require.Len(t, judged.calls, 1)
		found := map[string][]string{}
		for _, row := range judged.calls[0] {
			found[row.Stored.ID] = []string{}
			for _, finding := range row.Patch.Findings() {
				found[row.Stored.ID] = append(found[row.Stored.ID], finding.Path+" "+finding.Constraint)
			}
		}
		assert.Equal(t, map[string][]string{
			"j1": {},
			"j2": {"/mode " + core.ConstraintEnum, "/name " + core.ConstraintMaxLen, "/rank " + core.ConstraintMax, "/tags " + core.ConstraintMinItems},
		}, found)
		for _, row := range res.Changed {
			if row.ID == "j2" {
				assert.Equal(t, "idle", row.Mode)
				assert.Equal(t, int64(12), row.Rank)
			}
		}
	})
}

// judgedPlace is a row of jd_places: a document whose type writes one
// member always and leaves the others out when they are empty, and one of
// entries that write both their members.
type judgedPlace struct {
	ID      string                   `json:"id"      db:"id"      quarry:"filter"`
	Mode    string                   `json:"mode"    db:"mode"    quarry:"filter,patch" enum:"on,off"`
	Profile judgedProfile            `json:"profile" db:"profile" quarry:"patch"`
	Sites   map[string]judgedAddress `json:"sites"   db:"sites"   quarry:"patch"`
}

type judgedProfile struct {
	Name    string            `json:"name"`
	Limit   int               `json:"limit,omitempty"`
	Labels  map[string]string `json:"labels,omitempty"`
	Address *judgedAddress    `json:"address,omitempty"`
}

type judgedAddress struct {
	City string `json:"city"`
	Zip  string `json:"zip"`
}

// judgeSeesTheDocumentItCannotAccept: a patch that could leave a typed
// document as its type never writes it, without a member the type always
// writes or with an empty one it leaves out, is shown to the judge as any
// finding is, with the document it leaves. The judge's own refusal is the
// update's; the row it accepts is refused with the parse's error, whatever
// the update targets and though the stored row completes the merge, and
// nothing is written.
func judgeSeesTheDocumentItCannotAccept(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, db := b.open(t)
		bare := judgedPlace{ID: "bare", Mode: "on", Profile: judgedProfile{Name: "Ann"}, Sites: map[string]judgedAddress{}}
		whole := judgedPlace{
			ID: "whole", Mode: "on",
			Profile: judgedProfile{Name: "Bo", Labels: map[string]string{"a": "b"}, Address: &judgedAddress{City: "Oslo", Zip: "0150"}},
			Sites:   map[string]judgedAddress{"hq": {City: "Rome", Zip: "00118"}},
		}
		rows := sqlTable{name: "jd_places", key: []string{"id"}, columns: []sqlColumn{
			column[string]("id"), column[string]("mode").required(), column[judgedProfile]("profile").required(),
			column[map[string]judgedAddress]("sites").required(),
		}}
		b.load(t, db, rows, recordRows(t, rows, []judgedPlace{bare, whole}))
		r, err := quarry.New[judgedPlace](p, "jd_places", quarry.CustomizeSchemas(func(s quarry.Schemas) error {
			ops := []patch.PatchOp{patch.PatchOpAdd, patch.PatchOpReplace, patch.PatchOpRemove}
			err := s.Patch.AddPath("/profile/**", &patch.PathSchema{AllowedOps: ops, DataType: core.FieldTypeAny, SQLColumn: "profile"})
			return err
		}))
		require.NoError(t, err)
		require.NoError(t, p.Check(t.Context()))
		ctx := t.Context()
		on, err := r.ParseFilter(`{"mode":"on"}`)
		require.NoError(t, err)
		stored := func() [][]any {
			rows := b.tableRows(t, db, "jd_places", "id", "mode", "profile", "sites")
			return rows
		}
		before := stored()

		tests := []struct {
			name, body string
			row        judgedPlace
			findings   []string // each finding's constraint or member
			patched    func(row *judgedPlace)
		}{
			{"a member removed", `{"profile":{"name":null}}`, bare, []string{"/profile/name"}, func(row *judgedPlace) { row.Profile.Name = "" }},
			{"a member removed beside a broken enum", `{"profile":{"name":null},"mode":"idle"}`, bare, []string{core.ConstraintEnum, "/profile/name"}, func(row *judgedPlace) {
				row.Mode, row.Profile.Name = "idle", ""
			}},
			{"an object the row lacks, in part", `{"profile":{"address":{"city":"Bergen"}}}`, bare, []string{"/profile/address/zip"}, func(row *judgedPlace) {
				row.Profile.Address = &judgedAddress{City: "Bergen"}
			}},
			{"an object the row holds, in part", `{"profile":{"address":{"city":"Bergen"}}}`, whole, []string{"/profile/address/zip"}, func(row *judgedPlace) {
				row.Profile.Address = &judgedAddress{City: "Bergen", Zip: "0150"}
			}},
			{"an entry the row lacks, in part", `{"sites":{"lab":{"zip":"75001"}}}`, whole, []string{"/sites/lab/city"}, func(row *judgedPlace) {
				row.Sites = map[string]judgedAddress{"hq": {City: "Rome", Zip: "00118"}, "lab": {Zip: "75001"}}
			}},
			{"an empty member the type leaves out", `{"profile":{"limit":0}}`, bare, []string{"/profile/limit"}, func(*judgedPlace) {}},
			{"a map's last entry removed", `{"profile":{"labels":{"a":null}}}`, whole, []string{"/profile/labels"}, func(row *judgedPlace) { row.Profile.Labels = map[string]string{} }},
			{"a JSON Patch removing a member", `[{"op":"remove","path":"/profile/name"}]`, whole, []string{"/profile/name"}, func(row *judgedPlace) { row.Profile.Name = "" }},
			{"a JSON Patch removing a nested member beside a broken enum", `[{"op":"remove","path":"/profile/address/zip"},{"op":"replace","path":"/mode","value":"idle"}]`, whole,
				[]string{"/profile/address/zip", core.ConstraintEnum}, func(row *judgedPlace) {
					row.Mode, row.Profile.Address = "idle", &judgedAddress{City: "Oslo"}
				}},
			{"a JSON Patch adding an empty member the type leaves out", `[{"op":"add","path":"/profile/limit","value":0}]`, bare, []string{"/profile/limit"}, func(*judgedPlace) {}},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				parse, batches := r.ParseMergePatch, true
				if strings.HasPrefix(tt.body, "[") {
					// A batch writes no document member the stored row decides.
					parse, batches = r.ParsePatch, false
				}
				_, plain := parse([]byte(tt.body))
				assert.Equal(t, patch.ECodePatchValueInvalid.String(), codeOf(t, plain))
				parsed, err := parse([]byte(tt.body), quarry.WithPatchFindings())
				require.NoError(t, err)
				var found []string
				var refusal *core.Error
				for _, finding := range parsed.Findings() {
					found = append(found, finding.Constraint+finding.Member)
					if finding.Member != "" {
						refusal = finding.Err
					}
				}
				assert.Equal(t, tt.findings, found)
				require.ErrorContains(t, plain, refusal.Error())
				patched := tt.row
				tt.patched(&patched)

				key := quarry.Key{tt.row.ID}
				batch := []quarry.RowUpdate{{Key: key, Patch: parsed}}
				writes := map[string]func(opts ...quarry.UpdateOption) error{
					"by key": func(opts ...quarry.UpdateOption) error {
						_, err := r.Update(ctx, parsed, quarry.ByID(tt.row.ID), quarry.Scope{}, opts...)
						return err
					},
					"by key, skipping unchanged rows": func(opts ...quarry.UpdateOption) error {
						_, err := r.Update(ctx, parsed, quarry.ByID(tt.row.ID), quarry.Scope{}, append(opts, quarry.SkipUnchanged())...)
						return err
					},
				}
				if batches {
					writes["by filter"] = func(opts ...quarry.UpdateOption) error {
						_, err := r.Update(ctx, parsed, quarry.ByFilter(on), quarry.Scope{}, opts...)
						return err
					}
					writes["a batch"] = func(opts ...quarry.UpdateOption) error {
						_, err := r.UpdateBatch(ctx, batch, quarry.Scope{}, opts...)
						return err
					}
				}
				for name, write := range writes {
					require.ErrorIs(t, write(), quarry.ErrUnjudged, name)

					refused := &judgments[judgedPlace]{err: errors.New("the application's own")}
					assert.Same(t, refused.err, write(quarry.Judge(refused.judge)), name)

					accepted := &judgments[judgedPlace]{}
					assert.Same(t, refusal, write(quarry.Judge(accepted.judge)), name)
					require.Len(t, accepted.calls, 1, name)
					seen := slices.IndexFunc(accepted.calls[0], func(row quarry.JudgedRow[judgedPlace]) bool {
						isTarget := row.Stored.ID == tt.row.ID
						return isTarget
					})
					require.GreaterOrEqual(t, seen, 0, name)
					assert.Equal(t, tt.row, accepted.calls[0][seen].Stored, name)
					assert.Equal(t, patched, accepted.calls[0][seen].Patched, name)
				}
				_, err = r.BuildUpdate(parsed, quarry.ByID(tt.row.ID), quarry.Scope{})
				require.ErrorIs(t, err, quarry.ErrUnjudged)
				_, err = r.BuildUpdateBatch(batch, quarry.Scope{})
				require.ErrorIs(t, err, quarry.ErrUnjudged)
				_, err = r.ApplyValidatedPatch(parsed, tt.row)
				require.ErrorIs(t, err, quarry.ErrUnjudged)
				assert.Equal(t, before, stored(), "nothing is written")
			})
		}

		t.Run("a body written whole is refused as ever", func(t *testing.T) {
			const body = `{"id":"new","mode":"on","profile":{"name":"n","limit":"many"},"sites":{}}`
			_, plain := r.ParseCreate([]byte(body))
			require.Error(t, plain)
			_, err := r.ParseCreate([]byte(body), quarry.WithPatchFindings())
			require.EqualError(t, err, plain.Error())
		})
	})
}

// judgeRunsAgainWithTheUpdate: an update CockroachDB aborts to keep
// transactions serializable is judged again as it runs again, on the rows
// the new attempt reads, and one the judge refuses is not run again,
// though its error wraps quarry.ErrSerialization.
func judgeRunsAgainWithTheUpdate(t *testing.T, engine Engine) {
	const setting = "inject_retry_errors_on_commit_enabled"
	observer := &retryInjector{setting: setting, between: []string{`UPDATE jd_items SET name = 'between' WHERE id = 'j1'`}}
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		r, db := openJudged(t, b)
		t1 := quarry.Scope{Tenant: "t1"}
		observer.arm(t, db, 1)
		judged := &judgments[judgedItem]{}
		res, err := r.Update(t.Context(), judgedPatch(t, r, `{"rank":7}`), quarry.ByID("j1"), t1, quarry.Judge(judged.judge))
		require.NoError(t, err)
		require.NoError(t, observer.err)
		require.Len(t, res.Changed, 1)
		assert.Equal(t, int64(2), res.Changed[0].Version, "written once")
		require.Len(t, judged.calls, 2)
		assert.Equal(t, "old", judged.calls[0][0].Stored.Name)
		assert.Equal(t, "between", judged.calls[1][0].Stored.Name)

		refused := &judgments[judgedItem]{err: fmt.Errorf("elsewhere: %w", quarry.ErrSerialization)}
		observer.take(t)
		_, err = r.Update(t.Context(), judgedPatch(t, r, `{"rank":8}`), quarry.ByID("j1"), t1, quarry.Judge(refused.judge))
		assert.Same(t, refused.err, err)
		assert.Len(t, refused.calls, 1, "a refusal is not run again")
		assert.Equal(t, []string{"1 acquire", "1 begin", "1 current", "1 rollback"}, attemptStages(observer.take(t)))
	}, observing(observer), sessionParams(Cockroach, map[string]string{setting: "true"}), func(b *sqlBackend) { b.variant.MaxConns = 1 })
}

// judgeSeesReplacesAndRestores: a replace's judge sees the row its body
// makes, the members it resets included, and a restore's the row brought
// back, as each returns it.
func judgeSeesReplacesAndRestores(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		r, _ := openJudged(t, b)
		ctx := t.Context()
		t1 := quarry.Scope{Tenant: "t1"}
		req, err := r.ParseReplace([]byte(`{"name":"new","mode":"off","rank":2,"tags":["b"],"attrs":{"k":[1,{"a":null}]},"seen":[]}`))
		require.NoError(t, err)
		judged := &judgments[judgedItem]{}
		res, err := r.Replace(ctx, req, quarry.Key{"j1"}, t1, quarry.Judge(judged.judge))
		require.NoError(t, err)
		require.Len(t, res.Changed, 1)
		require.Len(t, judged.calls, 1)
		sameRow(t, res.Changed[0], judged.calls[0][0].Patched, "the replaced row", "updated_at", "version")

		judged = &judgments[judgedItem]{}
		res, err = r.Restore(ctx, quarry.ByIDs("j2", "j6"), t1, quarry.Judge(judged.judge))
		require.NoError(t, err)
		assert.Equal(t, []string{"j6"}, sortedIDs(res.Changed, judgedItemID))
		assert.Equal(t, []string{"j2"}, sortedIDs(res.Unchanged, judgedItemID))
		require.Len(t, judged.calls, 1)
		assert.Equal(t, []string{"j2", "j6"}, judged.keys(0), "a row left unchanged is judged too")
		for _, row := range judged.calls[0] {
			assert.Nil(t, row.Patched.DeletedAt)
			assert.Equal(t, row.Stored.ID == "j6", row.Stored.DeletedAt != nil)
		}
	})
}

// judgeThroughRoutes: the routes run each update, replace and restore under
// the options an application gives for its request
// (exchange.WithUpdateOptions), a patch parsed with the findings its parse
// options keep: the judge's own quarry.Error is the answer's problem, and
// any other error the application's, with nothing written.
func judgeThroughRoutes(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		r, db := openJudged(t, b)
		refused := errors.New("the application's own")
		var judged []string
		var answer func(row quarry.JudgedRow[judgedItem]) error
		judge := quarry.Judge(func(_ context.Context, rows []quarry.JudgedRow[judgedItem]) error {
			for _, row := range rows {
				judged = append(judged, fmt.Sprintf("%s %s", row.Stored.ID, row.Patched.Mode))
				err := answer(row)
				if err != nil {
					return err
				}
			}
			return nil
		})
		routes, err := exchange.Routes(r, func(context.Context, exchange.Request) (quarry.Scope, error) {
			scope := quarry.Scope{Tenant: "t1"}
			return scope, nil
		}, exchange.WithPatchOptions(func(context.Context, exchange.Request) ([]quarry.PatchOption, error) {
			opts := []quarry.PatchOption{quarry.WithPatchFindings()}
			return opts, nil
		}), exchange.WithUpdateOptions(func(context.Context, exchange.Request) ([]quarry.UpdateOption, error) {
			opts := []quarry.UpdateOption{judge}
			return opts, nil
		}))
		require.NoError(t, err)
		router, err := exchangetest.NewRouter(exchangetest.Mount{Prefix: "/items", Routes: routes})
		require.NoError(t, err)
		findings := func(row quarry.JudgedRow[judgedItem]) error {
			for _, finding := range row.Patch.Findings() {
				return finding.Err
			}
			return nil
		}
		accept := func(quarry.JudgedRow[judgedItem]) error { return nil }
		refuse := func(quarry.JudgedRow[judgedItem]) error { return refused }
		const whole = `{"name":"new","mode":"off","rank":2,"tags":["b"],"attrs":{},"seen":[]}`
		for _, tt := range []struct {
			name, method, path, body string
			ids                      []string
			answer                   func(row quarry.JudgedRow[judgedItem]) error
			judged                   []string
			status                   int
		}{
			{"a patch its findings refuse", http.MethodPatch, "/items/j1", `{"mode":"idle"}`, nil, findings, []string{"j1 idle"}, http.StatusUnprocessableEntity},
			{"a patch the application refuses", http.MethodPatch, "/items/j1", `{"mode":"idle"}`, nil, refuse, []string{"j1 idle"}, 0},
			{"a patch", http.MethodPatch, "/items/j1", `{"mode":"idle"}`, nil, accept, []string{"j1 idle"}, http.StatusOK},
			{"a batch", http.MethodPatch, "/items", `{"mode":"idle"}`, []string{"j2", "j3"}, accept, []string{"j2 idle", "j3 idle"}, http.StatusOK},
			{"a replace", http.MethodPut, "/items/j4", whole, nil, accept, []string{"j4 off"}, http.StatusOK},
			{"a replace refused", http.MethodPut, "/items/j5", whole, nil, refuse, []string{"j5 off"}, 0},
			{"a restore", http.MethodPost, "/items/j6/restore", "", nil, accept, []string{"j6 on"}, http.StatusOK},
		} {
			t.Run(tt.name, func(t *testing.T) {
				judged, answer = nil, tt.answer
				columns := []string{"id", "name", "mode", "version", "deleted_at"}
				before := b.tableRows(t, db, "jd_items", columns...)
				req := exchangetest.Request{Method: tt.method, Path: tt.path}
				if tt.ids != nil {
					req.Query = map[string][]string{"id[]": tt.ids}
				}
				if tt.body != "" {
					req.ContentType, req.Body = "application/json", json.RawMessage(tt.body)
				}
				res, err := exchangetest.Record(t.Context(), router, req)
				slices.Sort(judged)
				assert.Equal(t, tt.judged, judged)
				if tt.status == 0 {
					require.ErrorIs(t, err, refused)
				} else {
					require.NoError(t, err)
					require.Equal(t, tt.status, res.Status, string(res.Body))
				}
				after := b.tableRows(t, db, "jd_items", columns...)
				if tt.status == http.StatusOK {
					assert.NotEqual(t, before, after)
					return
				}
				assert.Equal(t, before, after, "nothing is written")
			})
		}
	})
}
