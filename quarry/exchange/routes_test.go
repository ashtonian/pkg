//go:build unit

package exchange

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
)

// Routes refuses a resource whose operations it cannot serve as routes: one
// that serves none, registered for its schema document alone, and one that
// serves facets, which ride on the list route, but no list.
func TestRoutes_RefusesWhatItCannotServe(t *testing.T) {
	for _, tt := range []struct {
		name string
		ops  []quarry.Operation
		want string
	}{
		{"no operation", nil, "exchange: route_items: the resource serves no operation (quarry.Operations names none)"},
		{"facets without list", []quarry.Operation{quarry.OperationFacets}, "exchange: route_items: facets are served on the list route, and the resource serves no list"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			items, err := quarry.New[paramItem](onSQLite, "route_items", quarry.Operations(tt.ops...))
			require.NoError(t, err)
			_, err = Routes(items, unscoped)
			assert.EqualError(t, err, tt.want)
		})
	}
}
