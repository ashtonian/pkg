//go:build unit

package quarry_test

import (
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
)

// Each expression the client can encode from the grammar corpus takes both
// paths. The wire fixtures are independently checked against the corpus ASTs.
func TestQueryConformance(t *testing.T) {
	res := confResources(t).entities
	wire := readClientRequests(t).Filters
	conditions := client.ConformanceFilters[confEntity]()
	require.Len(t, conditions, len(wire))
	for name, cond := range conditions {
		t.Run(name, func(t *testing.T) {
			raw, ok := wire[name]
			require.True(t, ok)
			values := url.Values{}
			if !cond.IsZero() {
				values.Set("filter", string(raw))
			}
			want, wireErr := res.ParseList(values)
			q := res.Query().Where(cond)
			got, err := q.Request()
			if wireErr != nil {
				require.EqualError(t, err, wireErr.Error())
				return
			}
			require.NoError(t, err)
			require.Equal(t, want, got)
		})
	}
}

func TestQueryParserLimits(t *testing.T) {
	name := client.NewText[confEntity]("name")
	for _, tt := range []struct {
		name   string
		config core.Option
		cond   client.Cond[confEntity]
		code   core.Code
	}{
		{"filter budget", core.WithMaxCost(1), name.Like("%needle%"), filter.ECodeQueryTooExpensive},
		{"condition bound", core.WithMaxConditions(1), client.And(name.Eq("abc"), name.Eq("def")), filter.ECodeMaxConditions},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r, err := quarry.New[confEntity](onSQLite, confEntities, quarry.ParserOptions(tt.config))
			require.NoError(t, err)
			q := r.Query().Where(tt.cond)
			_, err = q.Request()
			var parsed *core.Error
			require.ErrorAs(t, err, &parsed)
			require.Equal(t, tt.code.String(), parsed.Code)
			params := client.ListParams[confEntity]{Filter: tt.cond}
			values, err := params.Values()
			require.NoError(t, err)
			_, wireErr := r.ParseList(values)
			require.ErrorAs(t, wireErr, &parsed)
			require.Equal(t, tt.code.String(), parsed.Code)
		})
	}
}
