//go:build integration

package corpus

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"math"
	"os"
	"runtime/pprof"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

// The workload is the corpus's benchmark half: the catalog of
// workload_data.go, seeded once, and the requests a catalog API serves over
// it, each a case of workload_cases.go. On every engine a case's request
// runs through quarry's resources and must answer as the golden answer in
// quarry's testdata/workload.json records it, making no more allocations
// than the case's budget on that engine. On a SQL engine a hand-written
// statement must answer alike, and the plan of every statement quarry sends
// is read and held to the case's budget on that engine: the indexes it
// reads through, the tables it may read whole, whether it may sort, the
// rows it may read, and its estimates against the rows produced.
// RunWorkload judges every case; BenchWorkload judges each, then times
// quarry's request and the hand-written statements.

// wlCase is one request of the workload.
type wlCase struct {
	name string
	// quarry prepares the request on c and returns its run: parsing the
	// request and answering it through the resource, as a handler does.
	quarry func(t testing.TB, c wlCatalog) wlRun
	// hand prepares the hand-written statements on q's engine that answer
	// the request alike, for a SQL engine.
	hand func(t testing.TB, q wlSQL) wlRun
	// statements are the statements quarry sends for the request, by role
	// (page, count, facets, include, lock, owner), whose plans the budgets
	// judge.
	statements func(t testing.TB, c wlCatalog) map[string]quarry.Statement
	// budgets are each statement's budget, by engine and role. CockroachDB
	// takes PostgreSQL's unless it names its own, and a role without one
	// takes the zero budget.
	budgets map[Kind]map[string]wlBudget
	// allocs is the most allocations quarry's request may make a run, by
	// engine (wlAllocations), under the race detector too: work a request
	// does for each row it reads, rather than each row it answers, overruns
	// it many times. Every case names one for every engine, CockroachDB
	// taking PostgreSQL's unless it names its own.
	allocs map[Kind]float64
}

// allocating is c with its allocation budgets.
func (c wlCase) allocating(budgets map[Kind]float64) wlCase {
	c.allocs = budgets
	return c
}

// wlRun answers a request once.
type wlRun func(ctx context.Context) (wlAnswer, error)

// wlAnswer is what a request answers, in a form quarry's answer and the
// hand-written statements' share: a page's product ids and whether more
// follow, its total, its includes, a facet request's buckets, or an
// update's rows.
type wlAnswer struct {
	IDs      []int64                         `json:"ids,omitempty"`
	HasNext  bool                            `json:"has_next,omitempty"`
	Total    *int64                          `json:"total,omitempty"`
	Includes map[string][]string             `json:"includes,omitempty"`
	Facets   map[string][]filter.FacetBucket `json:"facets,omitempty"`
	Updated  []wlUpdated                     `json:"updated,omitempty"`
}

// canonical is a as the golden answers record it: JSON's, in which an
// empty list or map is none.
func (a wlAnswer) canonical(t testing.TB) wlAnswer {
	t.Helper()
	data, err := json.Marshal(a)
	require.NoError(t, err)
	var out wlAnswer
	require.NoError(t, json.Unmarshal(data, &out))
	return out
}

// wlUpdated is a row an update left, by the columns the workload's updates
// write.
type wlUpdated struct {
	ID     int64   `json:"id"`
	Status string  `json:"status"`
	Price  float64 `json:"price"`
}

// wlWorld is the seeded catalog on one engine.
type wlWorld struct {
	engine  Engine
	catalog wlCatalog
	db      *sql.DB
}

func openWorkload(t testing.TB, engine Engine) wlWorld {
	t.Helper()
	b := sqlBackendOf(engine)
	p, db := b.open(t)
	w := wlWorld{engine: engine, catalog: wlResources(t, p), db: db}
	wlSeed(t, b, db)
	quarrytest.Checked(t, p)
	return w
}

// RunWorkload judges every case of the workload on engine: its answer
// against the golden answer, and on a SQL engine the hand-written
// statements' answer and each statement's plan against its budget. With
// -update the golden answers are rewritten from quarry's.
func RunWorkload(t *testing.T, engine Engine) {
	w := openWorkload(t, engine)
	golden := wlGolden(t)
	answers := map[string]wlAnswer{}
	for _, c := range wlCases() {
		t.Run(c.name, func(t *testing.T) {
			answers[c.name] = w.judge(t, c, golden)
		})
	}
	if updating() && !t.Failed() {
		wlWriteGolden(t, answers)
	}
}

// BenchWorkload judges each case of the workload on engine as RunWorkload
// does, then times quarry's request (case/quarry) and, on a SQL engine, the
// hand-written statements (case/sql). Each timing runs under the pprof
// labels case and path, so a CPU profile of the run separates them
// (go tool pprof -tagfocus=path=quarry).
func BenchWorkload(b *testing.B, engine Engine) {
	w := openWorkload(b, engine)
	golden := wlGolden(b)
	for _, c := range wlCases() {
		w.judge(b, c, golden)
		runs := map[string]wlRun{"quarry": c.quarry(b, w.catalog)}
		if engine.Kind != Memory {
			runs["sql"] = c.hand(b, w.sql(b))
		}
		for _, path := range slices.Sorted(maps.Keys(runs)) {
			run := runs[path]
			b.Run(c.name+"/"+path, func(b *testing.B) {
				labels := pprof.Labels("case", c.name, "path", path)
				pprof.Do(b.Context(), labels, func(ctx context.Context) {
					b.ReportAllocs()
					for b.Loop() {
						_, err := run(ctx)
						if err != nil {
							b.Fatal(err)
						}
					}
				})
			})
		}
	}
}

// judge runs c on w: quarry's answer against the golden one, and on a SQL
// engine the hand-written statements' answer against quarry's and each
// statement's plans against its budget. It returns quarry's answer.
func (w wlWorld) judge(t testing.TB, c wlCase, golden map[string]wlAnswer) wlAnswer {
	t.Helper()
	run := c.quarry(t, w.catalog)
	got, err := run(t.Context())
	require.NoError(t, err, "%s: quarry", c.name)
	got = got.canonical(t)
	want, ok := golden[c.name]
	if !updating() {
		require.True(t, ok, "%s has no golden answer; record it with -update", c.name)
		assert.Equal(t, want, got, "%s: quarry's answer", c.name)
	}
	allocs := wlAllocations(t, run)
	t.Logf("%s: %.0f allocations a request on %s", c.name, allocs, w.engine.Kind)
	budget, ok := onEngine(c.allocs, w.engine.Kind)
	require.True(t, ok, "%s names no allocation budget on %s", c.name, w.engine.Kind)
	assert.LessOrEqual(t, allocs, budget, "%s: quarry's allocations a request on %s", c.name, w.engine.Kind)
	if w.engine.Kind == Memory {
		return got
	}
	hand, err := c.hand(t, w.sql(t))(t.Context())
	require.NoError(t, err, "%s: hand-written", c.name)
	assert.Equal(t, got, hand.canonical(t), "%s: the hand-written statements answer otherwise than quarry", c.name)

	x := newExplainer(t, w.engine, w.db)
	budgets, _ := onEngine(c.budgets, w.engine.Kind)
	statements := c.statements(t, w.catalog)
	for _, role := range slices.Sorted(maps.Keys(statements)) {
		st := statements[role]
		for kind, plan := range x.plans(t, st.SQL, st.Args) {
			x.keep(t, c.name, role, kind, plan)
			budgets[role].judge(t, c.name+" "+role+" ("+kind+" plan)", plan)
		}
	}
	return got
}

// wlAllocSamples is how many runs of a request its allocations are
// counted over, each after one to warm its caches.
const wlAllocSamples = 5

// wlAllocations is the fewest allocations a run of run makes in
// wlAllocSamples runs (testing.AllocsPerRun of one run each). The count is
// the whole process's, so a pool's health check or another goroutine's
// work in a run adds to it; such work only adds, and the fewest is the
// run's own.
func wlAllocations(t testing.TB, run wlRun) float64 {
	t.Helper()
	var err error
	fewest := math.Inf(1)
	for range wlAllocSamples {
		allocs := testing.AllocsPerRun(1, func() {
			if err == nil {
				_, err = run(t.Context())
			}
		})
		fewest = min(fewest, allocs)
	}
	require.NoError(t, err)
	return fewest
}

// wlGoldenName is the golden answers' file among quarry's testdata: every
// provider answers the workload alike.
const wlGoldenName = "workload.json"

func wlGolden(t testing.TB) map[string]wlAnswer {
	t.Helper()
	data, err := os.ReadFile(repositoryFixture(t, wlGoldenName))
	if updating() && errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	require.NoError(t, err, "missing golden answers; record them with -update")
	var golden map[string]wlAnswer
	require.NoError(t, json.Unmarshal(data, &golden))
	return golden
}

func wlWriteGolden(t testing.TB, answers map[string]wlAnswer) {
	t.Helper()
	data, err := json.MarshalIndent(answers, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(repositoryFixture(t, wlGoldenName), append(data, '\n'), 0o644))
}
