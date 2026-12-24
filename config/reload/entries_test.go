package reload

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

// A reload rebuilds an index entry over the list beneath it as it is now,
// so the lower source's other elements take effect, and nothing is
// reported shadowed.
func TestEntries_ReloadSeesTheListBeneath(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "pool: [{host: a, port: 1}, {host: b, port: 2}]\n")
	for _, tt := range withAndWithoutProvenance {
		t.Run(tt.name, func(t *testing.T) {
			opts := append([]config.Option{config.WithFile(file), config.WithOverrideEntries(configtest.ReadEntries(map[string]any{"pool[1].port": 9}))}, tt.opts...)
			loader := config.NewLoader[configtest.EditConfig](opts...)
			r, err := New(t.Context(), loader, configtest.DiscardLogger())
			require.NoError(t, err)
			configtest.WriteFile(t, file, "pool: [{host: a, port: 5}, {host: b, port: 2}]\n")
			res, err := r.Reload(t.Context())
			require.NoError(t, err)
			assert.Equal(t, []configtest.EditServer{{Host: "a", Port: 5}, {Host: "b", Port: 9}}, r.Config().Pool)
			assert.Empty(t, res.Shadowed)
			configtest.WriteFile(t, file, "pool: [{host: a, port: 1}, {host: b, port: 2}]\n")
		})
	}
}
