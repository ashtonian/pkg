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

// Each route states the preconditions it holds requests to: every route
// of a tagged resource is Tagged, and RequirePreconditions marks the
// one-row writes that read If-Match, replace, update and delete, but no
// restore, batch or read.
func TestRoutes_StateTheirPreconditions(t *testing.T) {
	items, err := quarry.New[paramItem](onSQLite, "route_items", quarry.DeletedColumn("deleted_at"))
	require.NoError(t, err)
	tagger := TagFunc[paramItem](func(paramItem) (string, error) { return "t", nil })
	required := map[string]bool{"PUT {id}": true, "PATCH {id}": true, "DELETE {id}": true}
	for _, tt := range []struct {
		name     string
		opts     []Option
		tagged   bool
		requires bool
	}{
		{name: "untagged"},
		{name: "tagged", opts: []Option{WithTagger[paramItem](tagger)}, tagged: true},
		{name: "required", opts: []Option{WithTagger[paramItem](tagger), RequirePreconditions()}, tagged: true, requires: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			routes, err := Routes(items, unscoped, tt.opts...)
			require.NoError(t, err)
			var methods []string
			for _, route := range routes {
				name := route.Method + " " + route.Path
				methods = append(methods, name)
				assert.Equal(t, tt.tagged, route.Tagged, name)
				assert.Equal(t, tt.requires && required[name], route.RequiresPrecondition, name)
			}
			assert.Contains(t, methods, "POST {id}/restore")
		})
	}
}
