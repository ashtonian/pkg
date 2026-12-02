//go:build unit || integration

package quarrytest

import (
	"context"
	"net/url"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/patch"
)

// BenchStageOwners binds bench_owners and bench_children on p, the
// owners' children a has-many of them, for BenchStages.
func BenchStageOwners(b *testing.B, p *quarry.Provider) *quarry.Resource[BenchOwner] {
	b.Helper()
	ownersDef := quarry.MustDefine[BenchOwner]("bench_owners")
	children := quarry.MustDefine[BenchChild]("bench_children")
	model := quarry.MustModel(quarry.Related(ownersDef, "children", quarry.HasMany(children, "owner_id", quarry.Indexed(), quarry.Expandable(), quarry.OnDelete(quarry.Orphan))))
	bound := BindModel(b, model, p)
	owners := quarry.Of(bound, ownersDef)
	return owners
}

// BenchStages benchmarks, on owners (BenchStageOwners) over tables holding
// ExpandBenchData, the requests whose stages a provider's observer sees: a
// list of a page of owners with its count and its children expanded, and
// an update of one owner's name in a transaction of its own. Run on a
// provider with and without an observer, it is the cost of observing them.
func BenchStages(b *testing.B, owners *quarry.Resource[BenchOwner]) {
	b.Helper()
	ctx := b.Context()
	req, err := owners.ParseList(url.Values{
		filter.ParamSort: {"id"}, filter.ParamPageSize: {strconv.Itoa(benchExpandPage)},
		filter.ParamIncludeTotal: {"exact"}, filter.ParamExpand: {"children"},
	})
	if err != nil {
		b.Fatal(err)
	}
	var renames [2]*patch.ParsedPatch
	for i := range renames {
		renames[i], err = owners.ParsePatch([]byte(`[{"op":"replace","path":"/name","value":"renamed ` + strconv.Itoa(i) + `"}]`))
		if err != nil {
			b.Fatal(err)
		}
	}
	b.Run("list", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_, err := owners.List(ctx, req, quarry.Scope{})
			if err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("update", func(b *testing.B) {
		b.ReportAllocs()
		i := 0
		for b.Loop() {
			_, err := owners.Update(ctx, renames[i%2], quarry.ByID("o00001"), quarry.Scope{})
			if err != nil {
				b.Fatal(err)
			}
			i++
		}
	})
}

// StageCounter is an observer that does the least one can: it counts the
// stages that end. BenchStages on a provider observed by one is the cost
// of reporting the stages, apart from what an observer does with them.
type StageCounter struct {
	ended atomic.Int64
}

func (c *StageCounter) StageStart(ctx context.Context, _ quarry.Stage) context.Context {
	return ctx
}

func (c *StageCounter) StageEnd(context.Context, quarry.Stage, quarry.StageEnd) {
	c.ended.Add(1)
}

// Ended is how many stages have ended.
func (c *StageCounter) Ended() int64 {
	ended := c.ended.Load()
	return ended
}
