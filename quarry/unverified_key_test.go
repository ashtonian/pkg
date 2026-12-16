//go:build unit

package quarry_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
)

// A resource declared UnverifiedKey serves the reads alone, whatever its
// columns would let it write, and Define refuses Operations naming a write.
func TestUnverifiedKey_DeclaresOnlyReads(t *testing.T) {
	type entry struct {
		ID        string     `json:"id"         db:"id"`
		Name      string     `json:"name"       db:"name"       quarry:"patch"`
		DeletedAt *time.Time `json:"deleted_at" db:"deleted_at"`
	}
	reads := []quarry.Operation{quarry.OperationList, quarry.OperationFacets, quarry.OperationGet}
	for _, tt := range []struct {
		name string
		opts []quarry.ResourceOption
		want []quarry.Operation
		err  string
	}{
		{name: "by default", want: reads},
		{name: "with a deleted column", opts: []quarry.ResourceOption{quarry.DeletedColumn("deleted_at")}, want: reads},
		{name: "a read named", opts: []quarry.ResourceOption{quarry.Operations(quarry.OperationGet)}, want: []quarry.Operation{quarry.OperationGet}},
		{
			name: "a write named", opts: []quarry.ResourceOption{quarry.Operations(quarry.OperationList, quarry.OperationUpdate)},
			err: `quarry: entries: Operations: "update" writes rows, and UnverifiedKey declares a resource that only reads`,
		},
		{
			name: "a restore named without a deleted column", opts: []quarry.ResourceOption{quarry.Operations(quarry.OperationRestore)},
			err: `quarry: entries: Operations: the resource serves no "restore" operation`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			entries, err := quarry.Define[entry]("entries", append(tt.opts, quarry.UnverifiedKey())...)
			if tt.err != "" {
				require.EqualError(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			doc := entries.Schema()
			assert.Equal(t, tt.want, doc.Operations)
		})
	}
}
