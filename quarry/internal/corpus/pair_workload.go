//go:build integration

package corpus

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/dbtest"
)

// The page's cap, rather than the largest owner's degree or the number
// of off-page pairs, bounds reads. Timing is diagnostic; KV rows are the gate.
func includeReadsWorkBudget(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		db := b.db(t)
		dbtest.Exec(t, db,
			`CREATE TABLE cap_targets (id TEXT PRIMARY KEY, label TEXT NOT NULL)`,
			`CREATE TABLE cap_pairs (owner_id TEXT NOT NULL, target_id TEXT NOT NULL REFERENCES cap_targets(id), PRIMARY KEY (owner_id, target_id))`,
			"CREATE INDEX cap_pairs_order ON cap_pairs(owner_id, "+b.codePointIndexed("target_id")+")",
			`INSERT INTO cap_targets SELECT 't' || lpad(i::TEXT, 4, '0'), 'label-t' || lpad(i::TEXT, 4, '0') FROM generate_series(0, 1999) AS s(i)`,
			`INSERT INTO cap_pairs SELECT 'big', id FROM cap_targets`,
			`INSERT INTO cap_pairs SELECT 'o' || lpad(i::TEXT, 5, '0'), 't' || lpad(j::TEXT, 4, '0')
			 FROM generate_series(1, 40000) AS o(i) CROSS JOIN generate_series(0, 4) AS k(j)`,
			`ANALYZE cap_targets`, `ANALYZE cap_pairs`)
		b = b.typed(t, db)
		field := pairField("cap_owners", manyToManyOf("cap_pairs", "cap_targets"))
		explainer := newExplainer(t, engine, db)
		explainer = explainer.forcingGeneric()
		for _, tc := range []struct {
			name string
			n    int
			big  bool
		}{
			{"ordinary-50", 50, false}, {"ordinary-200", 200, false},
			{"skewed-5", 5, true}, {"skewed-50", 50, true}, {"skewed-200", 200, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				owners := make([]core.Key, tc.n)
				want := filter.IncludeRows{IDs: make(map[string][]string, tc.n)}
				for i := range tc.n {
					owner := fmt.Sprintf("o%05d", i+1)
					if i == 0 && tc.big {
						owner = "big"
					}
					owners[i] = core.Key{owner}
					want.IDs[owner] = []string{"t0000", "t0001", "t0002"}
					want.Truncated = append(want.Truncated, owner)
				}
				capped := filter.WithMaxIncludePerRelation(3)
				include, err := filter.BuildIncludeQuery(field, b.dialect, owners, capped)
				require.NoError(t, err)
				assert.Equal(t, want, includeRows(t, db, include))
				expand, err := filter.BuildExpandQuery(field, b.dialect, owners,
					[]filter.ExpandColumn{{Name: "label", Term: `"cap_targets"."label"`}}, capped)
				require.NoError(t, err)
				expanded, values, err := expandedPairs(t, db, expand, 1)
				require.NoError(t, err)
				assert.Equal(t, want, expanded)
				expectedValues := make([][]string, 0, 3*tc.n)
				for range tc.n {
					expectedValues = append(expectedValues, []string{"label-t0000"}, []string{"label-t0001"}, []string{"label-t0002"})
				}
				assert.Equal(t, expectedValues, values)
				for _, stmt := range []struct {
					name, sql string
					args      []any
				}{
					{"include", include.SQL, include.Args}, {"expand", expand.SQL, expand.Args},
				} {
					for kind, plan := range explainer.plans(t, stmt.sql, stmt.args) {
						// One pair and its target lookup for each of cap+1.
						summary := plan.text
						if len(summary) > 4000 {
							summary = summary[:4000]
						}
						decoded, fetched := pairWorkReads(t, b.engine, plan)
						plan.read = decoded
						explainer.keep(t, tc.name, stmt.name, kind, plan)
						budget := float64(2 * tc.n * 4)
						assert.LessOrEqual(t, decoded, budget, "%s/%s decoded: %s (full plan: %s)", stmt.name, kind, summary, WorkloadPlansEnv)
						assert.LessOrEqual(t, fetched, budget, "%s/%s fetched: %s (full plan: %s)", stmt.name, kind, summary, WorkloadPlansEnv)
						for line := range strings.SplitSeq(plan.raw, "\n") {
							if strings.HasPrefix(line, "planning time:") || strings.HasPrefix(line, "execution time:") || strings.HasPrefix(line, "rows decoded from KV:") {
								t.Logf("%s/%s: %s", stmt.name, kind, line)
							}
						}
					}
				}
			})
		}
	})
}

// CheckPairWorkReads holds pairWorkReads to the KV read counts of
// CockroachDB plan headers it parses: an apply join's reads reported
// outside the node tree, a streamer fetching more KVs than it decodes, and
// counts with thousands separators. The corpus's TestPairWorkReads runs it.
func CheckPairWorkReads(t *testing.T) {
	for _, tt := range []struct {
		name, header     string
		decoded, fetched float64
	}{
		{"apply reads reported outside the node tree", "rows decoded from KV: 20 (888 B, 5 gRPC calls)", 20, 20},
		{"streamer fetch ahead", "rows decoded from KV: 20 (1.3 KiB, 2,020 KVs, 9 gRPC calls)", 20, 2020},
		{"large counters", "rows decoded from KV: 40,198,012 (1.7 GiB, 797 gRPC calls)", 40198012, 40198012},
		{"no rows", "rows decoded from KV: 0 (0 B, 0 gRPC calls)", 0, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			decoded, fetched := pairWorkReads(t, Cockroach, wlPlan{raw: tt.header})
			assert.InDelta(t, tt.decoded, decoded, 0)
			assert.InDelta(t, tt.fetched, fetched, 0)
		})
	}
}

// Apply joins report their inner reads in the header, outside the node
// tree. Streamer lookups can fetch more KVs than they decode into rows.
func pairWorkReads(t testing.TB, engine Kind, plan wlPlan) (float64, float64) {
	t.Helper()
	if engine != Cockroach {
		return plan.read, plan.read
	}
	header := ""
	for line := range strings.SplitSeq(plan.raw, "\n") {
		if strings.HasPrefix(line, "rows decoded from KV:") {
			header = line
			break
		}
	}
	require.NotEmpty(t, header, "the plan reports its KV reads")
	counts := strings.TrimPrefix(header, "rows decoded from KV:")
	fields := strings.Fields(counts)
	require.NotEmpty(t, fields)
	decodedText := strings.ReplaceAll(fields[0], ",", "")
	decoded, err := strconv.ParseFloat(decodedText, 64)
	require.NoError(t, err)
	prefix, _, hasKVs := strings.Cut(header, " KVs")
	if !hasKVs {
		return decoded, decoded
	}
	fields = strings.Fields(prefix)
	last := fields[len(fields)-1]
	fetchedText := strings.ReplaceAll(last, ",", "")
	fetched, err := strconv.ParseFloat(fetchedText, 64)
	require.NoError(t, err)
	fetched = max(fetched, decoded)
	return decoded, fetched
}
