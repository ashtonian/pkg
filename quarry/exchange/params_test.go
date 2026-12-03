//go:build unit

package exchange

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/core"
)

type paramItem struct {
	ID        string     `json:"id"   db:"id"   quarry:"filter,sort"`
	Name      string     `json:"name" db:"name" quarry:"filter,patch"`
	DeletedAt *time.Time `json:"-"    db:"deleted_at"`
}

// A write reads no query parameter but a batch's id[] and a create's
// on_conflict and resolution, so each refuses any other with E2067 before
// it reads its body or reaches the database: a filter meant to narrow it
// would otherwise be ignored.
func TestRoutes_AWriteRefusesAParameterItDoesNotRead(t *testing.T) {
	items, err := quarry.New[paramItem](onSQLite, "param_items", quarry.DeletedColumn("deleted_at"))
	require.NoError(t, err)
	routes, err := Routes(items, unscoped)
	require.NoError(t, err)
	narrowing := url.Values{"filter": {`{"name":"a"}`}}
	for _, tt := range []struct {
		method, path string
		params       []string
		body         string
		refusal      string
	}{
		{http.MethodPost, "", nil, `{"id":"i1","name":"a"}`, `POST {collection} reads no "filter" parameter, only on_conflict and resolution`},
		{http.MethodPut, "{id}", []string{"i1"}, `{"name":"a"}`, `PUT {item} reads no "filter" parameter`},
		{http.MethodPatch, "{id}", []string{"i1"}, `{"name":"a"}`, `PATCH {item} reads no "filter" parameter`},
		{http.MethodPatch, "", nil, `{"name":"a"}`, `PATCH {collection} reads no "filter" parameter, only id[]`},
		{http.MethodDelete, "{id}", []string{"i1"}, "", `DELETE {item} reads no "filter" parameter`},
		{http.MethodDelete, "", nil, "", `DELETE {collection} reads no "filter" parameter, only id[]`},
		{http.MethodPost, "{id}/restore", []string{"i1"}, "", `POST {item} reads no "filter" parameter`},
	} {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			route := routeOf(t, routes, tt.method, tt.path)
			req := Request{Method: tt.method, Params: tt.params, Query: narrowing, Media: "application/json", Body: strings.NewReader(tt.body)}
			res, err := route.Serve(t.Context(), req)
			require.NoError(t, err)
			problem, ok := res.Body.(client.Error)
			require.True(t, ok, "%#v", res.Body)
			assert.Equal(t, http.StatusUnprocessableEntity, res.Status)
			assert.Equal(t, client.CodeInvalidListParam, problem.Code)
			assert.Equal(t, tt.refusal, problem.Message)
			assert.Equal(t, "filter", problem.Details[core.DetailParameter])
		})
	}
}

// routeOf is the route of routes that serves method at path.
func routeOf(t *testing.T, routes []Route, method, path string) Route {
	t.Helper()
	for _, route := range routes {
		if route.Method == method && route.Path == path {
			return route
		}
	}
	require.Failf(t, "no route", "%s %q", method, path)
	return Route{}
}
