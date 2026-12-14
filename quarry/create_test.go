//go:build unit

package quarry_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/patch"
)

// issues is the issue resource on PostgreSQL's compiler, declared with
// issueOptions and opts.
func issues(t *testing.T, opts ...quarry.Option) *quarry.Resource[issue] {
	t.Helper()
	all := slices.Concat(newOptions(issueOptions()...), opts)
	r, err := quarry.New[issue](onPostgres, "tickets", all...)
	require.NoError(t, err)
	return r
}

// newOptions are opts as New's options.
func newOptions[O quarry.Option](opts ...O) []quarry.Option {
	all := make([]quarry.Option, len(opts))
	for i, opt := range opts {
		all[i] = opt
	}
	return all
}

// requireFieldCode requires err to be a *core.Error of code, naming field
// (none when field is empty).
func requireFieldCode(t *testing.T, err error, code core.Code, field string) {
	t.Helper()
	pe, ok := errors.AsType[*core.Error](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, code.String(), pe.Code, pe.Message)
	if field != "" {
		assert.Equal(t, field, pe.Details[core.DetailField], pe.Message)
	}
}

// codedError is err, which requireFieldCode holds to code and field, as
// its *core.Error.
func codedError(t *testing.T, err error, code core.Code, field string) *core.Error {
	t.Helper()
	requireFieldCode(t, err, code, field)
	pe, _ := errors.AsType[*core.Error](err)
	return pe
}

// A create body names its members as a merge patch does, each held to what
// a merge patch of its field takes. A member the client does not write on
// a create is E2091 naming it, one no field has E2076, and a member the
// body must name and leaves out E2090.
func TestParseCreate_HoldsTheBodyToTheCreateSchema(t *testing.T) {
	r := issues(t)
	_, err := r.ParseCreate([]byte(`{"id":"i1","title":"one","kind":"bug","state":"open","note":null}`))
	require.NoError(t, err)

	for _, tc := range []struct {
		name  string
		body  string
		code  core.Code
		field string
	}{
		{"a required member left out", `{"id":"i1"}`, quarry.ECodeRequiredMember, "title"},
		{"the client's key left out", `{"title":"one"}`, quarry.ECodeRequiredMember, "id"},
		{"a server field", `{"id":"i1","title":"one","secret":"s"}`, quarry.ECodeMemberNotWritable, "secret"},
		{"a read-only field", `{"id":"i1","title":"one","serial":3}`, quarry.ECodeMemberNotWritable, "serial"},
		{"the tenant", `{"id":"i1","title":"one","tenant_id":"t2"}`, quarry.ECodeMemberNotWritable, "tenant_id"},
		{"a lifecycle column", `{"id":"i1","title":"one","created_at":"2026-01-01T00:00:00Z"}`, quarry.ECodeMemberNotWritable, "created_at"},
		{"the soft-delete column", `{"id":"i1","title":"one","deleted_at":null}`, quarry.ECodeMemberNotWritable, "deleted_at"},
		{"a member no field has", `{"id":"i1","title":"one","colour":"red"}`, patch.ECodePatchFieldNotFound, ""},
		{"a value its field does not take", `{"id":"i1","title":5}`, patch.ECodePatchValueInvalid, "title"},
		{"not an object", `["i1"]`, patch.ECodeInvalidJSON, ""},
		{"null", `null`, patch.ECodeInvalidJSON, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := r.ParseCreate([]byte(tc.body))
			requireFieldCode(t, err, tc.code, tc.field)
		})
	}
}

// The key source decides the key's member: a body must name it under
// ClientKeys, may under ClientOrGeneratedKeys, and may not under
// GeneratedKeys or DatabaseKeys.
func TestParseCreate_TheKeySourceDecidesTheKeyMember(t *testing.T) {
	for _, tc := range []struct {
		name string
		keys []quarry.Option
	}{
		{"generated", []quarry.Option{quarry.GeneratedKeys(), quarry.WithKeyGenerator(issueKeys{})}},
		{"database", []quarry.Option{quarry.DatabaseKeys()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := issues(t, tc.keys...)
			_, err := r.ParseCreate([]byte(`{"title":"one"}`))
			require.NoError(t, err)
			_, err = r.ParseCreate([]byte(`{"id":"i1","title":"one"}`))
			requireFieldCode(t, err, quarry.ECodeMemberNotWritable, "id")
		})
	}
	t.Run("client or generated", func(t *testing.T) {
		r := issues(t, quarry.ClientOrGeneratedKeys(), quarry.WithKeyGenerator(issueKeys{}))
		_, err := r.ParseCreate([]byte(`{"title":"one"}`))
		require.NoError(t, err, "the KeyGenerator's key")
		_, err = r.ParseCreate([]byte(`{"id":"i1","title":"one"}`))
		require.NoError(t, err, "the body's key")
		_, err = r.ParseCreate([]byte(`{"id":"..","title":"one"}`))
		requireFieldCode(t, err, patch.ECodePatchValueInvalid, "id")
	})
}

// countedKeys numbers the keys it makes from one, counting the calls.
type countedKeys struct{ n int }

func (k *countedKeys) NewKey(context.Context) (quarry.Key, error) {
	k.n++
	key := quarry.Key{fmt.Sprintf("auto-%d", k.n)}
	return key, nil
}

// pairKeys makes the two-column keys of stock rows, the same each call.
type pairKeys struct{}

func (pairKeys) NewKey(context.Context) (quarry.Key, error) {
	key := quarry.Key{"w0", "made"}
	return key, nil
}

// Under ClientOrGeneratedKeys a row's key is its body's, or the
// KeyGenerator's for a body that names none, one batch mixing both, and a
// body names the whole key or none of it. Two rows naming one key are the
// request's E2097, a generated key equal to a named one the server's
// error. The server's own create takes the key its row holds, or the
// generator's for a row whose key is its zero value.
func TestBuildCreate_TakesTheKeyANamedRowGivesOrTheGenerators(t *testing.T) {
	ctx := t.Context()
	t1 := quarry.Scope{Tenant: "t1"}
	keys := &countedKeys{}
	r := issues(t, quarry.ClientOrGeneratedKeys(), quarry.WithKeyGenerator(keys))
	// build is the keys of the rows rows' insert writes, in order: the
	// PostgreSQL insert binds its rows as one JSON array.
	build := func(t *testing.T, r *quarry.Resource[issue], rows []*quarry.CreateRequest) []string {
		t.Helper()
		plan, err := r.BuildCreate(ctx, rows, t1)
		require.NoError(t, err)
		require.Len(t, plan.Inserts, 1)
		args := plan.Inserts[0].Args
		require.Len(t, args, 1, "the rows as one JSON array")
		text, ok := args[0].(string)
		require.True(t, ok, "%T", args[0])
		var inserted []struct {
			ID string `json:"id"`
		}
		require.NoError(t, json.Unmarshal([]byte(text), &inserted))
		ids := make([]string, 0, len(inserted))
		for _, row := range inserted {
			ids = append(ids, row.ID)
		}
		return ids
	}

	rows, err := r.ParseCreateBatch([]byte(`[{"title":"one"},{"id":"named","title":"two"},{"title":"three"}]`))
	require.NoError(t, err)
	assert.Equal(t, []string{"auto-1", "named", "auto-2"}, build(t, r, rows), "the rows' keys in order")
	assert.Equal(t, 2, keys.n, "a key for each row that names none")

	dup, err := r.ParseCreateBatch([]byte(`[{"id":"x","title":"one"},{"title":"two"},{"id":"x","title":"three"}]`))
	require.NoError(t, err)
	_, err = r.BuildCreate(ctx, dup, t1)
	pe := codedError(t, err, quarry.ECodeDuplicateBatchRows, "")
	assert.Equal(t, []int{0, 2}, pe.Details[core.DetailRows])

	clashing := issues(t, quarry.ClientOrGeneratedKeys(), quarry.WithKeyGenerator(issueKeys{}))
	clash, err := clashing.ParseCreateBatch([]byte(`[{"id":"t-1","title":"one"},{"title":"two"}]`))
	require.NoError(t, err)
	_, err = clashing.BuildCreate(ctx, clash, t1)
	require.ErrorContains(t, err, "KeyGenerator gave create row 1 the key create row 0 names")
	_, isParse := errors.AsType[*core.Error](err)
	assert.False(t, isParse, "the server's error, not the request's")

	made := keys.n
	zero, err := r.ServerCreate(issue{Title: "server", State: "open"})
	require.NoError(t, err)
	build(t, r, []*quarry.CreateRequest{zero})
	assert.Equal(t, made+1, keys.n, "a zero key is the generator's")
	held, err := r.ServerCreate(issue{ID: "kept", Title: "server", State: "open"})
	require.NoError(t, err)
	assert.Equal(t, []string{"kept"}, build(t, r, []*quarry.CreateRequest{held}))
	assert.Equal(t, made+1, keys.n, "a key the row holds is its own")

	stock, err := quarry.New[stockRow](onPostgres, "stock_rows", quarry.PrimaryKey("warehouse_id", "sku"),
		quarry.TenantColumn("tenant_id"), quarry.ClientOrGeneratedKeys(), quarry.WithKeyGenerator(pairKeys{}),
		quarry.Unique("stock_sku", "sku"))
	require.NoError(t, err)
	unnamed, err := stock.ParseCreate([]byte(`{"qty":1}`))
	require.NoError(t, err)
	_, err = stock.BuildCreate(ctx, []*quarry.CreateRequest{unnamed}, t1, quarry.OnConflict("stock_sku", quarry.SkipExisting()))
	requireFieldCode(t, err, quarry.ECodeConflictTargetUnscoped, "")
	_, err = stock.ParseCreate([]byte(`{"warehouse_id":"w1","sku":"a","qty":1}`))
	require.NoError(t, err)
	_, err = stock.ParseCreate([]byte(`{"warehouse_id":"w1","qty":1}`))
	requireFieldCode(t, err, quarry.ECodeRequiredMember, "sku")
	_, err = stock.ServerCreateMap(map[string]any{"sku": "a", "qty": 1})
	requireFieldCode(t, err, quarry.ECodeRequiredMember, "warehouse_id")
}

// A client's create names only keys an item path carries: URL parsing
// drops a "", "." or ".." segment from a path, so a create naming one is
// E2077 on its member, in a batch with its row's index. Other texts are
// keys like any other, and the server's own create names any key.
func TestParseCreate_RefusesAKeyNoItemPathCarries(t *testing.T) {
	r := issues(t)
	body := func(id string) []byte {
		b := []byte(`{"id":` + strconv.Quote(id) + `,"title":"one"}`)
		return b
	}
	for _, id := range []string{"", ".", ".."} {
		_, err := r.ParseCreate(body(id))
		pe := codedError(t, err, patch.ECodePatchValueInvalid, "id")
		assert.Equal(t, "/id", pe.Path, "%q", id)
		assert.Nil(t, pe.Index, "%q", id)
	}
	for _, id := range []string{"...", " ", "a/b", ".a"} {
		_, err := r.ParseCreate(body(id))
		require.NoError(t, err, "%q", id)
	}
	_, err := r.ParseCreateBatch([]byte(`[{"id":"a","title":"one"},{"id":"..","title":"two"}]`))
	pe := codedError(t, err, patch.ECodePatchValueInvalid, "id")
	require.NotNil(t, pe.Index)
	assert.Equal(t, 1, *pe.Index, "the batch row")
	_, err = r.ServerCreateMap(map[string]any{"id": "", "title": "server"})
	require.NoError(t, err, "the server's own create")
}

// A create batch is a JSON array of create bodies, each refused as one
// body is with its index; one more element than MaxRows is E2096, which
// also matches ErrTooManyRows.
func TestParseCreateBatch_RefusesARowWithItsIndex(t *testing.T) {
	r := issues(t, quarry.WriteLimits(quarry.Limits{MaxRows: 2}))
	rows, err := r.ParseCreateBatch([]byte(` [{"id":"a","title":"one"}, {"id":"b","title":"two"}] `))
	require.NoError(t, err)
	assert.Len(t, rows, 2)
	none, err := r.ParseCreateBatch([]byte(`[]`))
	require.NoError(t, err)
	assert.Empty(t, none)

	_, err = r.ParseCreateBatch([]byte(`[{"id":"a","title":"one"},{"id":"b"}]`))
	pe := codedError(t, err, quarry.ECodeRequiredMember, "title")
	require.NotNil(t, pe.Index)
	assert.Equal(t, 1, *pe.Index)

	_, err = r.ParseCreateBatch([]byte(`[{"id":"a","title":"one"},{"id":"b","title":"two"},{"id":"c","title":"three"}]`))
	pe = codedError(t, err, quarry.ECodeTooManyCreateRows, "")
	require.NotNil(t, pe.Index)
	assert.Equal(t, 2, *pe.Index, "the first row past the bound")
	require.ErrorIs(t, err, quarry.ErrTooManyRows)

	for name, body := range map[string]string{
		"an object":          `{"id":"a","title":"one"}`,
		"an element no body": `[{"id":"a","title":"one"},3]`,
		"data after it":      `[] []`,
		"unterminated":       `[{"id":"a","title":"one"}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := r.ParseCreateBatch([]byte(body))
			requireFieldCode(t, err, patch.ECodeInvalidJSON, "")
		})
	}
}

// A create request's body is one row's create body or a batch, as its
// first token says, and only JSON.
func TestParseCreateRequest_ReadsARowOrABatch(t *testing.T) {
	r := issues(t)
	rows, err := r.ParseCreateRequest("application/json; charset=utf-8", strings.NewReader(`{"id":"a","title":"one"}`))
	require.NoError(t, err)
	assert.Len(t, rows, 1)
	rows, err = r.ParseCreateRequest("application/json", strings.NewReader("\n [{\"id\":\"a\",\"title\":\"one\"},{\"id\":\"b\",\"title\":\"two\"}]"))
	require.NoError(t, err)
	assert.Len(t, rows, 2)

	_, err = r.ParseCreateRequest("text/plain", strings.NewReader(`{"id":"a","title":"one"}`))
	pe := codedError(t, err, quarry.ECodeUnsupportedMediaType, "")
	assert.Equal(t, []string{"application/json"}, pe.Details[core.DetailAccept])
}

// The server's create writes what a create body writes and the fields only
// the server writes, each value held to what its field takes; a member no
// write sets is E2091, and one the create must name E2090 as in a body.
func TestServerCreate_WritesTheServersFields(t *testing.T) {
	r := issues(t)
	_, err := r.ServerCreate(issue{ID: "i1", Title: "one", State: "open", Secret: "s"})
	require.NoError(t, err)
	_, err = r.ServerCreate(issue{ID: "i1", Title: "one", State: "lost"})
	requireFieldCode(t, err, patch.ECodePatchValueInvalid, "state")

	_, err = r.ServerCreateMap(map[string]any{"id": "i1", "title": "one", "secret": "s"})
	require.NoError(t, err)
	_, err = r.ServerCreateMap(map[string]any{"id": "i1", "title": "one", "serial": 3})
	requireFieldCode(t, err, quarry.ECodeMemberNotWritable, "serial")
	_, err = r.ServerCreateMap(map[string]any{"id": "i1", "secret": "s"})
	requireFieldCode(t, err, quarry.ECodeRequiredMember, "title")
}

// A create of no rows makes nothing and reaches no database: its result
// holds no rows as an empty slice, as a create's result always holds its
// rows, never nil.
func TestCreate_OfNoRowsHoldsAnEmptyResult(t *testing.T) {
	r := issues(t)
	for _, tt := range []struct {
		name string
		rows []*quarry.CreateRequest
	}{
		{"nil", nil},
		{"empty", []*quarry.CreateRequest{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			res, err := r.Create(t.Context(), tt.rows, quarry.Scope{Tenant: "t1"})
			require.NoError(t, err)
			assert.NotNil(t, res.Created)
			assert.Empty(t, res.Created)
		})
	}
}

// A create is refused before any statement is compiled: another resource's
// request, a scope that widens past the tenant's live rows or names no
// tenant, more rows than MaxRows, and two rows of one key or one declared
// unique constraint's values. A KeyGenerator that gives two rows one key is
// the server's error.
func TestBuildCreate_RefusesBeforeAnyStatement(t *testing.T) {
	ctx := t.Context()
	t1 := quarry.Scope{Tenant: "t1"}
	r := issues(t, quarry.Unique("tickets_title", "title"), quarry.Unique("tickets_note", "note"), quarry.WriteLimits(quarry.Limits{MaxRows: 3}))
	parse := func(t *testing.T, r *quarry.Resource[issue], body string) []*quarry.CreateRequest {
		t.Helper()
		rows, err := r.ParseCreateBatch([]byte(body))
		require.NoError(t, err)
		return rows
	}
	two := parse(t, r, `[{"id":"a","title":"one"},{"id":"b","title":"two"}]`)
	_, err := r.BuildCreate(ctx, two, t1)
	require.NoError(t, err)

	foreign := parse(t, issues(t), `[{"id":"a","title":"one"}]`)
	_, err = r.BuildCreate(ctx, foreign, t1)
	require.ErrorIs(t, err, quarry.ErrForeign)
	_, err = r.BuildCreate(ctx, []*quarry.CreateRequest{nil}, t1)
	require.ErrorIs(t, err, quarry.ErrForeign)

	for name, s := range map[string]quarry.Scope{
		"governance":   {Tenant: "t1", Governance: &filter.PolicyConstraints{}},
		"deleted rows": {Tenant: "t1", IncludeDeleted: true},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := r.BuildCreate(ctx, two, s)
			require.ErrorIs(t, err, quarry.ErrWriteScope)
		})
	}
	_, err = r.BuildCreate(ctx, two, quarry.Scope{})
	require.ErrorIs(t, err, quarry.ErrTenantRequired)

	four := slices.Concat(two, two)
	_, err = r.BuildCreate(ctx, four, t1)
	pe := codedError(t, err, quarry.ECodeTooManyCreateRows, "")
	require.ErrorIs(t, err, quarry.ErrTooManyRows)
	require.NotNil(t, pe.Index)
	assert.Equal(t, 3, *pe.Index)

	t.Run("one key", func(t *testing.T) {
		_, err := r.BuildCreate(ctx, parse(t, r, `[{"id":"a","title":"one"},{"id":"b","title":"two"},{"id":"a","title":"three"}]`), t1)
		pe := codedError(t, err, quarry.ECodeDuplicateBatchRows, "")
		assert.Equal(t, []int{0, 2}, pe.Details[core.DetailRows])
		assert.NotContains(t, pe.Details, core.DetailConstraint)
		require.NotNil(t, pe.Index)
		assert.Equal(t, 2, *pe.Index)
	})
	t.Run("one unique constraint's values", func(t *testing.T) {
		_, err := r.BuildCreate(ctx, parse(t, r, `[{"id":"a","title":"one"},{"id":"b","title":"one"}]`), t1)
		pe := codedError(t, err, quarry.ECodeDuplicateBatchRows, "")
		assert.Equal(t, []int{0, 1}, pe.Details[core.DetailRows])
		assert.Equal(t, "tickets_title", pe.Details[core.DetailConstraint])
	})
	t.Run("NULLs are distinct", func(t *testing.T) {
		_, err := r.BuildCreate(ctx, parse(t, r, `[{"id":"a","title":"one","note":null},{"id":"b","title":"two"}]`), t1)
		require.NoError(t, err)
		_, err = r.BuildCreate(ctx, parse(t, r, `[{"id":"a","title":"one","note":"n"},{"id":"b","title":"two","note":"n"}]`), t1)
		pe := codedError(t, err, quarry.ECodeDuplicateBatchRows, "")
		assert.Equal(t, "tickets_note", pe.Details[core.DetailConstraint])
	})
	t.Run("a generator's one key", func(t *testing.T) {
		generated := issues(t, quarry.GeneratedKeys(), quarry.WithKeyGenerator(issueKeys{}))
		_, err := generated.BuildCreate(ctx, parse(t, generated, `[{"title":"one"},{"title":"two"}]`), t1)
		require.ErrorContains(t, err, "KeyGenerator gave create rows 0 and 1 one key")
		_, isParse := errors.AsType[*core.Error](err)
		assert.False(t, isParse, "the server's error, not the request's")
	})
}

// steppingClock is a resource clock that moves a second and a nanosecond
// at each reading, and keeps the readings.
type steppingClock struct {
	next     time.Time
	readings []time.Time
}

func (c *steppingClock) now() time.Time {
	at := c.next
	c.next = c.next.Add(time.Second + time.Nanosecond)
	c.readings = append(c.readings, at)
	return at
}

// writeTimes is a KeyGenerator and a DefaultFunc that keep the instant each
// call's context carries (WriteTime), the zero time for none.
type writeTimes struct {
	seen []time.Time
	keys int
}

func (w *writeTimes) read(ctx context.Context) error {
	at, ok := quarry.WriteTime(ctx)
	if !ok {
		err := errors.New("the context belongs to no write")
		return err
	}
	w.seen = append(w.seen, at)
	return nil
}

func (w *writeTimes) NewKey(ctx context.Context) (quarry.Key, error) {
	err := w.read(ctx)
	if err != nil {
		return nil, err
	}
	w.keys++
	key := quarry.Key{fmt.Sprintf("k-%d", w.keys)}
	return key, nil
}

func (w *writeTimes) note(ctx context.Context) (any, error) {
	err := w.read(ctx)
	if err != nil {
		return nil, err
	}
	return "noted", nil
}

// A write reads its clock once, and its KeyGenerator and DefaultFuncs read
// that instant from their context, unrounded: every row of a create, and
// the members a replace resets, at the instant the write stamps. A context
// no write gave carries none.
func TestWriteTime_IsTheInstantTheWriteStamps(t *testing.T) {
	_, ok := quarry.WriteTime(t.Context())
	assert.False(t, ok, "a context no write gave")

	clock := &steppingClock{next: time.Date(2026, 12, 1, 9, 0, 0, 123456789, time.UTC)}
	times := &writeTimes{}
	r := issues(t, quarry.GeneratedKeys(), quarry.GeneratedDefault("note"),
		quarry.WithKeyGenerator(times), quarry.WithDefaultFunc("note", times.note), quarry.WithClock(clock.now))
	t1 := quarry.Scope{Tenant: "t1"}

	rows, err := r.ParseCreateBatch([]byte(`[{"title":"one"},{"title":"two"},{"title":"three"}]`))
	require.NoError(t, err)
	created, err := r.BuildCreate(t.Context(), rows, t1)
	require.NoError(t, err)
	require.NotEmpty(t, clock.readings)
	at := clock.readings[len(clock.readings)-1]
	assert.Len(t, times.seen, 6, "a key and a default for each row")
	for i, seen := range times.seen {
		assert.True(t, at.Equal(seen), "call %d read %v, not the write's %v", i, seen, at)
	}
	require.Len(t, created.Inserts, 1)
	assert.Contains(t, fmt.Sprint(created.Inserts[0].Args), core.FormatTimestamp(at), "the rows' stamps are the instant")

	times.seen = nil
	replace, err := r.ParseReplace([]byte(`{"title":"t","state":"open"}`))
	require.NoError(t, err)
	replaced, err := r.BuildReplace(t.Context(), replace, quarry.Key{"k-1"}, t1)
	require.NoError(t, err)
	at = clock.readings[len(clock.readings)-1]
	require.Len(t, times.seen, 1, "the reset member's default")
	assert.True(t, at.Equal(times.seen[0]), "the replace's instant, not %v", times.seen[0])
	owner, err := replaced.Owner(nil)
	require.NoError(t, err)
	assert.Contains(t, fmt.Sprint(owner.Args), core.FormatTimestamp(at), "the update stamps from the instant")
}

// A request's validators hold a create body as they hold a patch, each
// member an operation, and close over who is asking; the policy's paths
// are judged before them. A refusal names a JSON Patch operation by its
// index, a batch create's row by its own, and a member of one body by its
// path alone, as a parse error does.
func TestPatchOptions_HoldCreatesAndPatchesToTheRequestsValidators(t *testing.T) {
	r := issues(t)
	errClosing := errors.New("only a maintainer closes an issue")
	closer := func(role string) quarry.PatchOption {
		validator := func(op *patch.PatchOperation) error {
			closing := op.Path == "/state" && op.Value == "closed"
			if closing && role != "maintainer" {
				return errClosing
			}
			return nil
		}
		option := quarry.WithPatchValidators(validator)
		return option
	}
	created := []byte(`{"id":"i1","title":"one","state":"closed"}`)
	closed := []byte(`{"state":"closed"}`)

	_, err := r.ParseCreate(created, closer("maintainer"))
	require.NoError(t, err)
	_, err = r.ParseCreate(created, closer("reporter"))
	pe := codedError(t, err, patch.ECodePatchValueInvalid, "")
	require.ErrorIs(t, err, errClosing)
	assert.Equal(t, "/state", pe.Path)
	assert.Nil(t, pe.Index, "a body's members are no operations a client counts")
	// The refused member is the row's second operation (id, state, title)
	// and the row the batch's first.
	_, err = r.ParseCreateBatch([]byte(`[{"id":"i1","title":"one","state":"closed"},{"id":"i2","title":"two"}]`), closer("reporter"))
	pe = codedError(t, err, patch.ECodePatchValueInvalid, "")
	require.NotNil(t, pe.Index)
	assert.Equal(t, 0, *pe.Index, "the batch row the validator refused")

	_, err = r.ParseMergePatch(closed, closer("maintainer"))
	require.NoError(t, err)
	_, err = r.ParseMergePatch([]byte(`{"note":"n","state":"closed"}`), closer("reporter"))
	require.ErrorIs(t, err, errClosing)
	pe = codedError(t, err, patch.ECodePatchValueInvalid, "")
	assert.Nil(t, pe.Index, "a merge patch names a member by its path alone")
	assert.NotContains(t, pe.Message, "index")
	_, err = r.ParsePatch([]byte(`[{"op":"replace","path":"/title","value":"t"},{"op":"replace","path":"/state","value":"closed"}]`), closer("reporter"))
	pe = codedError(t, err, patch.ECodePatchValueInvalid, "")
	require.NotNil(t, pe.Index)
	assert.Equal(t, 1, *pe.Index, "the JSON Patch operation the validator refused")

	forbidState := quarry.WithPatchConstraints(mustPolicy(t, patch.ForbidPaths("/state")))
	_, err = r.ParseMergePatch(closed, forbidState, closer("maintainer"))
	pe = codedError(t, err, patch.ECodePatchPolicyForbidden, "")
	assert.Nil(t, pe.Index, "the policy names a merge patch's member by its path alone")
	_, err = r.ParseMergePatch([]byte(`{"title":"renamed"}`), forbidState, closer("reporter"))
	require.NoError(t, err, "a path the policy admits and no validator refuses")

	_, err = r.ParseMergePatch(closed, quarry.WithPatchValidators(nil))
	require.ErrorContains(t, err, "request validator 0 is nil")
}
