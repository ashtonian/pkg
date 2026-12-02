//go:build integration

package corpus

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// WorkloadPlansEnv names a directory the workload writes every plan it
// reads to, one file per engine, case and statement, as each engine prints
// it; unset, plans are read and judged but not kept.
const WorkloadPlansEnv = "QUARRY_WORKLOAD_PLANS"

// wlPlan is what one statement's plan does, in the terms a budget judges:
// the tables and indexes it reads, whether it sorts, and on an engine that
// reports them, the rows it reads and how far its estimates stray.
type wlPlan struct {
	// raw is the plan as the engine printed it, and text a summary of it
	// to read in a failure: on SQLite and CockroachDB the plan itself, on
	// PostgreSQL a line a node of its JSON.
	raw, text string
	// generic is whether the plan is the plan cache's generic plan, whose
	// estimates rest on no argument's value and are not judged.
	generic bool
	scans   []wlScan
	// sorts are the plan's sort nodes, as the engine names them.
	sorts []string
	// read is the rows the plan read from its tables but one read of each
	// lookup table (wlLookupTables); -1 where the engine does not report it
	// (SQLite). lookups is the part of read that reads lookup tables.
	read, lookups float64
	// estimates are the nodes whose estimated rows the engine reports
	// beside the rows they produced, but for those a limit above may stop
	// early.
	estimates []wlEstimate
}

// wlScan is one read of a table, under the alias the statement names it
// by: through index, or whole when full. A lookup by an index's key (a
// join probing it) is no full read. A read is repeated where the plan runs
// it again for each row of a loop around it.
type wlScan struct {
	table    string
	alias    string
	index    string
	full     bool
	repeated bool
}

// wlEstimate is a plan node's estimated and actual rows.
type wlEstimate struct {
	node              string
	estimated, actual float64
}

// wlEstimateFactor is how far a node's estimated rows may stray from the
// rows it produced, either way, before the planner's choices rest on a
// guess; counts below wlEstimateFloor compare as the floor.
const (
	wlEstimateFactor = 10
	wlEstimateFloor  = 10
)

// wlBudget is what one statement's plan may do on one engine. The zero
// budget reads every table through an index, never sorts, and has no
// bound on the rows it reads.
type wlBudget struct {
	// indexes are the indexes the plan must read through.
	indexes []string
	// full are the tables (or the aliases a statement reads them under) the
	// plan may read whole, each with why. Each of the catalog's lookup
	// tables (wlLookupTables) may be read whole once.
	full map[string]string
	// sorted is why the plan may sort; empty, an index order serves it.
	sorted string
	// rows is the most rows the plan may read (wlPlan.read), on an engine
	// that reports them; zero bounds nothing.
	rows float64
	// estimates is why the plan's estimates may stray past
	// wlEstimateFactor; empty, they may not.
	estimates string
}

// wlLookupTables are the catalog's tables of what its products refer to,
// their suppliers and tags, whose size is the catalog's, not the page's: a
// plan may read each whole once, at a cost that does not grow with what
// the request reads, and that read is neither a full read a budget names
// nor rows it counts. A second read of one, as a read for each row of a
// loop, costs the table's size again for each row, and counts.
func wlLookupTables() []string {
	tables := []string{"wl_suppliers", "wl_tags"}
	return tables
}

// wlLookupTable reports whether table is a lookup table.
func wlLookupTable(table string) bool {
	contains := slices.Contains(wlLookupTables(), table)
	return contains
}

// judge checks plan against the budget: every index named is read, no
// table but those allowed and one read of each lookup table is read whole,
// no sort unless allowed, at most rows read, every estimate of a plan not
// generic within the factor.
func (bud wlBudget) judge(t testing.TB, label string, plan wlPlan) {
	t.Helper()
	used := map[string]bool{}
	// once are the lookup tables a read has read whole, the one whole read
	// of each the budget need not name.
	once := map[string]bool{}
	for _, s := range plan.scans {
		used[s.index] = true
		if !s.full {
			continue
		}
		first := wlLookupTable(s.table) && !s.repeated && !once[s.table]
		if first {
			once[s.table] = true
			continue
		}
		_, byTable := bud.full[s.table]
		_, byAlias := bud.full[s.alias]
		assert.True(t, byTable || byAlias, "%s: reads %s whole\n%s", label, s.table, plan.text)
	}
	for _, index := range bud.indexes {
		assert.True(t, used[index], "%s: reads no row through %s\n%s", label, index, plan.text)
	}
	if bud.sorted == "" {
		assert.Empty(t, plan.sorts, "%s: sorts its rows\n%s", label, plan.text)
	}
	if bud.rows > 0 && plan.read >= 0 {
		assert.LessOrEqual(t, plan.read, bud.rows, "%s: reads more rows than its budget\n%s", label, plan.text)
	}
	if bud.estimates != "" || plan.generic {
		return
	}
	for _, e := range plan.estimates {
		est, act := max(e.estimated, wlEstimateFloor), max(e.actual, wlEstimateFloor)
		assert.LessOrEqual(t, max(est/act, act/est), float64(wlEstimateFactor),
			"%s: %s estimated %.0f rows, produced %.0f\n%s", label, e.node, e.estimated, e.actual, plan.text)
	}
}

// wlExplainer reads the plans of one engine's statements.
type wlExplainer struct {
	engine Engine
	db     *sql.DB
	// forceGeneric reads the plan cache's plan under plan_cache_mode
	// force_generic_plan, so it is the generic plan whatever auto would
	// choose.
	forceGeneric bool
}

// forcingGeneric is x reading the generic plan of every statement beside
// its custom plan (forceGeneric).
func (x wlExplainer) forcingGeneric() wlExplainer {
	x.forceGeneric = true
	return x
}

func newExplainer(t testing.TB, engine Engine, db *sql.DB) wlExplainer {
	t.Helper()
	if engine.Kind == Postgres || engine.Kind == Cockroach {
		require.NotNil(t, engine.SimpleQuery, "the %s engine reads plans through SimpleQuery", engine.Kind)
	}
	x := wlExplainer{engine: engine, db: db}
	return x
}

// wlCacheWarmups is how many times a statement runs prepared before its
// plan is read from the plan cache. PostgreSQL, and CockroachDB under its
// default plan_cache_mode (auto), plan a prepared statement's first five
// runs for their arguments, then weigh one generic plan against them and
// may run it from then on, as on a pgx connection, which prepares and
// caches each statement it sends.
const wlCacheWarmups = 5

// plans are query's plans as it runs with args. On PostgreSQL and
// CockroachDB they are two, each executed: "custom", planned for args as a
// statement's first runs are, and the plan the plan cache runs once the
// statement has run prepared wlCacheWarmups times, "cached" or, when it is
// generic, "cached-generic". On SQLite, which plans each statement as it
// is prepared, the query plan.
func (x wlExplainer) plans(t testing.TB, query string, args []any) map[string]wlPlan {
	t.Helper()
	ctx := t.Context()
	if x.engine.Kind == SQLite {
		steps := sqlitePlanNodes(t, x.db, query, args)
		aliases := sqlTableAliases(t, query)
		plan := sqlitePlan(t, steps, aliases)
		plans := map[string]wlPlan{"plan": plan}
		return plans
	}
	require.Contains(t, []Kind{Postgres, Cockroach}, x.engine.Kind, "the %s engine has no plans", x.engine.Kind)

	conn, err := x.db.Conn(ctx)
	require.NoError(t, err)
	defer func() { require.NoError(t, conn.Close()) }()
	simple := func(statement string, args []any) []string {
		t.Helper()
		lines, err := x.engine.SimpleQuery(ctx, conn, statement, args)
		require.NoError(t, err, statement)
		return lines
	}
	explain, read := "EXPLAIN (ANALYZE, BUFFERS OFF, FORMAT JSON) ", func(lines []string, generic bool) wlPlan {
		plan := postgresPlan(t, strings.Join(lines, "\n"), generic)
		return plan
	}
	if x.engine.Kind == Cockroach {
		explain, read = "EXPLAIN ANALYZE ", func(lines []string, generic bool) wlPlan {
			plan := cockroachPlan(t, lines, generic)
			return plan
		}
	}

	out := map[string]wlPlan{}
	if x.engine.Kind == Postgres {
		rows, err := conn.QueryContext(ctx, explain+query, args...)
		require.NoError(t, err, query)
		out["custom"] = read(wlFirstColumn(t, rows), false)
	} else {
		out["custom"] = read(simple(explain+query, args), false)
	}

	if x.forceGeneric {
		simple("SET plan_cache_mode = force_generic_plan", nil)
		// The connection returns to the pool after the read.
		defer simple("RESET plan_cache_mode", nil)
	}
	simple("PREPARE wl_plan AS "+query, nil)
	defer simple("DEALLOCATE wl_plan", nil)
	// Each argument is written as a literal of the type the statement's
	// parameter takes, which CockroachDB's EXECUTE does not infer.
	// CockroachDB fails to unnest parameter_types, so it is read as text.
	declared := simple("SELECT parameter_types::text FROM pg_prepared_statements WHERE name = 'wl_plan'", nil)
	require.Len(t, declared, 1, query)
	types := wlTextArray(declared[0])
	require.Len(t, types, len(args), "%s: %s", query, declared[0])
	phs := make([]string, len(args))
	for i, typ := range types {
		phs[i] = "$" + strconv.Itoa(i+1) + "::" + typ
	}
	execute := "EXECUTE wl_plan"
	if len(args) > 0 {
		execute += "(" + strings.Join(phs, ", ") + ")"
	}
	for range wlCacheWarmups {
		simple(execute, args)
	}
	lines := simple(explain+execute, args)
	// CockroachDB's plan says its type; PostgreSQL counts the generic plans
	// a prepared statement ran.
	generic := slices.ContainsFunc(lines, func(line string) bool {
		hasPrefix := strings.HasPrefix(line, "plan type: generic")
		return hasPrefix
	})
	if x.engine.Kind == Postgres {
		counts := simple("SELECT generic_plans FROM pg_prepared_statements WHERE name = 'wl_plan'", nil)
		require.Len(t, counts, 1)
		generic = counts[0] != "0"
	}
	if generic {
		out["cached-generic"] = read(lines, true)
	} else {
		out["cached"] = read(lines, false)
	}
	return out
}

// wlTextArray is the elements of a one-dimensional text array as
// PostgreSQL writes it, `{bigint,"timestamp with time zone"}`, whose
// elements here are type names: none holds a quote or a backslash.
func wlTextArray(text string) []string {
	inner := strings.TrimSuffix(strings.TrimPrefix(text, "{"), "}")
	if inner == "" {
		return nil
	}
	var out []string
	var element strings.Builder
	quoted := false
	for _, r := range inner {
		switch {
		case r == '"':
			quoted = !quoted
		case r == ',' && !quoted:
			out = append(out, element.String())
			element.Reset()
		default:
			element.WriteRune(r)
		}
	}
	out = append(out, element.String())
	return out
}

func wlFirstColumn(t testing.TB, rows *sql.Rows) []string {
	t.Helper()
	defer func() { require.NoError(t, rows.Close()) }()
	var lines []string
	for rows.Next() {
		var line string
		require.NoError(t, rows.Scan(&line))
		lines = append(lines, line)
	}
	require.NoError(t, rows.Err())
	return lines
}

// keep writes plan to the WorkloadPlansEnv directory, when it is set, as
// <engine>/<case>.<statement>.<kind>.txt: the rows it read and those of
// lookup tables among them (-1 where the engine does not say), its
// summary, then the plan as the engine printed it.
func (x wlExplainer) keep(t testing.TB, name, statement, kind string, plan wlPlan) {
	t.Helper()
	dir := os.Getenv(WorkloadPlansEnv)
	if dir == "" {
		return
	}
	dir = filepath.Join(dir, string(x.engine.Kind))
	require.NoError(t, os.MkdirAll(dir, 0o755))
	body := fmt.Sprintf("rows read: %.0f, of lookup tables: %.0f, sorts: %d, generic: %t\n\n", plan.read, plan.lookups, len(plan.sorts), plan.generic) + plan.text + "\n"
	if plan.raw != plan.text {
		body += "\n" + plan.raw + "\n"
	}
	file := strings.ReplaceAll(name, "/", "-") + "." + statement + "." + kind + ".txt"
	require.NoError(t, os.WriteFile(filepath.Join(dir, file), []byte(body), 0o644))
}

// sqlitePlan reads EXPLAIN QUERY PLAN's steps: SEARCH is a read bounded by
// an index's leading columns, SCAN a read of a whole table or index, and
// USE TEMP B-TREE a sort. A SCAN of a co-routine or a materialized view (a
// CTE or subquery the plan builds first) or of a virtual table reads no
// table. A read names the alias the statement gives its table, which
// aliases (sqlTableAliases) resolves. SQLite joins by nested loops, the
// reads under one step its loops from the outermost in, so a read after
// another under the same step, or under a correlated subquery, which runs
// for each row of the query around it, is repeated. A SCAN or SEARCH the
// patterns do not read fails the test rather than go unjudged.
func sqlitePlan(t testing.TB, steps []sqlitePlanNode, aliases map[string]string) wlPlan {
	t.Helper()
	search := regexp.MustCompile(`^SEARCH (\S+)(?: EXISTS)? USING (?:COVERING INDEX (\S+)|INDEX (\S+)|(INTEGER PRIMARY KEY))`)
	scan := regexp.MustCompile(`^SCAN (\S+)(?: USING (?:COVERING )?INDEX (\S+))?$`)
	virtual := regexp.MustCompile(`^SCAN \S+(?: EXISTS)? VIRTUAL TABLE`)
	built := regexp.MustCompile(`^(?:CO-ROUTINE|MATERIALIZE) (\S+)`)
	byID := map[int64]sqlitePlanNode{}
	derived := map[string]bool{}
	for _, s := range steps {
		byID[s.id] = s
		m := built.FindStringSubmatch(s.detail)
		if m != nil {
			derived[m[1]] = true
		}
	}
	correlated := func(s sqlitePlanNode) bool {
		parent, ok := byID[s.parent]
		for ok {
			if strings.HasPrefix(parent.detail, "CORRELATED ") {
				return true
			}
			parent, ok = byID[parent.parent]
		}
		return false
	}
	tableOf := func(alias string) string {
		table, ok := aliases[alias]
		if ok {
			return table
		}
		return alias
	}

	text := planText(steps)
	plan := wlPlan{raw: text, text: text, read: -1, lookups: -1}
	// looped are the steps a read has been found under: a later read there
	// is a loop inside it.
	looped := map[int64]bool{}
	for _, s := range steps {
		d := s.detail
		if strings.HasPrefix(d, "USE TEMP B-TREE") {
			plan.sorts = append(plan.sorts, d)
			continue
		}
		if !strings.HasPrefix(d, "SCAN ") && !strings.HasPrefix(d, "SEARCH ") {
			continue
		}
		repeated := looped[s.parent] || correlated(s)
		looped[s.parent] = true
		m := search.FindStringSubmatch(d)
		if m != nil {
			read := wlScan{table: tableOf(m[1]), alias: m[1], index: m[2] + m[3] + m[4], repeated: repeated}
			plan.scans = append(plan.scans, read)
			continue
		}
		m = scan.FindStringSubmatch(d)
		if m != nil && derived[m[1]] {
			continue
		}
		if m != nil {
			read := wlScan{table: tableOf(m[1]), alias: m[1], index: m[2], full: true, repeated: repeated}
			plan.scans = append(plan.scans, read)
			continue
		}
		require.True(t, virtual.MatchString(d), "a plan step the workload does not read: %s\n%s", d, text)
	}
	return plan
}

// sqlTableAliases are the aliases query gives its tables, each with the
// table it names: after FROM, JOIN or a FROM list's comma, a table's name,
// then AS and an alias or an alias alone. A subquery's or a table
// function's alias names no table. An alias naming two tables fails the
// test: a read under it would name either.
func sqlTableAliases(t testing.TB, query string) map[string]string {
	t.Helper()
	tokens := regexp.MustCompile(`"(?:[^"]|"")*"|'(?:[^']|'')*'|\w+|\S`).FindAllString(query, -1)
	at := func(i int) string {
		if i < len(tokens) {
			token := tokens[i]
			return token
		}
		return ""
	}
	aliases := map[string]string{}
	for i, token := range tokens {
		keyword := strings.ToUpper(token)
		if keyword != "FROM" && keyword != "JOIN" {
			continue
		}
		next := i + 1
		for {
			table, isTable := sqlName(at(next))
			matched := !isTable || at(next+1) == "("
			if matched {
				break
			}
			next++
			s := at(next)
			if strings.EqualFold(s, "AS") {
				next++
			}
			alias, isAlias := sqlName(at(next))
			if isAlias {
				named, seen := aliases[alias]
				require.False(t, seen && named != table, "alias %s names %s and %s: %s", alias, named, table, query)
				aliases[alias] = table
				next++
			}
			s = at(next)
			if s != "," {
				break
			}
			next++
		}
	}
	return aliases
}

// sqlName is the name token spells, unquoted, and whether it spells one: a
// quoted identifier, or a bare word that is no keyword a table's name or
// alias can be followed by.
func sqlName(token string) (string, bool) {
	if strings.HasPrefix(token, `"`) {
		name := strings.ReplaceAll(strings.Trim(token, `"`), `""`, `"`)
		return name, true
	}
	word := regexp.MustCompile(`^[A-Za-z_]\w*$`).MatchString(token)
	if !word {
		return "", false
	}
	follows := []string{"WHERE", "ON", "USING", "JOIN", "LEFT", "RIGHT", "INNER", "CROSS", "FULL", "OUTER", "NATURAL",
		"GROUP", "ORDER", "LIMIT", "OFFSET", "UNION", "EXCEPT", "INTERSECT", "WINDOW", "HAVING", "INDEXED", "NOT", "RETURNING", "SET", "SELECT", "VALUES", "AS"}
	keyword := slices.Contains(follows, strings.ToUpper(token))
	if keyword {
		return "", false
	}
	return token, true
}

// pgNode is a node of PostgreSQL's EXPLAIN (ANALYZE, FORMAT JSON).
type pgNode struct {
	NodeType       string   `json:"Node Type"`
	Strategy       string   `json:"Strategy"`
	Relation       string   `json:"Relation Name"`
	Alias          string   `json:"Alias"`
	Index          string   `json:"Index Name"`
	PlanRows       float64  `json:"Plan Rows"`
	ActualRows     float64  `json:"Actual Rows"`
	ActualLoops    float64  `json:"Actual Loops"`
	RemovedFilter  float64  `json:"Rows Removed by Filter"`
	RemovedRecheck float64  `json:"Rows Removed by Index Recheck"`
	IndexCond      string   `json:"Index Cond"`
	RecheckCond    string   `json:"Recheck Cond"`
	Filter         string   `json:"Filter"`
	SortKey        []string `json:"Sort Key"`
	Plans          []pgNode `json:"Plans"`
}

// blocking reports whether n reads every row of its input before it
// returns one (a sort, a hash, a hashed or plain aggregate): a limit above
// it then stops it, but not its inputs.
func (n pgNode) blocking() bool {
	switch n.NodeType {
	case "Sort", "Hash":
		return true
	case "Aggregate":
		blocking := n.Strategy != "Sorted"
		return blocking
	}
	return false
}

// postgresPlan reads PostgreSQL's EXPLAIN (ANALYZE, FORMAT JSON): a Seq
// Scan reads its table whole, an index scan reads through its index, a
// Bitmap Heap Scan through the Bitmap Index Scan below it; a Sort or
// Incremental Sort sorts. A node runs once for each of its loops, and a
// read of more than one loop is repeated. The rows its table scans
// produced and filtered out, in every loop, are what it read, but the
// largest loop of a read of each lookup table. Each node a limit cannot
// stop early compares its estimate with its rows, per loop as PostgreSQL
// reports both.
func postgresPlan(t testing.TB, doc string, generic bool) wlPlan {
	t.Helper()
	var top []struct {
		Plan pgNode `json:"Plan"`
	}
	require.NoError(t, json.Unmarshal([]byte(doc), &top), doc)
	require.Len(t, top, 1, doc)
	plan := wlPlan{raw: doc, generic: generic}
	// once is each lookup table's largest loop, the one read of it that
	// goes uncounted.
	once := map[string]float64{}
	var text strings.Builder
	var walk func(n pgNode, depth int, limited bool)
	walk = func(n pgNode, depth int, limited bool) {
		fmt.Fprintf(&text, "%s%s", strings.Repeat("  ", depth), n.NodeType)
		if n.Relation != "" {
			fmt.Fprintf(&text, " on %s %s", n.Relation, n.Alias)
		}
		if n.Index != "" {
			fmt.Fprintf(&text, " using %s", n.Index)
		}
		fmt.Fprintf(&text, " (estimated %.0f, actual %.0f x %.0f, filtered %.0f)", n.PlanRows, n.ActualRows, n.ActualLoops, n.RemovedFilter+n.RemovedRecheck)
		for _, detail := range []string{n.IndexCond, n.RecheckCond, n.Filter, strings.Join(n.SortKey, ", ")} {
			if detail != "" {
				fmt.Fprintf(&text, " [%s]", detail)
			}
		}
		text.WriteString("\n")

		repeated := n.ActualLoops > 1
		switch n.NodeType {
		case "Seq Scan":
			plan.scans = append(plan.scans, wlScan{table: n.Relation, alias: n.Alias, full: true, repeated: repeated})
		case "Index Scan", "Index Only Scan":
			plan.scans = append(plan.scans, wlScan{table: n.Relation, alias: n.Alias, index: n.Index, repeated: repeated})
		case "Bitmap Index Scan":
			plan.scans = append(plan.scans, wlScan{index: n.Index, repeated: repeated})
		case "Sort", "Incremental Sort":
			plan.sorts = append(plan.sorts, n.NodeType)
		}
		switch n.NodeType {
		case "Seq Scan", "Index Scan", "Index Only Scan", "Bitmap Heap Scan":
			loop := n.ActualRows + n.RemovedFilter + n.RemovedRecheck
			read := loop * n.ActualLoops
			plan.read += read
			if wlLookupTable(n.Relation) {
				plan.lookups += read
				once[n.Relation] = max(once[n.Relation], loop)
			}
		}
		if !limited && n.ActualLoops > 0 && n.NodeType != "Bitmap Index Scan" {
			plan.estimates = append(plan.estimates, wlEstimate{node: n.NodeType + " " + cmp.Or(n.Alias, n.Relation), estimated: n.PlanRows, actual: n.ActualRows})
		}
		limited = (limited || n.NodeType == "Limit") && !n.blocking()
		for _, child := range n.Plans {
			walk(child, depth+1, limited)
		}
	}
	walk(top[0].Plan, 0, false)
	for _, loop := range once {
		plan.read -= loop
		plan.lookups -= loop
	}
	plan.text = strings.TrimSuffix(text.String(), "\n")
	return plan
}

// cockroachPlan reads CockroachDB's EXPLAIN ANALYZE: each node a `•` line,
// right of its parent's, and its attributes indented below it. A node with
// a table attribute (t@index) reads through that index, whole when its
// spans are FULL SCAN; a sort or top-k sorts. The KV rows its nodes decoded
// are what it read, but those of a join that fetches again the rows its
// input read and the largest scan of each lookup table: a scan reads its
// spans once, and a lookup join, which reads a table for each row of its
// input, is no one read. Each node a limit cannot stop early compares its
// estimated row count with its actual one.
func cockroachPlan(t testing.TB, lines []string, generic bool) wlPlan {
	t.Helper()
	text := strings.Join(lines, "\n")
	plan := wlPlan{raw: text, text: text, generic: generic}
	attr := regexp.MustCompile(`^[│ ├└─]*([a-zA-Z][a-zA-Z ]*): (.*)$`)
	type crdbNode struct {
		name      string
		column    int
		parent    *crdbNode
		limited   bool
		blocking  bool
		table     string
		index     string
		full      bool
		decoded   float64
		estimated *float64
		actual    *float64
	}
	var nodes []*crdbNode
	// open are the nodes enclosing the current line, outermost first.
	var open []*crdbNode
	number := func(s string) (float64, bool) {
		f, err := strconv.ParseFloat(strings.ReplaceAll(strings.Fields(s)[0], ",", ""), 64)
		ok := err == nil
		return f, ok
	}
	for _, line := range lines {
		prefix, name, isNode := strings.Cut(line, "• ")
		matched := isNode && strings.Trim(prefix, "│├└─ ") == ""
		if matched {
			n := &crdbNode{name: name, column: len([]rune(prefix))}
			for len(open) > 0 && open[len(open)-1].column >= n.column {
				open = open[:len(open)-1]
			}
			if len(open) > 0 {
				n.parent = open[len(open)-1]
				n.limited = (n.parent.limited || strings.HasPrefix(n.parent.name, "limit")) && !n.parent.blocking
			}
			kind, _, _ := strings.Cut(name, " ")
			switch kind {
			case "sort", "top-k":
				plan.sorts = append(plan.sorts, name)
				n.blocking = true
			case "group":
				n.blocking = !strings.Contains(name, "streaming")
			}
			nodes = append(nodes, n)
			open = append(open, n)
			continue
		}
		m := attr.FindStringSubmatch(line)
		if m == nil || len(nodes) == 0 {
			continue
		}
		n := nodes[len(nodes)-1]
		key, value := m[1], m[2]
		switch key {
		case "table":
			n.table, n.index, _ = strings.Cut(value, "@")
		case "spans":
			n.full = strings.HasPrefix(value, "FULL SCAN")
		case "KV rows decoded":
			rows, ok := number(value)
			require.True(t, ok, line)
			n.decoded = rows
		case "actual row count":
			rows, ok := number(value)
			require.True(t, ok, line)
			n.actual = &rows
		case "estimated row count":
			// A soft limit's estimate is a range; its rows depend on when
			// the node above it stops.
			if !strings.Contains(value, " - ") {
				rows, ok := number(value)
				require.True(t, ok, line)
				n.estimated = &rows
			}
		}
	}
	// An index join, or a lookup join into the table its input read (a
	// generic plan's), fetches the primary rows of what its input's index
	// read: rows PostgreSQL's index scan counts once.
	refetches := map[*crdbNode]bool{}
	for _, n := range nodes {
		if strings.HasPrefix(n.name, "index join") {
			refetches[n] = true
		}
		p := n.parent
		if p != nil && n.table != "" && p.table == n.table && strings.HasPrefix(p.name, "lookup join") {
			refetches[p] = true
		}
	}
	// once is each lookup table's largest scan, the one read of it that goes
	// uncounted.
	once := map[string]float64{}
	for _, n := range nodes {
		counted := !refetches[n]
		if counted {
			plan.read += n.decoded
		}
		if counted && wlLookupTable(n.table) {
			plan.lookups += n.decoded
		}
		if counted && wlLookupTable(n.table) && strings.HasPrefix(n.name, "scan") {
			once[n.table] = max(once[n.table], n.decoded)
		}
		if n.table != "" {
			plan.scans = append(plan.scans, wlScan{table: n.table, alias: n.table, index: n.index, full: n.full})
		}
		if n.estimated != nil && n.actual != nil && !n.limited {
			plan.estimates = append(plan.estimates, wlEstimate{node: n.name + " " + n.table, estimated: *n.estimated, actual: *n.actual})
		}
	}
	for _, scanned := range once {
		plan.read -= scanned
		plan.lookups -= scanned
	}
	return plan
}
