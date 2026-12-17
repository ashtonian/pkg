//go:build integration

package corpus

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/internal/dbtest"
	"github.com/ashtonian/pkg/quarry/patch"
)

// fixedRow is a row of fm_fixed, whose columns are domains over the types a
// cast reads as one character or one bit when it names no length.
type fixedRow struct {
	ID   string  `json:"id"   db:"id"   quarry:"filter"`
	Code *string `json:"code" db:"code" quarry:"patch"`
	Bits *string `json:"bits" db:"bits" quarry:"patch"`
}

// A value written to a domain over CHAR(n) or BIT(n) is stored whole by every
// write, and one longer than n is refused, not cut.
func writesKeepADomainsWholeValue(t *testing.T, engine Engine) {
	runInExecModes(t, engine, func(t *testing.T, b sqlBackend) {
		provider, db := b.open(t)
		if b.postgresFamily() {
			dbtest.Exec(t, db, "CREATE DOMAIN fixed_char AS CHAR(5)", "CREATE DOMAIN fixed_bits AS BIT(4)")
		}
		b.create(t, db, sqlTable{name: "fm_fixed", key: []string{"id"}, columns: []sqlColumn{
			column[string]("id").required(), column[*string]("code").holding(Postgres, "fixed_char"), column[*string]("bits").holding(Postgres, "fixed_bits"),
		}})
		ctx := t.Context()
		r, err := quarry.New[fixedRow](provider, "fm_fixed", quarry.ClientKeys())
		require.NoError(t, err)
		require.NoError(t, provider.Check(ctx))
		for _, column := range []struct {
			name                           string
			created, updated, batched, put string
			long                           string
			value                          func(fixedRow) *string
		}{
			{"code", "abcde", "fghij", "klmno", "pqrst", "toolong", func(row fixedRow) *string { return row.Code }},
			{"bits", "0000", "1010", "0101", "1111", "10101", func(row fixedRow) *string { return row.Bits }},
		} {
			if column.name == "bits" && b.engine == Postgres {
				continue // pgx reads a PostgreSQL bit column into no string
			}
			t.Run(column.name, func(t *testing.T) {
				id := "row-" + column.name
				creating := func(value string) []*quarry.CreateRequest {
					reqs := batch(t, r, `[{"id":"`+id+`","`+column.name+`":"`+value+`"}]`)
					return reqs
				}
				patching := func(value string) *patch.ParsedPatch {
					parsed, err := r.ParseMergePatch([]byte(`{"` + column.name + `":"` + value + `"}`))
					require.NoError(t, err)
					return parsed
				}
				holds := func(want, write string) {
					t.Helper()
					got, err := r.Get(ctx, nil, quarry.Key{id}, quarry.Scope{})
					require.NoError(t, err)
					value := column.value(got.Item)
					require.NotNil(t, value, "after %s", write)
					assert.Equal(t, want, *value, "after %s", write)
				}

				_, err := r.Create(ctx, creating(column.created), quarry.Scope{})
				require.NoError(t, err)
				holds(column.created, "a create")
				_, err = r.Update(ctx, patching(column.updated), quarry.ByID(id), quarry.Scope{})
				require.NoError(t, err)
				holds(column.updated, "an update")
				_, err = r.UpdateBatch(ctx, []quarry.RowUpdate{{Key: quarry.Key{id}, Patch: patching(column.batched)}}, quarry.Scope{}, quarry.SkipUnchanged())
				require.NoError(t, err)
				holds(column.batched, "a batch")
				_, err = r.Create(ctx, creating(column.put), quarry.Scope{}, quarry.OnConflict(quarry.KeyConflict, quarry.MergeExisting()))
				require.NoError(t, err)
				holds(column.put, "an upsert")

				if !b.postgresFamily() {
					return // SQLite declares no length
				}
				_, err = r.Update(ctx, patching(column.long), quarry.ByID(id), quarry.Scope{})
				require.Error(t, err)
				holds(column.put, "a value too long")
			})
		}
	})
}
