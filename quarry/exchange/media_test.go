//go:build unit

package exchange

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/client"
)

// A body in a media type its route does not read is 415 on every route
// that reads one, with the one code and the types the route reads: in the
// body's details.accept, as Accept (RFC 9110 §15.5.16), and as
// Accept-Patch on a PATCH (RFC 5789 §2.2) or Accept-Post on a POST.
func TestRoutes_RefuseABodyInAnotherMediaType(t *testing.T) {
	routes, err := Routes(codeItems(t), unscoped)
	require.NoError(t, err)
	json := []string{"application/json"}
	patches := []string{"application/merge-patch+json", "application/json-patch+json", "application/json"}
	tests := []struct {
		name, method, path string
		params             []string
		query              string
		body               string
		accept             []string
		field              string
	}{
		{name: "query", method: "QUERY", body: `{}`, accept: json, field: "Accept-Query"},
		{name: "list query", method: "POST", path: "query", body: `{}`, accept: json, field: "Accept-Post"},
		{name: "create", method: "POST", path: "", body: `{"id":1,"name":"a"}`, accept: json, field: "Accept-Post"},
		{name: "replace", method: "PUT", path: "{id}", params: []string{"1"}, body: `{"id":1,"name":"a"}`, accept: json},
		{name: "update one", method: "PATCH", path: "{id}", params: []string{"1"}, body: `{"name":"a"}`, accept: patches, field: "Accept-Patch"},
		{name: "update many", method: "PATCH", path: "", query: "id[]=1", body: `{"name":"a"}`, accept: patches, field: "Accept-Patch"},
	}
	for _, tt := range tests {
		for _, media := range []string{"text/plain", "application/xml; charset=utf-8", "", "not a media type"} {
			t.Run(tt.name+"/"+media, func(t *testing.T) {
				query, err := ParseQuery(tt.query)
				require.NoError(t, err)
				req := Request{Params: tt.params, Query: query, Media: media, Body: strings.NewReader(tt.body)}
				res := served(t, routes, tt.method, tt.path, req)

				assert.Equal(t, 415, res.Status)
				body, ok := res.Body.(client.Error)
				require.True(t, ok, "%T is no problem", res.Body)
				assert.Equal(t, client.Code("E2123"), body.Code, body.Message)
				assert.Equal(t, tt.accept, body.Details["accept"])
				fields := make(map[string][]string)
				for name, value := range res.Header.All() {
					fields[name] = append(fields[name], value)
				}
				listed := strings.Join(tt.accept, ", ")
				assert.Equal(t, []string{listed}, fields["Accept"])
				for _, field := range []string{"Accept-Patch", "Accept-Post", "Accept-Query"} {
					if field == tt.field {
						assert.Equal(t, []string{listed}, fields[field])
						continue
					}
					assert.Empty(t, fields[field])
				}
			})
		}
	}
}
