//go:build integration

package corpus

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/patch"
)

// The cases holding a row's columns to the writes their defaults and
// required tags are scoped to, as a typed document's members are held to
// theirs: a Default or GeneratedDefault fills its column on the writes its
// DefaultOn lists, a create's and a replace's without one, and a field's
// required tag names the writes that must give it a value.

// crRow's columns are each defaulted or required on some writes: Opened's
// default applies on create, Phase's on replace, Label's on both and
// Batch's computed one on replace; Name is required on create, Code on
// replace and Ref on patch; Owner is required on create and defaulted on
// replace; Kind, a create field, is required on create. Label and Ref take
// every operation that writes a column whole.
type crRow struct {
	ID     string  `json:"id"     db:"id"     quarry:"filter"`
	Opened *string `json:"opened" db:"opened" quarry:"patch"`
	Phase  *string `json:"phase"  db:"phase"  quarry:"patch"`
	Label  *string `json:"label"  db:"label"  quarry:"patch" patch_ops:"add,replace,remove,move"`
	Batch  *string `json:"batch"  db:"batch"  quarry:"patch"`
	Name   *string `json:"name"   db:"name"   quarry:"patch" required:"create"`
	Code   *string `json:"code"   db:"code"   quarry:"patch" required:"replace"`
	Ref    *string `json:"ref"    db:"ref"    quarry:"patch" required:"patch" patch_ops:"add,replace,remove,move"`
	Owner  *string `json:"owner"  db:"owner"  quarry:"patch" required:"create"`
	Kind   *string `json:"kind"   db:"kind"   quarry:"create" required:"create"`
}

// crBatch is what Batch's GeneratedDefault computes.
const crBatch = "generated"

// crSeeded is row a as cr_rows holds it before each write: every column
// "s".
const crSeeded = `{"id":"a","opened":"s","phase":"s","label":"s","batch":"s","name":"s","code":"s","ref":"s","owner":"s","kind":"s"}`

func crTable() sqlTable {
	table := sqlTable{name: "cr_rows", key: []string{"id"}, columns: []sqlColumn{
		column[string]("id"), column[*string]("opened"), column[*string]("phase"), column[*string]("label"), column[*string]("batch"),
		column[*string]("name"), column[*string]("code"), column[*string]("ref"), column[*string]("owner"), column[*string]("kind"),
	}}
	return table
}

// crFixture is cr_rows over a backend and the resource declaring crRow's
// defaults.
type crFixture struct {
	b  sqlBackend
	db *sql.DB
	r  *quarry.Resource[crRow]
}

func newCRFixture(t *testing.T, b sqlBackend) crFixture {
	t.Helper()
	provider, db := b.open(t)
	b.create(t, db, crTable())
	batch := func(context.Context) (any, error) { return crBatch, nil }
	r, err := quarry.New[crRow](provider, "cr_rows",
		quarry.ClientKeys(),
		quarry.Default("opened", "new", quarry.DefaultOn(core.WriteCreate)),
		quarry.Default("phase", "reset", quarry.DefaultOn(core.WriteReplace)),
		quarry.Default("label", "both"),
		quarry.GeneratedDefault("batch", quarry.DefaultOn(core.WriteReplace)), quarry.WithDefaultFunc("batch", batch),
		quarry.Default("owner", "system", quarry.DefaultOn(core.WriteReplace)),
	)
	require.NoError(t, err)
	f := crFixture{b: b, db: db, r: r}
	return f
}

// seed empties cr_rows, then stores row a as crSeeded.
func (f crFixture) seed(t *testing.T) {
	t.Helper()
	_, err := f.db.ExecContext(t.Context(), "DELETE FROM "+f.b.dialect.QuoteIdent("cr_rows"))
	require.NoError(t, err)
	f.b.insert(t, f.db, crTable(), []any{"a", "s", "s", "s", "s", "s", "s", "s", "s", "s"})
}

// held is row id as a read answers it.
func (f crFixture) held(t *testing.T, id string) string {
	t.Helper()
	row, err := f.r.Get(t.Context(), nil, quarry.Key{id}, quarry.Scope{})
	require.NoError(t, err)
	encoded, err := json.Marshal(row.Item)
	require.NoError(t, err)
	held := string(encoded)
	return held
}

// create creates the rows reqs ask for.
func (f crFixture) create(t *testing.T, reqs []*quarry.CreateRequest, opts ...quarry.CreateOption) error {
	_, err := f.r.Create(t.Context(), reqs, quarry.Scope{}, opts...)
	return err
}

// crCreatePaths are the creates of row b from a body's members, each with
// its body: a create, a batch, ServerCreateMap and an upsert's insert.
func crCreatePaths() []crWrite {
	parsed := func(t *testing.T, f crFixture, body string, opts ...quarry.CreateOption) error {
		req, err := f.r.ParseCreate([]byte(body))
		if err != nil {
			return err
		}
		err = f.create(t, []*quarry.CreateRequest{req}, opts...)
		return err
	}
	paths := []crWrite{
		{name: "create", write: func(t *testing.T, f crFixture, body string) error {
			err := parsed(t, f, body)
			return err
		}},
		{name: "batch create", write: func(t *testing.T, f crFixture, body string) error {
			reqs, err := f.r.ParseCreateBatch([]byte("[" + body + "]"))
			if err != nil {
				return err
			}
			err = f.create(t, reqs)
			return err
		}},
		{name: "ServerCreateMap", write: func(t *testing.T, f crFixture, body string) error {
			var members map[string]any
			require.NoError(t, json.Unmarshal([]byte(body), &members))
			req, err := f.r.ServerCreateMap(members)
			if err != nil {
				return err
			}
			err = f.create(t, []*quarry.CreateRequest{req})
			return err
		}},
		{name: "upsert insert", write: func(t *testing.T, f crFixture, body string) error {
			err := parsed(t, f, body, quarry.OnConflict(quarry.KeyConflict, quarry.MergeExisting()))
			return err
		}},
	}
	return paths
}

// crWrite is one write of a body to cr_rows.
type crWrite struct {
	name  string
	write func(t *testing.T, f crFixture, body string) error
}

// replaceA replaces row a with body.
func (f crFixture) replaceA(t *testing.T, body string) error {
	req, err := f.r.ParseReplace([]byte(body))
	if err != nil {
		return err
	}
	_, err = f.r.Replace(t.Context(), req, quarry.Key{"a"}, quarry.Scope{})
	return err
}

// updateA updates row a with the patch parse gives, or returns its
// refusal.
func (f crFixture) updateA(t *testing.T, parse func() (*patch.ParsedPatch, error)) error {
	parsed, err := parse()
	if err != nil {
		return err
	}
	_, err = f.r.Update(t.Context(), parsed, quarry.ByID("a"), quarry.Scope{})
	return err
}

// assertCode holds err to a request's error of code, its message holding
// each of reasons.
func assertCode(t *testing.T, err error, code core.Code, reasons ...string) {
	t.Helper()
	refusal, ok := errors.AsType[*core.Error](err)
	require.True(t, ok, "a request's error: %v", err)
	assert.Equal(t, code.String(), refusal.Code, refusal.Message)
	for _, reason := range reasons {
		assert.Contains(t, refusal.Message, reason)
	}
}

// columnRulesDefaultPerOperation holds each column default to the writes
// it is scoped to: a create from a body's members (a create, a batch,
// ServerCreateMap and an upsert's insert) fills the columns it leaves out
// whose default applies on create, a replace resets those it leaves out
// to their default on replace, or to NULL, and no patch fills a column,
// since none writes a row whole: a patch that clears a defaulted column
// stores NULL. A Go value carries every member, so no default applies to
// ServerCreate and ServerReplace, and an upsert over a stored row keeps the
// columns it does not name.
func columnRulesDefaultPerOperation(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		f := newCRFixture(t, b)
		created := `{"id":"b","opened":"new","phase":null,"label":"both","batch":null,"name":"n","code":null,"ref":null,"owner":"o","kind":"k"}`
		for _, path := range crCreatePaths() {
			t.Run(path.name, func(t *testing.T) {
				f.seed(t)
				require.NoError(t, path.write(t, f, `{"id":"b","name":"n","owner":"o","kind":"k"}`))
				assert.JSONEq(t, created, f.held(t, "b"), "the defaults on create")
			})
		}
		t.Run("ServerCreate", func(t *testing.T) {
			f.seed(t)
			n, o, k := "n", "o", "k"
			req, err := f.r.ServerCreate(crRow{ID: "b", Name: &n, Owner: &o, Kind: &k})
			require.NoError(t, err)
			require.NoError(t, f.create(t, []*quarry.CreateRequest{req}))
			assert.JSONEq(t, `{"id":"b","opened":null,"phase":null,"label":null,"batch":null,"name":"n","code":null,"ref":null,"owner":"o","kind":"k"}`, f.held(t, "b"))
		})
		t.Run("replace", func(t *testing.T) {
			f.seed(t)
			require.NoError(t, f.replaceA(t, `{"code":"c"}`))
			assert.JSONEq(t, `{"id":"a","opened":null,"phase":"reset","label":"both","batch":"generated","name":null,"code":"c","ref":null,"owner":"system","kind":"s"}`,
				f.held(t, "a"), "the defaults on replace, NULL where none applies")
		})
		t.Run("ServerReplace", func(t *testing.T) {
			f.seed(t)
			c, k := "c", "s"
			req, err := f.r.ServerReplace(crRow{ID: "a", Code: &c, Kind: &k})
			require.NoError(t, err)
			_, err = f.r.Replace(t.Context(), req, quarry.Key{"a"}, quarry.Scope{})
			require.NoError(t, err)
			assert.JSONEq(t, `{"id":"a","opened":null,"phase":null,"label":null,"batch":null,"name":null,"code":"c","ref":null,"owner":null,"kind":"s"}`, f.held(t, "a"))
		})
		t.Run("body upsert", func(t *testing.T) {
			f.seed(t)
			req, err := f.r.ParseCreate([]byte(`{"id":"a","name":"n","owner":"o","kind":"s"}`))
			require.NoError(t, err)
			require.NoError(t, f.create(t, []*quarry.CreateRequest{req}, quarry.OnConflict(quarry.KeyConflict, quarry.MergeExisting())))
			assert.JSONEq(t, `{"id":"a","opened":"s","phase":"s","label":"s","batch":"s","name":"n","code":"s","ref":"s","owner":"o","kind":"s"}`,
				f.held(t, "a"), "it keeps what it does not name")
		})
		for _, tc := range []struct {
			name, want string
			parse      func() (*patch.ParsedPatch, error)
		}{
			{"merge patch", `{"id":"a","opened":"s","phase":"s","label":null,"batch":"s","name":"s","code":"s","ref":"s","owner":null,"kind":"s"}`, func() (*patch.ParsedPatch, error) {
				parsed, err := f.r.ParseMergePatch([]byte(`{"label":null,"owner":null}`))
				return parsed, err
			}},
			{"JSON Patch", `{"id":"a","opened":null,"phase":null,"label":"s","batch":null,"name":"s","code":"s","ref":"s","owner":"s","kind":"s"}`, func() (*patch.ParsedPatch, error) {
				parsed, err := f.r.ParsePatch([]byte(`[{"op":"remove","path":"/opened"},{"op":"replace","path":"/phase","value":null},{"op":"remove","path":"/batch"}]`))
				return parsed, err
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f.seed(t)
				require.NoError(t, f.updateA(t, tc.parse))
				assert.JSONEq(t, tc.want, f.held(t, "a"), "a patch clears a defaulted column to NULL")
			})
		}
	})
}

// columnRulesRequiredPerOperation holds each column to the writes its
// required tag names: a create from a body's members that leaves out a
// member required on create is refused (E2090) and one required on
// another write is not; a replace that leaves out a member required on
// replace is refused and one required only on create resets; a patch may
// neither remove a column required on patch nor set it to null, by any
// spelling (E2064), the server's own patches included, while a create or a
// replace may leave it out or write it null. A null names a member, so a
// create naming a column required on create as null stores NULL.
func columnRulesRequiredPerOperation(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		f := newCRFixture(t, b)
		creates := []struct {
			body, want, missing string
		}{
			{body: `{"id":"b","owner":"o","kind":"k"}`, missing: "name"},
			{body: `{"id":"b","name":"n","kind":"k"}`, missing: "owner"},
			{body: `{"id":"b","name":"n","owner":"o"}`, missing: "kind"},
			{body: `{"id":"b","name":null,"owner":"o","kind":"k","ref":null}`,
				want: `{"id":"b","opened":"new","phase":null,"label":"both","batch":null,"name":null,"code":null,"ref":null,"owner":"o","kind":"k"}`},
		}
		for _, path := range crCreatePaths() {
			for _, tc := range creates {
				t.Run(path.name+" "+tc.body, func(t *testing.T) {
					f.seed(t)
					err := path.write(t, f, tc.body)
					if tc.missing != "" {
						assertCode(t, err, quarry.ECodeRequiredMember, `member "`+tc.missing+`"`)
						_, getErr := f.r.Get(t.Context(), nil, quarry.Key{"b"}, quarry.Scope{})
						require.ErrorIs(t, getErr, quarry.ErrNotFound, "nothing is written")
						return
					}
					require.NoError(t, err)
					assert.JSONEq(t, tc.want, f.held(t, "b"))
				})
			}
		}
		replaces := []struct {
			body, want, missing string
		}{
			{body: `{"name":"n","owner":"o","ref":"r"}`, missing: "code"},
			{body: `{"code":"c","ref":null}`,
				want: `{"id":"a","opened":null,"phase":"reset","label":"both","batch":"generated","name":null,"code":"c","ref":null,"owner":"system","kind":"s"}`},
		}
		for _, tc := range replaces {
			t.Run("replace "+tc.body, func(t *testing.T) {
				f.seed(t)
				err := f.replaceA(t, tc.body)
				if tc.missing != "" {
					assertCode(t, err, quarry.ECodeRequiredMember, `a replace body must name member "`+tc.missing+`"`)
					assert.JSONEq(t, crSeeded, f.held(t, "a"), "nothing is written")
					return
				}
				require.NoError(t, err)
				assert.JSONEq(t, tc.want, f.held(t, "a"))
			})
		}
		for _, tc := range []struct {
			name  string
			parse func() (*patch.ParsedPatch, error)
		}{
			{"a merge's null", func() (*patch.ParsedPatch, error) {
				parsed, err := f.r.ParseMergePatch([]byte(`{"ref":null}`))
				return parsed, err
			}},
			{"a remove", func() (*patch.ParsedPatch, error) {
				parsed, err := f.r.ParsePatch([]byte(`[{"op":"remove","path":"/ref"}]`))
				return parsed, err
			}},
			{"a replace of null", func() (*patch.ParsedPatch, error) {
				parsed, err := f.r.ParsePatch([]byte(`[{"op":"replace","path":"/ref","value":null}]`))
				return parsed, err
			}},
			{"an add of null", func() (*patch.ParsedPatch, error) {
				parsed, err := f.r.ParsePatch([]byte(`[{"op":"add","path":"/ref","value":null}]`))
				return parsed, err
			}},
			{"a move from it", func() (*patch.ParsedPatch, error) {
				parsed, err := f.r.ParsePatch([]byte(`[{"op":"move","from":"/ref","path":"/label"}]`))
				return parsed, err
			}},
			{"the server's null", func() (*patch.ParsedPatch, error) {
				parsed, err := f.r.ServerMergePatchMap(map[string]any{"ref": nil})
				return parsed, err
			}},
		} {
			t.Run("patch "+tc.name, func(t *testing.T) {
				f.seed(t)
				err := f.updateA(t, tc.parse)
				assertCode(t, err, patch.ECodeOpNotAllowed, "required on patch")
				assert.JSONEq(t, crSeeded, f.held(t, "a"), "nothing is written")
			})
		}
		t.Run("patch of the others", func(t *testing.T) {
			f.seed(t)
			err := f.updateA(t, func() (*patch.ParsedPatch, error) {
				parsed, parseErr := f.r.ParseMergePatch([]byte(`{"ref":"r","name":null,"code":null,"owner":null}`))
				return parsed, parseErr
			})
			require.NoError(t, err)
			assert.JSONEq(t, `{"id":"a","opened":"s","phase":"s","label":"s","batch":"s","name":null,"code":null,"ref":"r","owner":null,"kind":"s"}`, f.held(t, "a"),
				"a patch writes a column required on patch, and clears those required on other writes")
		})
	})
}

// columnRulesDefineRefusals holds a row's rule declarations to what a write
// can follow: New refuses a column default on patch, which writes no row
// whole, a default on a write that requires its column, a field's default
// or default_on tag, naming the option that defaults a column, the quarry
// tag's required, naming the required tag that says the same, and a
// required tag naming a write that does not write the field.
func columnRulesDefineRefusals(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		provider, db := b.open(t)
		b.create(t, db, crTable())
		type (
			defaultTagged struct {
				ID    string  `json:"id"    db:"id"`
				Label *string `json:"label" db:"label" quarry:"patch" default:"x"`
			}
			defaultScopeTagged struct {
				ID    string  `json:"id"    db:"id"`
				Label *string `json:"label" db:"label" quarry:"patch" default_on:"create"`
			}
			requiredPatchCapability struct {
				ID   string  `json:"id"   db:"id"`
				Name *string `json:"name" db:"name" quarry:"filter,patch,required"`
			}
			requiredCreateCapability struct {
				ID   string  `json:"id"   db:"id"`
				Kind *string `json:"kind" db:"kind" quarry:"create,required"`
			}
			requiredUnwrittenReplace struct {
				ID   string  `json:"id"   db:"id"`
				Kind *string `json:"kind" db:"kind" quarry:"create" required:"replace"`
			}
			requiredReadOnly struct {
				ID   string  `json:"id"   db:"id"`
				Name *string `json:"name" db:"name" required:"create"`
			}
		)
		cases := []struct {
			name, want string
			new        func() error
		}{
			{"a default on patch", `Default column "label": DefaultOn lists patch, but a patch writes no row whole`, func() error {
				_, err := quarry.New[crRow](provider, "cr_rows", quarry.ClientKeys(), quarry.Default("label", "x", quarry.DefaultOn(core.WritePatch)))
				return err
			}},
			{"a default on a write that requires its column", `Default column "name" is required on create, where a body always names it, so the default never applies there`, func() error {
				_, err := quarry.New[crRow](provider, "cr_rows", quarry.ClientKeys(), quarry.Default("name", "x"))
				return err
			}},
			{"a field's default tag", `field Label: default:"x" defaults a typed document's member; a column's default is the resource's quarry.Default or quarry.GeneratedDefault option`, func() error {
				_, err := quarry.New[defaultTagged](provider, "cr_rows", quarry.ClientKeys())
				return err
			}},
			{"a field's default_on tag", `field Label: default_on:"create" defaults a typed document's member`, func() error {
				_, err := quarry.New[defaultScopeTagged](provider, "cr_rows", quarry.ClientKeys())
				return err
			}},
			{"required in a patch field's quarry tag", `field Name: quarry tag capability required is the required tag: write required:"create,replace", which lists the writes that must name the field`, func() error {
				_, err := quarry.New[requiredPatchCapability](provider, "cr_rows", quarry.ClientKeys())
				return err
			}},
			{"required in a create field's quarry tag", `field Kind: quarry tag capability required is the required tag: write required:"create", which`, func() error {
				_, err := quarry.New[requiredCreateCapability](provider, "cr_rows", quarry.ClientKeys())
				return err
			}},
			{"a create field required on replace", `field Kind: required:"replace" names replace, which does not write a create field`, func() error {
				_, err := quarry.New[requiredUnwrittenReplace](provider, "cr_rows", quarry.ClientKeys())
				return err
			}},
			{"a read-only field required", `field Name: required:"create" names create, which does not write the field`, func() error {
				_, err := quarry.New[requiredReadOnly](provider, "cr_rows", quarry.ClientKeys())
				return err
			}},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				assert.ErrorContains(t, c.new(), c.want)
			})
		}
	})
}
