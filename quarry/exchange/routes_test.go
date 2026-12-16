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

// A list route states the rows it answers without a page size, under the
// bounds WithListOptions gives; no other route has one. Options that bound
// nothing, and those of a resource that serves no list, are refused.
func TestRoutes_WithListOptions(t *testing.T) {
	for _, tt := range []struct {
		name string
		ops  []quarry.Operation
		opts []Option
		want int
		err  string
	}{
		{name: "the resource's", want: 20},
		{name: "bounded", opts: []Option{WithListOptions(quarry.PageBounds(5, 10))}, want: 5},
		{name: "bounded twice", opts: []Option{WithListOptions(quarry.PageBounds(5, 10)), WithListOptions(quarry.PageBounds(3, 30))}, want: 3},
		{name: "bounded twice, the other way round", opts: []Option{WithListOptions(quarry.PageBounds(3, 30)), WithListOptions(quarry.PageBounds(5, 10))}, want: 3},
		{name: "a default above the resource's", opts: []Option{WithListOptions(quarry.PageBounds(50, 500))}, want: 50},
		{name: "a default above the resource's maximum", opts: []Option{WithListOptions(quarry.PageBounds(200, 500))}, want: 100},
		{
			name: "no bounds", opts: []Option{WithListOptions(quarry.PageBounds(10, 5))},
			err: "exchange: a list of route_items: quarry: route_items: PageBounds(10, 5): the default must be positive and at most the maximum",
		},
		{
			name: "no list", ops: []quarry.Operation{quarry.OperationGet}, opts: []Option{WithListOptions(quarry.PageBounds(5, 10))},
			err: "exchange: route_items: WithListOptions: the resource serves no list",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			resourceOpts := []quarry.Option{quarry.PageSize(20, 100)}
			if tt.ops != nil {
				resourceOpts = append(resourceOpts, quarry.Operations(tt.ops...))
			}
			items, err := quarry.New[paramItem](onSQLite, "route_items", resourceOpts...)
			require.NoError(t, err)
			routes, err := Routes(items, unscoped, tt.opts...)
			if tt.err != "" {
				require.EqualError(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			lists := 0
			for _, route := range routes {
				if route.Operation != quarry.OperationList {
					assert.Zero(t, route.PageSize, "%s %s", route.Method, route.Path)
					continue
				}
				lists++
				assert.Equal(t, tt.want, route.PageSize, "%s %s", route.Method, route.Path)
			}
			assert.Equal(t, 3, lists)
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
