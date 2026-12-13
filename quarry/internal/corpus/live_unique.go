//go:build integration

package corpus

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/dbtest"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
	"github.com/ashtonian/pkg/quarry/patch"
)

// badge is a row of lu_badges, whose code is unique within its tenant
// among the live rows alone.
type badge struct {
	ID        string     `json:"id"         db:"id"         quarry:"filter,sort"`
	TenantID  string     `json:"-"          db:"tenant_id"`
	Code      *string    `json:"code"       db:"code"       quarry:"filter,patch"`
	Name      string     `json:"name"       db:"name"       quarry:"filter,patch"`
	DeletedAt *time.Time `json:"deleted_at" db:"deleted_at"`
}

func badgeID(b badge) string { return b.ID }

// badgeCode is lu_badges' unique constraint over the tenant and the code,
// among the live rows alone.
const badgeCode = "lu_badges_code"

// badgeTable is lu_badges, its code unique among the live rows alone: a
// unique index partial on deleted_at being NULL on a SQL engine.
func badgeTable() sqlTable {
	table := sqlTable{name: "lu_badges", key: []string{"id"}, columns: []sqlColumn{
		column[string]("id").required(), column[string]("tenant_id").required(), column[string]("code"),
		column[string]("name").required(), column[time.Time]("deleted_at"),
	}, unique: []sqlUnique{{name: badgeCode, columns: []string{"tenant_id", "code"}, liveOn: "deleted_at"}}}
	return table
}

// badgeFixture is a fresh database of lu_badges holding t1's b1 (A), b2
// (B, deleted), b3 (C), b4 (D, deleted) and b5 (E, deleted), and t2's x1
// (A).
type badgeFixture struct {
	badges *quarry.Resource[badge]
}

// openBadges opens a badge fixture on b.
func openBadges(t *testing.T, b sqlBackend) badgeFixture {
	t.Helper()
	p, db := b.open(t)
	at := createClock
	b.load(t, db, badgeTable(), [][]any{
		{"b1", "t1", "A", "one", nil},
		{"b2", "t1", "B", "two", at},
		{"b3", "t1", "C", "three", nil},
		{"b4", "t1", "D", "four", at},
		{"b5", "t1", "E", "five", at},
		{"x1", "t2", "A", "theirs", nil},
	})
	badges, err := quarry.New[badge](p, "lu_badges",
		quarry.TenantColumn("tenant_id"), quarry.DeletedColumn("deleted_at"),
		quarry.LiveUnique(badgeCode, "tenant_id", "code"))
	require.NoError(t, err)
	require.NoError(t, p.Check(t.Context()), "the partial index holds the constraint")
	f := badgeFixture{badges: badges}
	return f
}

// codes are t1's rows as id=code, deleted ones marked, sorted.
func (f badgeFixture) codes(t *testing.T) []string {
	t.Helper()
	page := listPage(t, f.badges, listAll(t, f.badges), quarry.Scope{Tenant: "t1", IncludeDeleted: true})
	out := make([]string, len(page.Items))
	for i, item := range page.Items {
		out[i] = item.ID + "=" + *item.Code
		if item.DeletedAt != nil {
			out[i] += " (deleted)"
		}
	}
	slices.Sort(out)
	return out
}

// patch is body as a merge patch of lu_badges.
func (f badgeFixture) patch(t *testing.T, body string) *patch.ParsedPatch {
	t.Helper()
	parsed, err := f.badges.ParseMergePatch([]byte(body))
	require.NoError(t, err)
	return parsed
}

// liveUniqueConflicts: a unique constraint among the live rows alone
// conflicts with a live row's values and with no deleted row's, on a
// create, an update and a restore alike, every provider reporting the
// constraint by name: a create or an update may take a deleted row's
// values, a delete frees a row's, and a restore of a row whose values a
// live row took since conflicts.
func liveUniqueConflicts(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		f := openBadges(t, b)
		ctx := t.Context()
		t1 := quarry.Scope{Tenant: "t1"}
		want := conflict{Table: "lu_badges", Kind: core.ConstraintUnique, Constraint: badgeCode, Columns: []string{"tenant_id", "code"}, Index: -1}

		_, err := f.badges.Create(ctx, batch(t, f.badges, `[{"id":"n1","code":"B","name":"takes a deleted row's"}]`), t1)
		require.NoError(t, err, "a deleted row's code is free")

		_, err = f.badges.Create(ctx, batch(t, f.badges, `[{"id":"n2","code":"Z","name":"free"},{"id":"n3","code":"A","name":"live b1's"}]`), t1)
		inserted := want
		inserted.Index = b.batchIndex(1)
		assert.Equal(t, inserted, conflictOf(t, err, "insert"), "a live row's code is taken")

		_, err = f.badges.Update(ctx, f.patch(t, `{"code":"D"}`), quarry.ByID("b3"), t1)
		require.NoError(t, err, "an update may take a deleted row's code")
		_, err = f.badges.Update(ctx, f.patch(t, `{"code":"A"}`), quarry.ByID("b3"), t1)
		assert.Equal(t, want, conflictOf(t, err, "owner"), "an update may not take a live row's")

		_, err = f.badges.Delete(ctx, quarry.ByID("b1"), t1)
		require.NoError(t, err)
		_, err = f.badges.Create(ctx, batch(t, f.badges, `[{"id":"n4","code":"A","name":"freed by the delete"}]`), t1)
		require.NoError(t, err, "a delete frees the row's code")

		_, err = f.badges.Restore(ctx, quarry.ByID("b1"), t1)
		assert.Equal(t, want, conflictOf(t, err, "owner"), "a restore may not take back a code a live row took since")
		_, err = f.badges.Restore(ctx, quarry.ByID("b2"), t1)
		assert.Equal(t, want, conflictOf(t, err, "owner"))
		restored, err := f.badges.Restore(ctx, quarry.ByID("b5"), t1)
		require.NoError(t, err, "a restore of a free code")
		assert.Equal(t, []string{"b5"}, quarrytest.ItemIDs(restored.Changed, badgeID))

		assert.Equal(t, []string{
			"b1=A (deleted)", "b2=B (deleted)", "b3=D", "b4=D (deleted)", "b5=E", "n1=B", "n4=A",
		}, f.codes(t), "only the writes that took a free code wrote")
	})
}

// liveUniqueUpserts: a create with OnConflict on a unique constraint among
// the live rows alone conflicts with live rows alone: a row whose values
// only a deleted row holds is created, one a live row holds is resolved
// against that row, and Revive, which no deleted row could need there, is
// refused before any statement.
func liveUniqueUpserts(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		f := openBadges(t, b)
		ctx := t.Context()
		t1 := quarry.Scope{Tenant: "t1"}

		skipped, err := f.badges.Create(ctx, batch(t, f.badges, `[{"id":"u1","code":"B","name":"new"},{"id":"u2","code":"A","name":"held"}]`), t1,
			quarry.OnConflict(badgeCode, quarry.SkipExisting()))
		require.NoError(t, err)
		assert.Equal(t, []string{"u1"}, quarrytest.ItemIDs(skipped.Created, badgeID), "b2, deleted, holds B for no conflict")
		assert.Equal(t, []string{"b1"}, quarrytest.ItemIDs(skipped.Existing, badgeID), "b1 holds A")

		merged, err := f.badges.Create(ctx, batch(t, f.badges, `[{"id":"b3","code":"C","name":"merged"},{"id":"u4","code":"D","name":"new"}]`), t1,
			quarry.OnConflict(badgeCode, quarry.MergeExisting()))
		require.NoError(t, err)
		assert.Equal(t, []string{"b3"}, quarrytest.ItemIDs(merged.Updated, badgeID), "a row naming b3's key merges into it")
		assert.Equal(t, "merged", merged.Updated[0].Name)
		assert.Equal(t, []string{"u4"}, quarrytest.ItemIDs(merged.Created, badgeID), "b4, deleted, holds D for no conflict")

		_, err = f.badges.Create(ctx, batch(t, f.badges, `[{"id":"u5","code":"E","name":"revived"}]`), t1,
			quarry.OnConflict(badgeCode, quarry.MergeExisting(quarry.Revive())))
		require.ErrorIs(t, err, quarry.ErrUnsupported)

		assert.Equal(t, []string{
			"b1=A", "b2=B (deleted)", "b3=C", "b4=D (deleted)", "b5=E (deleted)", "u1=B", "u4=D",
		}, f.codes(t))
	})
}

// liveItem is a row of a table catalogLiveUniques declares a unique
// constraint of.
type liveItem struct {
	ID        string     `json:"id"         db:"id"`
	SKU       string     `json:"sku"        db:"sku"`
	DeletedAt *time.Time `json:"deleted_at" db:"deleted_at"`
	RetiredAt *time.Time `json:"retired_at" db:"retired_at"`
}

// catalogLiveUniques: a SQL provider's check takes a unique constraint
// among the live rows alone where a unique index of its name and columns
// is partial on the deleted column being NULL, however the database
// renders or keeps the predicate, and refuses it, with a
// *DeclarationError saying why, where the index holds over every row or
// is partial on another column; a unique constraint over every row is
// refused where the index is partial. A partial index of any other
// predicate holds no constraint.
func catalogLiveUniques(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		q := b.dialect.QuoteIdent
		p, db := b.open(t)
		table := func(name string) string {
			created := "CREATE TABLE " + q(name) + " (id TEXT PRIMARY KEY, sku TEXT, deleted_at " + b.declared(column[time.Time]("deleted_at")) +
				", retired_at " + b.declared(column[time.Time]("retired_at")) + ")"
			return created
		}
		index := func(name, where string) string {
			created := "CREATE UNIQUE INDEX " + q(name+"_sku") + " ON " + q(name) + " (sku)" + where
			return created
		}
		for _, stmt := range []string{
			table("cl_live"), index("cl_live", " WHERE "+q("deleted_at")+" IS NULL"),
			table("cl_enclosed"), index("cl_enclosed", " WHERE (("+q("deleted_at")+" IS NULL))"),
			table("cl_full"), index("cl_full", ""),
			table("cl_partial"), index("cl_partial", " WHERE deleted_at IS NULL"),
			table("cl_retired"), index("cl_retired", " WHERE retired_at IS NULL"),
			table("cl_other"), index("cl_other", " WHERE sku <> 'x'"),
		} {
			dbtest.Exec(t, db, stmt)
		}
		declare := func(name string, live bool) {
			unique := quarry.Unique(name+"_sku", "sku")
			if live {
				unique = quarry.LiveUnique(name+"_sku", "sku")
			}
			quarry.MustNew[liveItem](p, name, quarry.DeletedColumn("deleted_at"), unique)
		}
		declare("cl_live", true)
		declare("cl_enclosed", true)
		declare("cl_full", true)
		declare("cl_partial", false)
		declare("cl_retired", true)
		declare("cl_other", true)
		err := p.Check(t.Context())
		require.Error(t, err)
		key := func(table string) string {
			if b.engine == SQLite {
				// SQLite names no index of a clause, the key's among them.
				return "(id), the key"
			}
			named := table + "_pkey (id), the key"
			return named
		}
		assert.Equal(t, []string{
			`quarry: cl_full: declares LiveUnique("cl_full_sku", "sku"), which table cl_full does not hold: its unique index cl_full_sku (sku) holds over every row: a constraint among the live rows alone is a unique index partial on deleted_at IS NULL`,
			`quarry: cl_partial: declares Unique("cl_partial_sku", "sku"), which table cl_partial does not hold: its unique index cl_partial_sku (sku) where deleted_at IS NULL holds among the rows deleted_at is NULL in alone: declare it with LiveUnique`,
			`quarry: cl_retired: declares LiveUnique("cl_retired_sku", "sku"), which table cl_retired does not hold: its unique index cl_retired_sku (sku) where retired_at IS NULL is partial on another column than the deleted column deleted_at`,
			`quarry: cl_other: declares LiveUnique("cl_other_sku", "sku"), which table cl_other does not hold: no unique index of its holds it; it holds ` + key("cl_other"),
		}, sortedLike(strings.Split(err.Error(), "\n"), "cl_full", "cl_partial", "cl_retired", "cl_other"),
			"cl_live and cl_enclosed are held: the predicate bare, quoted or enclosed")
		declaration, ok := errors.AsType[*quarry.DeclarationError](err)
		require.True(t, ok, "%v", err)
		assert.Contains(t, declaration.Declared, "LiveUnique(")
	})
}

// sortedLike is lines in the order of the tables they name, as order
// names them, for a check whose refusals come in no order it promises.
func sortedLike(lines []string, order ...string) []string {
	rank := func(line string) int {
		at := slices.IndexFunc(order, func(table string) bool {
			named := strings.HasPrefix(line, "quarry: "+table+":")
			return named
		})
		return at
	}
	sorted := slices.Clone(lines)
	slices.SortStableFunc(sorted, func(a, b string) int {
		order := rank(a) - rank(b)
		return order
	})
	return sorted
}
