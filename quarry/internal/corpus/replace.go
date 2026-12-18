//go:build integration

package corpus

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/exchange"
	"github.com/ashtonian/pkg/quarry/patch"
)

// The cases of Resource.Replace: a row written whole from a body, what a
// get answers for it, or from the server's row; the members it resets, the
// members it holds to the stored row, and the row it never creates.

// replacedItem is a row of cr_items as a replace reads and writes it:
// createdItem's fields, and the tags a get answers for its Writable
// relation, which the resource fills from no column.
type replacedItem struct {
	ID        string     `json:"id"         db:"id"         quarry:"filter,sort"`
	TenantID  string     `json:"-"          db:"tenant_id"`
	Name      string     `json:"name"       db:"name"       quarry:"filter,patch" required:"create,replace"`
	SKU       *string    `json:"sku"        db:"sku"        quarry:"filter,patch"`
	State     string     `json:"state"      db:"state"      quarry:"filter,patch" enum:"open,closed"`
	Rank      int64      `json:"rank"       db:"rank"       quarry:"filter,patch"`
	Kind      *string    `json:"kind"       db:"kind"       quarry:"filter,create"`
	Secret    *string    `json:"secret"     db:"secret"     quarry:"server"`
	CreatedAt time.Time  `json:"created_at" db:"created_at"`
	UpdatedAt time.Time  `json:"updated_at" db:"updated_at"`
	DeletedAt *time.Time `json:"deleted_at" db:"deleted_at"`
	Tags      []string   `json:"tags"       db:"-"`
}

// clearOnlyItem is a row of cr_items whose SKU a patch may clear but never
// set (patch_ops), so no create or replace body writes it.
type clearOnlyItem struct {
	ID        string     `json:"id"         db:"id"`
	TenantID  string     `json:"-"          db:"tenant_id"`
	Name      string     `json:"name"       db:"name"       quarry:"patch" required:"create,replace"`
	SKU       *string    `json:"sku"        db:"sku"        quarry:"patch" patch_ops:"remove"`
	State     string     `json:"state"      db:"state"      quarry:"patch" enum:"open,closed"`
	Rank      int64      `json:"rank"       db:"rank"       quarry:"patch"`
	Kind      *string    `json:"kind"       db:"kind"       quarry:"create"`
	Secret    *string    `json:"secret"     db:"secret"     quarry:"server"`
	CreatedAt time.Time  `json:"created_at" db:"created_at"`
	UpdatedAt time.Time  `json:"updated_at" db:"updated_at"`
	DeletedAt *time.Time `json:"deleted_at" db:"deleted_at"`
}

// setOnlyItem is a row of cr_items whose SKU a patch may set but never
// clear (patch_ops): a null for it clears the stored value only where it
// is NULL already.
type setOnlyItem struct {
	ID        string     `json:"id"         db:"id"`
	TenantID  string     `json:"-"          db:"tenant_id"`
	Name      string     `json:"name"       db:"name"       quarry:"patch" required:"create,replace"`
	SKU       *string    `json:"sku"        db:"sku"        quarry:"patch" patch_ops:"replace"`
	State     string     `json:"state"      db:"state"      quarry:"patch" enum:"open,closed"`
	Rank      int64      `json:"rank"       db:"rank"       quarry:"patch"`
	Kind      *string    `json:"kind"       db:"kind"       quarry:"create"`
	Secret    *string    `json:"secret"     db:"secret"     quarry:"server"`
	CreatedAt time.Time  `json:"created_at" db:"created_at"`
	UpdatedAt time.Time  `json:"updated_at" db:"updated_at"`
	DeletedAt *time.Time `json:"deleted_at" db:"deleted_at"`
}

// replaceFixture is a fresh database of cr_items holding i0 of t1 (named
// zero, SKU held, kind k0, secret s0) tagged red, d0 of t1 deleted, and o0
// of t2; and cr_tags: t1's red and blue, t1's deleted gone, t2's other.
type replaceFixture struct {
	p     *quarry.Provider
	db    *sql.DB
	items *quarry.Resource[replacedItem]
}

// openReplaces opens a replace fixture on b, cr_items declared with opts.
func openReplaces(t *testing.T, b sqlBackend, opts ...quarry.Option) replaceFixture {
	t.Helper()
	p, db := b.open(t)
	at := createClock
	b.load(t, db, createdItemTable(), [][]any{
		{"i0", "t1", "zero", "held", "open", 1, "k0", "s0", at, at, nil},
		{"d0", "t1", "deleted", nil, "open", 1, nil, nil, at, at, at},
		{"o0", "t2", "other", nil, "open", 1, nil, nil, at, at, nil},
	})
	b.load(t, db, createdTagTable(), [][]any{{"red", "t1", nil}, {"blue", "t1", nil}, {"gone", "t1", at}, {"other", "t2", nil}})
	b.load(t, db, createdItemTagTable(), [][]any{{"i0", "red", "t1"}})
	items := bindCreatedItems[replacedItem](t, p, opts, quarry.Writable())
	require.NoError(t, p.Check(t.Context()))
	f := replaceFixture{p: p, db: db, items: items}
	return f
}

// get is the row of id as t1 reads it.
func (f replaceFixture) get(t *testing.T, id string) replacedItem {
	t.Helper()
	row, err := f.items.Get(t.Context(), nil, quarry.Key{id}, quarry.Scope{Tenant: "t1"})
	require.NoError(t, err)
	return row.Item
}

// pairs are cr_item_tags' pairs as "item:tag@tenant", sorted.
func (f replaceFixture) pairs(t *testing.T, b sqlBackend) []string {
	t.Helper()
	pairs := createFixture{db: f.db}.pairs(t, b)
	return pairs
}

// parseReplace is body parsed as a replace of cr_items.
func (f replaceFixture) parseReplace(t *testing.T, body string) *quarry.ReplaceRequest {
	t.Helper()
	req, err := f.items.ParseReplace([]byte(body))
	require.NoError(t, err)
	return req
}

// codeOf is err's Error code.
func codeOf(t *testing.T, err error) string {
	t.Helper()
	pe, ok := errors.AsType[*core.Error](err)
	require.True(t, ok, "%v", err)
	return pe.Code
}

// replaceResetsWhatTheBodyLeavesOut: a replace writes every member a patch
// writes: a member the body names takes its value, one it leaves out its
// default (Default, GeneratedDefault) or NULL, and the relation the body names
// its keys exactly, none for null or when left out. What a patch does not
// write stays as stored: the create-only and server members, the key, the
// tenant and CreatedAt; UpdatedAt is stamped. Replace returns the row as a
// get then reads it, its stages reported as OperationReplace.
func replaceResetsWhatTheBodyLeavesOut(t *testing.T, engine Engine, by replaceBy) {
	recorder := &stageRecorder{}
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		f := openReplaces(t, b)
		items := replacing(by, f.db, f.items)
		ctx := t.Context()
		t1 := quarry.Scope{Tenant: "t1"}
		later := createClock.Add(time.Hour)
		recorder.take(t)
		res, err := items.Replace(ctx, f.parseReplace(t, `{"name":"renamed","tags":["blue","gone","other"]}`), quarry.Key{"i0"}, t1, quarry.Stamp("updated_at", later))
		require.NoError(t, err)
		for _, s := range recorder.take(t) {
			assert.Equal(t, quarry.OperationReplace, s.Operation, "stage %q", s.Name)
		}
		require.Len(t, res.Changed, 1)
		assert.Empty(t, res.Unchanged)
		row := res.Changed[0]
		assert.Equal(t, "renamed", row.Name)
		assert.Nil(t, row.SKU, "a nullable member left out is NULL")
		assert.Equal(t, "open", row.State, "Default")
		assert.Equal(t, int64(createRank), row.Rank, "GeneratedDefault")
		assert.Equal(t, new("k0"), row.Kind, "a create-only member stays")
		assert.Equal(t, new("s0"), row.Secret, "a server member stays")
		assert.Equal(t, "t1", row.TenantID)
		assert.True(t, createClock.Equal(row.CreatedAt), "CreatedAt stays: %v", row.CreatedAt)
		assert.True(t, later.Equal(row.UpdatedAt), "UpdatedAt is stamped: %v", row.UpdatedAt)
		assert.Equal(t, []string{"i0:blue@t1"}, f.pairs(t, b), "the relation is exactly the keys the scope may relate")
		got := f.get(t, "i0")
		assert.Equal(t, got, row, "Replace returns the row a get reads")

		_, err = items.Replace(ctx, f.parseReplace(t, `{"name":"again","tags":null}`), quarry.Key{"i0"}, t1)
		require.NoError(t, err)
		assert.Empty(t, f.pairs(t, b), "null holds no keys")
		_, err = items.Replace(ctx, f.parseReplace(t, `{"name":"tagged","tags":["red"]}`), quarry.Key{"i0"}, t1)
		require.NoError(t, err)
		_, err = items.Replace(ctx, f.parseReplace(t, `{"name":"untagged"}`), quarry.Key{"i0"}, t1)
		require.NoError(t, err)
		assert.Empty(t, f.pairs(t, b), "a relation the body leaves out is emptied")
	}, observing(recorder))
}

// replaceKeepsWhatNoResponseCarries: a member a patch writes that no
// response carries — a Writable relation the row type has no field of —
// is not part of what the client read: a replace that leaves it out keeps
// it as stored, and one that names it writes it.
func replaceKeepsWhatNoResponseCarries(t *testing.T, engine Engine, by replaceBy) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		f := openCreates(t, b)
		items := replacing(by, f.db, f.items)
		ctx := t.Context()
		t1 := quarry.Scope{Tenant: "t1"}
		tag, err := f.items.ParseMergePatch([]byte(`{"tags":["red"]}`))
		require.NoError(t, err)
		_, err = f.items.Update(ctx, tag, quarry.ByID("i0"), t1)
		require.NoError(t, err)
		req, err := f.items.ParseReplace([]byte(`{"name":"renamed"}`))
		require.NoError(t, err)
		_, err = items.Replace(ctx, req, quarry.Key{"i0"}, t1)
		require.NoError(t, err)
		assert.Equal(t, []string{"i0:red@t1"}, f.pairs(t, b))
		req, err = f.items.ParseReplace([]byte(`{"name":"renamed","tags":["blue"]}`))
		require.NoError(t, err)
		_, err = items.Replace(ctx, req, quarry.Key{"i0"}, t1)
		require.NoError(t, err)
		assert.Equal(t, []string{"i0:blue@t1"}, f.pairs(t, b))
	})
}

// replaceHoldsWhatItDoesNotWrite: a client reads a row, changes it and
// puts it back whole: each member the replace does not write — the key, a
// lifecycle column, the create-only and server members — passes when it
// carries the stored value, compared as its column compares (a timestamp
// at the same instant in another offset), and is E2092 naming it when it
// carries another, checked under the row's lock with nothing written. A
// member no field has is E2076, a required member left out E2090, and a
// member whose field holds no NULL and has no default left out E2090, each
// as the body is parsed.
func replaceHoldsWhatItDoesNotWrite(t *testing.T, engine Engine, by replaceBy) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		f := openReplaces(t, b)
		items := replacing(by, f.db, f.items)
		ctx := t.Context()
		t1 := quarry.Scope{Tenant: "t1"}
		read := f.get(t, "i0")
		read.Name = "renamed"
		read.Tags = []string{"blue"}
		body, err := json.Marshal(read)
		require.NoError(t, err)
		res, err := items.Replace(ctx, f.parseReplace(t, string(body)), quarry.Key{"i0"}, t1)
		require.NoError(t, err, "what a get answers, changed, goes back whole")
		require.Len(t, res.Changed, 1)
		assert.Equal(t, "renamed", res.Changed[0].Name)
		assert.Equal(t, "held", *res.Changed[0].SKU)
		assert.Equal(t, []string{"i0:blue@t1"}, f.pairs(t, b))

		_, err = items.Replace(ctx, f.parseReplace(t, `{"name":"offset","created_at":"2026-11-20T10:00:00+01:00","id":"i0","deleted_at":null,"kind":"k0"}`), quarry.Key{"i0"}, t1)
		require.NoError(t, err, "the stored values, as their columns compare them")

		stored := f.get(t, "i0")
		for _, tc := range []struct {
			name, body, path string
		}{
			{"another key", `{"name":"x","id":"o0"}`, "/id"},
			{"another create-only value", `{"name":"x","kind":"other"}`, "/kind"},
			{"another server value", `{"name":"x","secret":"other"}`, "/secret"},
			{"another lifecycle value", `{"name":"x","created_at":"2020-01-01T00:00:00Z"}`, "/created_at"},
			{"a soft delete", `{"name":"x","deleted_at":"2026-11-20T09:00:00Z"}`, "/deleted_at"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := items.Replace(t.Context(), f.parseReplace(t, tc.body), quarry.Key{"i0"}, t1)
				require.Error(t, err)
				pe, ok := errors.AsType[*core.Error](err)
				require.True(t, ok, "%v", err)
				assert.Equal(t, quarry.ECodeStoredValueDiffers.String(), pe.Code, pe.Message)
				assert.Equal(t, tc.path, pe.Path)
				assert.Equal(t, stored, f.get(t, "i0"), "nothing is written")
				problem, err := exchange.Problem(err)
				require.NoError(t, err)
				assert.Equal(t, http.StatusConflict, problem.Status, "a replace that contradicts the stored row conflicts with it")
			})
		}

		for _, tc := range []struct {
			name, body string
			code       core.Code
		}{
			{"a member no field has", `{"name":"x","nope":1}`, core.CodePatchFieldNotFound},
			{"a required member left out", `{"sku":"s"}`, quarry.ECodeRequiredMember},
			{"an invalid value", `{"name":"x","state":"lost"}`, ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := f.items.ParseReplace([]byte(tc.body))
				require.Error(t, err)
				if tc.code != "" {
					assert.Equal(t, tc.code.String(), codeOf(t, err))
				}
			})
		}
	})
}

// replaceLeavesWhatOnlyItsPatchesWrite: a member whose operations allow no
// replace, a SKU a patch may clear but never set, is written by no body. A
// replace that leaves it out keeps it as stored, one that carries the
// stored value passes and one that carries another is E2092, as for every
// member a replace holds; the server's replace keeps it too, and a patch
// still clears it.
func replaceLeavesWhatOnlyItsPatchesWrite(t *testing.T, engine Engine, by replaceBy) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		f := openReplaces(t, b)
		items, err := quarry.New[clearOnlyItem](f.p, "cr_items", createdItemOptions()...)
		require.NoError(t, err)
		replaces := replacing(by, f.db, items)
		ctx := t.Context()
		t1 := quarry.Scope{Tenant: "t1"}
		replace := func(t *testing.T, req *quarry.ReplaceRequest) clearOnlyItem {
			t.Helper()
			res, err := replaces.Replace(ctx, req, quarry.Key{"i0"}, t1)
			require.NoError(t, err)
			require.Len(t, res.Changed, 1)
			row := res.Changed[0]
			return row
		}
		parsed := func(t *testing.T, body string) *quarry.ReplaceRequest {
			t.Helper()
			req, err := items.ParseReplace([]byte(body))
			require.NoError(t, err)
			return req
		}

		row := replace(t, parsed(t, `{"name":"left","rank":1}`))
		assert.Equal(t, new("held"), row.SKU, "left out, it stays")
		row = replace(t, parsed(t, `{"name":"carried","rank":1,"sku":"held"}`))
		assert.Equal(t, new("held"), row.SKU, "carried as read, it stays")
		_, err = replaces.Replace(ctx, parsed(t, `{"name":"changed","rank":1,"sku":"other"}`), quarry.Key{"i0"}, t1)
		assert.Equal(t, quarry.ECodeStoredValueDiffers.String(), codeOf(t, err))

		server, err := items.ServerReplace(clearOnlyItem{Name: "server", State: "open", Rank: 2})
		require.NoError(t, err)
		row = replace(t, server)
		assert.Equal(t, "server", row.Name)
		assert.Equal(t, new("held"), row.SKU, "the server's replace keeps it")

		cleared, err := items.ParseMergePatch([]byte(`{"sku":null}`))
		require.NoError(t, err)
		patched, err := items.Update(ctx, cleared, quarry.ByID("i0"), t1)
		require.NoError(t, err)
		require.Len(t, patched.Changed, 1)
		assert.Nil(t, patched.Changed[0].SKU, "a patch clears it")
	})
}

// replaceHoldsANullItCannotClear: a SKU whose operations allow no remove
// is cleared by no spelling. A replace body must name it, as a field that
// holds no NULL; its null is held to the stored row under the row's lock,
// passing where the stored SKU is NULL, so what a get answers goes back
// whole, and E2064 with nothing written where it would clear one; the
// server's replace holds a nil SKU the same. A merge patch's null and a
// JSON Patch replace of null are E2064 as they are parsed, and a create's
// null clears nothing stored, so it passes.
func replaceHoldsANullItCannotClear(t *testing.T, engine Engine, by replaceBy) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		f := openReplaces(t, b)
		items, err := quarry.New[setOnlyItem](f.p, "cr_items", createdItemOptions()...)
		require.NoError(t, err)
		replaces := replacing(by, f.db, items)
		ctx := t.Context()
		t1, t2 := quarry.Scope{Tenant: "t1"}, quarry.Scope{Tenant: "t2"}
		parsed := func(t *testing.T, body string) *quarry.ReplaceRequest {
			t.Helper()
			req, err := items.ParseReplace([]byte(body))
			require.NoError(t, err)
			return req
		}
		get := func(t *testing.T, id string, scope quarry.Scope) setOnlyItem {
			t.Helper()
			row, err := items.Get(t.Context(), nil, quarry.Key{id}, scope)
			require.NoError(t, err)
			return row.Item
		}
		refusedClear := func(t *testing.T, err error) {
			t.Helper()
			require.Error(t, err)
			pe, ok := errors.AsType[*core.Error](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, patch.ECodeOpNotAllowed.String(), pe.Code, pe.Message)
			assert.Equal(t, "/sku", pe.Path)
		}

		_, err = items.ParseReplace([]byte(`{"name":"left","rank":1}`))
		require.Error(t, err)
		pe, ok := errors.AsType[*core.Error](err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, quarry.ECodeRequiredMember.String(), pe.Code)
		assert.Equal(t, "/sku", pe.Path, "left out, a replace could not reset it")

		read := get(t, "o0", t2)
		read.Name = "renamed"
		body, err := json.Marshal(read)
		require.NoError(t, err)
		res, err := replaces.Replace(ctx, parsed(t, string(body)), quarry.Key{"o0"}, t2)
		require.NoError(t, err, "the null a get answers goes back whole")
		require.Len(t, res.Changed, 1)
		assert.Equal(t, "renamed", res.Changed[0].Name)
		assert.Nil(t, res.Changed[0].SKU)

		stored := get(t, "i0", t1)
		_, err = replaces.Replace(ctx, parsed(t, `{"name":"cleared","rank":1,"sku":null}`), quarry.Key{"i0"}, t1)
		refusedClear(t, err)
		assert.Equal(t, stored, get(t, "i0", t1), "nothing is written")
		problem, err := exchange.Problem(err)
		require.NoError(t, err)
		assert.Equal(t, http.StatusUnprocessableEntity, problem.Status)

		server, err := items.ServerReplace(setOnlyItem{Name: "server", State: "open", Rank: 2})
		require.NoError(t, err)
		_, err = replaces.Replace(ctx, server, quarry.Key{"i0"}, t1)
		refusedClear(t, err)
		assert.Equal(t, stored, get(t, "i0", t1), "nothing is written")
		res, err = replaces.Replace(ctx, server, quarry.Key{"o0"}, t2)
		require.NoError(t, err, "the server's nil SKU is the stored NULL")
		require.Len(t, res.Changed, 1)
		assert.Equal(t, "server", res.Changed[0].Name)

		res, err = replaces.Replace(ctx, parsed(t, `{"name":"set","rank":1,"sku":"new"}`), quarry.Key{"i0"}, t1)
		require.NoError(t, err)
		require.Len(t, res.Changed, 1)
		assert.Equal(t, new("new"), res.Changed[0].SKU, "a value is written")

		_, err = items.ParseMergePatch([]byte(`{"sku":null}`))
		refusedClear(t, err)
		_, err = items.ParsePatch([]byte(`[{"op":"replace","path":"/sku","value":null}]`))
		refusedClear(t, err)
		assert.Contains(t, err.Error(), "no remove", "the refusal says why")

		created, err := items.ParseCreate([]byte(`{"id":"n0","name":"new","sku":null}`))
		require.NoError(t, err, "a create's null clears nothing stored")
		createdRes, err := items.Create(ctx, []*quarry.CreateRequest{created}, t1)
		require.NoError(t, err)
		require.Len(t, createdRes.Created, 1)
		assert.Nil(t, createdRes.Created[0].SKU)
	})
}

// replaceByTheServer: the server's replace writes every field it writes
// from its row — the patch, create-only and server members, the relation
// T has a field of, a nil one emptied — none left to a default, and
// neither writes nor compares the key, the tenant or the lifecycle
// columns, so a row the server built replaces the stored one.
func replaceByTheServer(t *testing.T, engine Engine, by replaceBy) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		f := openReplaces(t, b)
		items := replacing(by, f.db, f.items)
		t1 := quarry.Scope{Tenant: "t1"}
		req, err := f.items.ServerReplace(replacedItem{ID: "ignored", Name: "server", State: "closed", Rank: 3, Kind: new("k1"), Secret: new("s1"), CreatedAt: time.Unix(0, 0)})
		require.NoError(t, err)
		res, err := items.Replace(t.Context(), req, quarry.Key{"i0"}, t1)
		require.NoError(t, err)
		require.Len(t, res.Changed, 1)
		row := res.Changed[0]
		assert.Equal(t, "i0", row.ID, "the key is not written")
		assert.Equal(t, "server", row.Name)
		assert.Nil(t, row.SKU, "the row's NULL, not a default")
		assert.Equal(t, "closed", row.State)
		assert.Equal(t, int64(3), row.Rank)
		assert.Equal(t, new("k1"), row.Kind)
		assert.Equal(t, new("s1"), row.Secret)
		assert.True(t, createClock.Equal(row.CreatedAt), "CreatedAt is quarry's: %v", row.CreatedAt)
		assert.Empty(t, f.pairs(t, b), "a nil relation field holds no keys")

		tagged, err := f.items.ServerReplace(replacedItem{Name: "server", State: "open", Tags: []string{"red", "blue"}})
		require.NoError(t, err)
		_, err = items.Replace(t.Context(), tagged, quarry.Key{"i0"}, t1)
		require.NoError(t, err)
		assert.Equal(t, []string{"i0:blue@t1", "i0:red@t1"}, f.pairs(t, b))
	})
}

// replaceNeverCreates: a key the scope reaches no row of — none, another
// tenant's, a deleted one — is ErrNotFound, and nothing is written, even
// for a body that names members the replace holds to the stored row. A
// request another resource parsed is ErrForeign.
func replaceNeverCreates(t *testing.T, engine Engine, by replaceBy) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		f := openReplaces(t, b)
		items := replacing(by, f.db, f.items)
		t1 := quarry.Scope{Tenant: "t1"}
		for _, tc := range []struct{ name, key, body string }{
			{"no row", "nope", `{"name":"x"}`},
			{"another tenant's", "o0", `{"name":"x"}`},
			{"a deleted row", "d0", `{"name":"x"}`},
			{"a held member", "nope", `{"name":"x","kind":"k0"}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := items.Replace(t.Context(), f.parseReplace(t, tc.body), quarry.Key{tc.key}, t1)
				require.ErrorIs(t, err, quarry.ErrNotFound)
			})
		}
		assert.Equal(t, "zero", f.get(t, "i0").Name)
		assert.Len(t, b.tableRows(t, f.db, "cr_items", "id"), 3, "no row is created")

		other := openCreates(t, b)
		foreign, err := other.items.ParseReplace([]byte(`{"name":"x"}`))
		require.NoError(t, err)
		_, err = items.Replace(t.Context(), foreign, quarry.Key{"i0"}, t1)
		require.ErrorIs(t, err, quarry.ErrForeign)
	})
}

// replaceSkipsWhatItLeaves: under SkipUnchanged a replace that writes the
// stored values reports the row Unchanged and leaves its stamp, so its
// ETag does not move; one that changes a column, or that writes the stored
// columns and moves a membership, is Changed and stamped, by the call's
// Stamp or a microsecond past the stamp the row holds under the fixture's
// clock, which reads that stamp.
func replaceSkipsWhatItLeaves(t *testing.T, engine Engine, by replaceBy) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		f := openReplaces(t, b)
		items := replacing(by, f.db, f.items)
		t1 := quarry.Scope{Tenant: "t1"}
		later := createClock.Add(time.Hour)
		same := `{"name":"zero","sku":"held","state":"open","rank":1,"tags":["red"]}`
		res, err := items.Replace(t.Context(), f.parseReplace(t, same), quarry.Key{"i0"}, t1, quarry.SkipUnchanged(), quarry.Stamp("updated_at", later))
		require.NoError(t, err)
		assert.Empty(t, res.Changed)
		require.Len(t, res.Unchanged, 1)
		assert.True(t, createClock.Equal(res.Unchanged[0].UpdatedAt), "the stamp stays: %v", res.Unchanged[0].UpdatedAt)

		retagged := `{"name":"zero","sku":"held","state":"open","rank":1,"tags":["red","blue"]}`
		res, err = items.Replace(t.Context(), f.parseReplace(t, retagged), quarry.Key{"i0"}, t1, quarry.SkipUnchanged())
		require.NoError(t, err)
		assert.Empty(t, res.Unchanged)
		require.Len(t, res.Changed, 1, "a membership moved")
		stepped := createClock.Add(time.Microsecond)
		assert.True(t, stepped.Equal(res.Changed[0].UpdatedAt), "stamped past the held stamp: %v", res.Changed[0].UpdatedAt)
		assert.True(t, stepped.Equal(f.get(t, "i0").UpdatedAt), "as stored")
		assert.Equal(t, []string{"i0:blue@t1", "i0:red@t1"}, f.pairs(t, b))

		res, err = items.Replace(t.Context(), f.parseReplace(t, `{"name":"zero","sku":"held","state":"open"}`), quarry.Key{"i0"}, t1, quarry.SkipUnchanged(), quarry.Stamp("updated_at", later))
		require.NoError(t, err)
		require.Len(t, res.Changed, 1, "rank resets to its default")
		assert.Equal(t, int64(createRank), res.Changed[0].Rank)
		assert.True(t, later.Equal(res.Changed[0].UpdatedAt), "stamped: %v", res.Changed[0].UpdatedAt)
	})
}

// replaceInTheCallersTransaction: a replace in a transaction of its
// provider (Resource.In) is kept only when the transaction commits.
func replaceInTheCallersTransaction(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		f := openReplaces(t, b)
		t1 := quarry.Scope{Tenant: "t1"}
		for _, commit := range []bool{false, true} {
			tx, err := f.p.Begin(t.Context())
			require.NoError(t, err)
			in, err := f.items.In(tx)
			require.NoError(t, err)
			_, err = in.Replace(t.Context(), f.parseReplace(t, `{"name":"in a transaction","tags":["blue"]}`), quarry.Key{"i0"}, t1)
			require.NoError(t, err)
			if !commit {
				require.NoError(t, tx.Rollback(t.Context()))
				assert.Equal(t, "zero", f.get(t, "i0").Name, "rolled back")
				assert.Equal(t, []string{"i0:red@t1"}, f.pairs(t, b), "rolled back")
				continue
			}
			require.NoError(t, tx.Commit(t.Context()))
			assert.Equal(t, "in a transaction", f.get(t, "i0").Name)
			assert.Equal(t, []string{"i0:blue@t1"}, f.pairs(t, b))
		}
	})
}
