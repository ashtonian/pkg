//go:build unit

package parse

import (
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/parse/core"
	"github.com/ashtonian/pkg/parse/filter"
)

type capOwner struct {
	ID string `json:"id" db:"id" parse:"filter,sort"`
}

type capItem struct {
	ID      string `json:"id"       db:"id"       parse:"filter,sort"`
	OwnerID string `json:"owner_id" db:"owner_id" parse:"filter"`
}

// A page an expansion reads holds to both caps at the extremes: page size
// 1, the largest page size, and fewer rows a page than owners. Each owner
// carries at most its relation's ExpandLimit, the page's owners together
// at most MaxExpandRows over every relation it expands, and a page that
// cannot carry one row an owner is refused on page_size.
func TestParseList_ExpandCapsHold(t *testing.T) {
	for _, tc := range []struct {
		name                                   string
		maxRows, maxPage, pageSize, expansions int
		// perOwner is the cap each owner gets, zero for a refused page.
		perOwner int
	}{
		{"page size 1", DefaultMaxExpandRows, 1000, 1, 1, DefaultExpandLimit},
		{"page size 1 over three relations", DefaultMaxExpandRows, 1000, 1, 3, DefaultExpandLimit},
		{"the default page over two relations", DefaultMaxExpandRows, 1000, 50, 2, 5},
		{"the largest page, past one row an owner", DefaultMaxExpandRows, 1000, 1000, 1, 0},
		{"the largest page at one row an owner", DefaultMaxExpandRows, 500, 500, 1, 1},
		{"the largest page at one row an owner of three relations", DefaultMaxExpandRows, 166, 166, 3, 1},
		{"the largest page clamping a larger request", DefaultMaxExpandRows, 250, 4000, 1, 2},
		{"fewer rows than owners", 10, 1000, 50, 1, 0},
		{"as many rows as owners", 10, 1000, 10, 1, 1},
		{"page size 1 under fewer rows than the limit", 3, 1000, 1, 1, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := compiling(filter.PostgresDialect{})
			owners := MustResource[capOwner](p, "cap_owners", PageSize(1, tc.maxPage), MaxExpandRows(tc.maxRows))
			items := MustResource[capItem](p, "cap_items")
			names := []string{"a", "b", "c"}[:tc.expansions]
			for _, name := range names {
				owners.MustRelate(name, HasMany(items, "owner_id", Expandable()))
			}
			req, err := owners.ParseList(url.Values{
				filter.ParamExpand:   {strings.Join(names, ",")},
				filter.ParamPageSize: {strconv.Itoa(tc.pageSize)},
			})
			if tc.perOwner == 0 {
				var pe *core.ParseError
				require.ErrorAs(t, err, &pe)
				assert.Equal(t, filter.ECodeInvalidListParam.String(), pe.Code)
				assert.Equal(t, filter.ParamPageSize, pe.Details[core.DetailParameter])
				return
			}
			require.NoError(t, err)
			require.Len(t, req.expand, tc.expansions)
			for _, e := range req.expand {
				assert.Equal(t, tc.perOwner, e.perOwner, e.name)
				assert.LessOrEqual(t, e.perOwner, DefaultExpandLimit, "the relation's limit")
				assert.LessOrEqual(t, req.pageSize*e.perOwner*tc.expansions, tc.maxRows, "the page's rows")
			}
		})
	}
}
