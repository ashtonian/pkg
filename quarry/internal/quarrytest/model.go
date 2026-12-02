//go:build unit || integration || concurrency

package quarrytest

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
)

// BindModel binds m on p, as every fixture with relations does, and holds
// what a model promises a tool that reads it with no provider: each
// member's document (Model.Schema) is the one its bound resource serves.
func BindModel(tb testing.TB, m *quarry.Model, p *quarry.Provider, opts ...quarry.ModelBindOption) *quarry.Resources {
	tb.Helper()
	bound, err := m.Bind(p, opts...)
	require.NoError(tb, err)
	reg := quarry.NewSchemaRegistry()
	err = quarry.RegisterResources(reg, bound)
	require.NoError(tb, err)
	for _, def := range m.Definitions() {
		served := reg.SchemaFor(def.Table())
		assert.Equal(tb, m.Schema(def), served, "%s: the model's document is the bound resource's", def.Table())
	}
	return bound
}
