//go:build integration

package corpus

import (
	"database/sql"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
	"github.com/ashtonian/pkg/quarry/patch"
)

// namedOwner and namedTag are the rows a many-to-many relates, each
// table named by the case.
type namedOwner struct {
	ID string `json:"id" db:"id" quarry:"filter,sort"`
}

type namedTag struct {
	ID int64 `json:"id" db:"id" quarry:"filter,sort"`
}

// relationTableNames names the tables of a many-to-many: its owners, its
// pair table and its targets.
type relationTableNames struct {
	name                      string
	owners, junction, targets string
}

// A relation's tables may take any name, one a statement names its own
// rows by among them: a pair table named target__, the alias a delete's
// subquery read the targets by, was hidden by it, the correlation turned
// into a tautology and a remove of one target unpaired them all. The pair
// table's target column is named as the target's key, id. Each change
// leaves the owner's pairs exactly as it asks, the pairs it keeps in
// place (their mark, which quarry never writes, stays), and another
// owner's pairs untouched.
func relationWritesTablesNamedAsAliases(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		for _, tt := range []relationTableNames{
			{name: "names no statement uses", owners: "owners", junction: "owner_tags", targets: "tags"},
			{name: "a pair table named as the targets' alias", owners: "owners", junction: "target__", targets: "tags"},
			{name: "a pair table named as the owners' alias", owners: "owners", junction: "owner__", targets: "tags"},
			{name: "a pair table named as the held pairs' alias", owners: "owners", junction: "held__", targets: "tags"},
			{name: "tables named as each other's aliases", owners: "target__", junction: "held__", targets: "owner__"},
		} {
			t.Run(tt.name, func(t *testing.T) {
				p, db := b.open(t)
				b.load(t, db, sqlTable{name: tt.owners, key: []string{"id"}, columns: []sqlColumn{column[string]("id").required()}},
					[][]any{{"p"}, {"q"}})
				b.load(t, db, sqlTable{name: tt.targets, key: []string{"id"}, columns: []sqlColumn{column[int64]("id").required()}},
					[][]any{{int64(1)}, {int64(2)}, {int64(3)}})
				b.load(t, db, sqlTable{name: tt.junction, key: []string{"owner_id", "id"}, columns: []sqlColumn{
					column[string]("owner_id").required(), column[int64]("id").required(), column[string]("mark"),
				}}, [][]any{{"p", int64(1), "loaded"}, {"p", int64(2), "loaded"}, {"q", int64(1), "loaded"}, {"q", int64(2), "loaded"}})
				ownersDef := quarry.MustDefine[namedOwner](tt.owners)
				tags := quarry.MustDefine[namedTag](tt.targets)
				model := quarry.MustModel(quarry.Related(ownersDef, "tags", quarry.ManyToMany(tags, quarry.Through(tt.junction, "owner_id", "id"), quarry.Writable())))
				owners := quarry.Of(quarrytest.BindModel(t, model, p), ownersDef)
				update := func(body string) {
					t.Helper()
					parsed, err := owners.ParsePatch([]byte(body))
					require.NoError(t, err, body)
					_, err = owners.Update(t.Context(), parsed, quarry.ByID("p"), quarry.Scope{})
					require.NoError(t, err, body)
				}
				untouched := []string{"q:1:loaded", "q:2:loaded"}

				update(`[{"op":"remove","path":"/tags","value":[1]}]`)
				assert.Equal(t, slices.Concat([]string{"p:2:loaded"}, untouched), markedPairs(t, b, db, tt.junction),
					"a remove unpairs the target it names alone")
				update(`[{"op":"replace","path":"/tags","value":[2,3]}]`)
				assert.Equal(t, slices.Concat([]string{"p:2:loaded", "p:3:"}, untouched), markedPairs(t, b, db, tt.junction),
					"a replace keeps the pair it names in place and writes the one it lacks")
				update(`[{"op":"add","path":"/tags","value":[1]}]`)
				assert.Equal(t, slices.Concat([]string{"p:1:", "p:2:loaded", "p:3:"}, untouched), markedPairs(t, b, db, tt.junction),
					"an add writes the pair it lacks")
				update(`[{"op":"replace","path":"/tags","value":[]}]`)
				assert.Equal(t, untouched, markedPairs(t, b, db, tt.junction), "a replace of no targets unpairs the owner alone")
			})
		}
	})
}

// markedPairs are the pairs of junction, a pair table of (owner_id, id,
// mark), as "owner:target:mark", the mark empty where it is NULL, sorted.
func markedPairs(t *testing.T, b sqlBackend, db *sql.DB, junction string) []string {
	t.Helper()
	var pairs []string
	for _, row := range b.tableRows(t, db, junction, "owner_id", "id", "mark") {
		mark := ""
		if row[2] != nil {
			mark = columnText(t, row[2])
		}
		pairs = append(pairs, columnText(t, row[0])+":"+columnText(t, row[1])+":"+mark)
	}
	slices.Sort(pairs)
	return pairs
}

// wideTag is a target keyed by an unsigned integer, which every provider
// stores as a 64-bit signed one.
type wideTag struct {
	ID uint64 `json:"id" db:"id" quarry:"filter,sort"`
}

// A relation's target key above int64's range is one the key's Go type
// holds and no provider stores, as a column's value is
// (integersBeyondStorage): writing it is the request's E2077 on every
// provider, before any pair changes, whatever the change. A replace that
// named it unpaired the owner's targets on the Memory engine and paired
// nothing.
func relationWritesKeysBeyondStorage(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, db := b.open(t)
		b.load(t, db, sqlTable{name: "wide_owners", key: []string{"id"}, columns: []sqlColumn{column[string]("id").required()}},
			[][]any{{"p"}, {"q"}})
		b.load(t, db, sqlTable{name: "wide_tags", key: []string{"id"}, columns: []sqlColumn{column[int64]("id").required()}},
			[][]any{{int64(2)}, {int64(3)}})
		b.load(t, db, sqlTable{name: "wide_owner_tags", key: []string{"owner_id", "tag_id"}, columns: []sqlColumn{
			column[string]("owner_id").required(), column[int64]("tag_id").required(),
		}}, [][]any{{"p", int64(2)}, {"q", int64(2)}})
		ownersDef := quarry.MustDefine[namedOwner]("wide_owners")
		tags := quarry.MustDefine[wideTag]("wide_tags")
		model := quarry.MustModel(quarry.Related(ownersDef, "tags", quarry.ManyToMany(tags, quarry.Through("wide_owner_tags", "owner_id", "tag_id"), quarry.Writable())))
		owners := quarry.Of(quarrytest.BindModel(t, model, p), ownersDef)
		pairs := func() []string {
			t.Helper()
			var out []string
			for _, row := range b.tableRows(t, db, "wide_owner_tags", "owner_id", "tag_id") {
				out = append(out, columnText(t, row[0])+":"+columnText(t, row[1]))
			}
			slices.Sort(out)
			return out
		}
		held := []string{"p:2", "q:2"}

		for _, tt := range []struct {
			name, body string
			merge      bool
		}{
			{name: "replace", body: `[{"op":"replace","path":"/tags","value":[9223372036854775808]}]`},
			{name: "replace beside a stored key", body: `[{"op":"replace","path":"/tags","value":[3,9223372036854775808]}]`},
			{name: "add", body: `[{"op":"add","path":"/tags","value":[9223372036854775808]}]`},
			{name: "remove", body: `[{"op":"remove","path":"/tags","value":[2,9223372036854775808]}]`},
			{name: "merge", body: `{"tags":[9223372036854775808]}`, merge: true},
		} {
			t.Run(tt.name, func(t *testing.T) {
				var parsed *patch.ParsedPatch
				var err error
				if tt.merge {
					parsed, err = owners.ParseMergePatch([]byte(tt.body))
				} else {
					parsed, err = owners.ParsePatch([]byte(tt.body))
				}
				require.NoError(t, err, "a uint64 holds the key")
				_, err = owners.Update(t.Context(), parsed, quarry.ByID("p"), quarry.Scope{})
				requireParseCode(t, err, patch.ECodePatchValueInvalid)
				assert.Equal(t, held, pairs(), "no pair changes")
			})
		}
		t.Run("create", func(t *testing.T) {
			_, err := owners.Create(t.Context(), batch(t, owners, `[{"id":"r","tags":[9223372036854775808]}]`), quarry.Scope{})
			requireParseCode(t, err, patch.ECodePatchValueInvalid)
			assert.Equal(t, held, pairs(), "no pair is written")
			assert.Len(t, b.tableRows(t, db, "wide_owners", "id"), 2, "no owner is created")
		})
	})
}
