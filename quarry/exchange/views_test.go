//go:build unit

package exchange

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/providertest"
)

type viewItem struct {
	ID     string         `json:"id"     db:"id"     quarry:"filter,sort"`
	Labels map[string]any `json:"labels" db:"labels" quarry:"filter,patch"`
}

type viewKey struct{}

var errUnknownTenant = errors.New("unknown tenant")

// A request is parsed and run with the view of the resource the view
// function picks for its context: a path only the view declares filters
// its list, reaching the database, and is E2071 in another view. The
// function's parse error is answered as its problem; its other errors, and
// a resource that is no view of the routes', are the application's.
func TestWithViews_ServesTheRequestsView(t *testing.T) {
	items, err := quarry.New[viewItem](onSQLite, "items")
	require.NoError(t, err)
	env, err := items.WithPaths(filter.PathDecl{Path: "labels.env", Type: core.FieldTypeString})
	require.NoError(t, err)
	others, err := quarry.New[viewItem](onSQLite, "others")
	require.NoError(t, err)
	view := func(ctx context.Context) (*quarry.Resource[viewItem], error) {
		picked := ctx.Value(viewKey{})
		switch picked {
		case "env":
			return env, nil
		case "unknown":
			refused := core.NewError(quarry.ECodeSchemaNotFound, "no such tenant")
			return nil, refused
		case "failing":
			return nil, errUnknownTenant
		case "other":
			return others, nil
		}
		return items, nil
	}
	routes, err := Routes(items, unscoped, WithViews(view))
	require.NoError(t, err)
	list := routes[0]
	require.Equal(t, "GET", list.Method)
	require.Empty(t, list.Path)
	serve := func(inView string) (Response, error) {
		ctx := context.WithValue(t.Context(), viewKey{}, inView)
		req := Request{Method: "GET", Query: map[string][]string{"labels.env": {"prod"}}}
		res, served := list.Serve(ctx, req)
		return res, served
	}
	code := func(res Response) client.Code {
		problem, ok := res.Body.(client.Error)
		require.True(t, ok, "a problem answer: %#v", res.Body)
		return problem.Code
	}

	_, err = serve("env")
	require.ErrorIs(t, err, providertest.ErrNoDatabase, "the view's path parses, and the list reaches the database")

	res, err := serve("")
	require.NoError(t, err)
	assert.Equal(t, 422, res.Status)
	assert.Equal(t, filter.ECodeUnknownField.String(), string(code(res)), "the resource itself declares no labels.env")

	res, err = serve("unknown")
	require.NoError(t, err)
	assert.Equal(t, 404, res.Status)
	assert.Equal(t, quarry.ECodeSchemaNotFound.String(), string(code(res)))

	_, err = serve("failing")
	require.ErrorIs(t, err, errUnknownTenant)

	_, err = serve("other")
	assert.ErrorContains(t, err, "neither items nor a view of it")
}

func TestWithViews_RefusesAFunctionOfAnotherType(t *testing.T) {
	items, err := quarry.New[viewItem](onSQLite, "items")
	require.NoError(t, err)
	tags := func(context.Context) (*quarry.Resource[codeTag], error) { return nil, nil }
	_, err = Routes(items, unscoped, WithViews(tags))
	require.ErrorContains(t, err, "picks views of another type")
	var none ViewFunc[viewItem]
	_, err = Routes(items, unscoped, WithViews(none))
	assert.Error(t, err)
}
