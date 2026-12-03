//go:build integration

package corpus

import (
	"database/sql"
	"encoding/json"
	"maps"
	"math"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/filter/filtertest"
	"github.com/ashtonian/pkg/quarry/internal/dbtest"
	"github.com/ashtonian/pkg/quarry/internal/providertest"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
	"github.com/ashtonian/pkg/quarry/patch"
)

func civilDateSQL(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, backend sqlBackend) {
		provider, db := backend.open(t)
		backend.load(t, db, sqlTable{name: "tasks", key: []string{"id"}, columns: []sqlColumn{column[string]("id"), column[core.Date]("due_on").holding(SQLite, "DATE")}},
			[][]any{{"leap", "2028-02-29"}, {"today", "2026-10-26"}, {"empty", nil}})
		if backend.engine == SQLite {
			// A row an earlier writer stored as a timestamp's text.
			_, err := db.ExecContext(t.Context(), `INSERT INTO tasks VALUES ('legacy','2026-10-26T00:00:00Z')`)
			require.NoError(t, err)
		}
		resource := quarry.MustNew[quarrytest.CivilTask](provider, "tasks")
		query, err := resource.ParseList(url.Values{"filter": {`{"due_on":{"$lte":"2026-10-26"}}`}, "sort": {"due_on,id"}})
		require.NoError(t, err)
		found := listPage(t, resource, query, quarry.Scope{}).Items
		if backend.engine == SQLite {
			require.Len(t, found, 2)
			assert.Equal(t, "legacy", found[0].ID)
			found = found[1:]
		} else {
			require.Len(t, found, 1)
		}
		wire, err := json.Marshal(found[0])
		require.NoError(t, err)
		assert.JSONEq(t, `{"id":"today","due_on":"2026-10-26"}`, string(wire))
		for _, body := range []string{`{"due_on":"2028-02-29"}`, `{"due_on":null}`} {
			patch, err := resource.ParseMergePatch([]byte(body))
			require.NoError(t, err)
			res, err := applyUpdate(t, resource, false, patch, quarry.ByID("today"), quarry.Scope{})
			require.NoError(t, err)
			require.Len(t, res.Changed, 1)
			row := res.Changed[0]
			if body == `{"due_on":null}` {
				assert.Nil(t, row.DueOn)
			} else {
				require.NotNil(t, row.DueOn)
				assert.Equal(t, core.Date("2028-02-29"), *row.DueOn)
			}
		}
	})
}

// Decimal filters select by value and a decimal patch writes back exactly,
// over every column type a decimal is held in: PostgreSQL numeric, with and
// without a declared scale, and SQLite NUMERIC and REAL.
func decimalSQL(t *testing.T, engine Engine) {
	columnTypes := map[Kind][]string{SQLite: {"NUMERIC", "REAL"}, Postgres: {"NUMERIC", "NUMERIC(12,4)"}, Cockroach: {"DECIMAL", "DECIMAL(12,4)"}}
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		for _, columnType := range columnTypes[b.engine] {
			t.Run(columnType, func(t *testing.T) { runDecimalSQL(t, b.with(storing(core.FieldTypeDecimal, columnType))) })
		}
	})
}

func ledgerTable() sqlTable {
	table := sqlTable{name: "ledger_lines", key: []string{"id"}, columns: []sqlColumn{
		column[string]("id"), column[decimal.Decimal]("amount").required(), column[decimal.Decimal]("fee"),
	}}
	return table
}

func runDecimalSQL(t *testing.T, b sqlBackend) {
	provider, db := b.open(t)
	b.create(t, db, ledgerTable())
	_, err := db.ExecContext(t.Context(), `INSERT INTO ledger_lines VALUES
		('a','10.25',NULL), ('b','9.5','0.25'), ('c','-1',NULL),
		('d','2.00','1'), ('e','100',NULL), ('g','2','2.0')`)
	require.NoError(t, err)
	resource := quarry.MustNew[quarrytest.LedgerLine](provider, "ledger_lines")

	for filterDoc, want := range map[string]string{
		`{"amount":{"$gt":"9.5"}}`:                                  "ae",
		`{"amount":{"$gt":9.5}}`:                                    "ae",
		`{"amount":{"$lt":"10.25"}}`:                                "bcdg",
		`{"amount":"2"}`:                                            "dg",
		`{"amount":{"$in":["0.5e1",100,"-1.0"]}}`:                   "ce",
		`{"amount":{"$nin":["2.000","10.25"]}}`:                     "bce",
		`{"fee":{"$lt":"1.0"}}`:                                     "b",
		`{"fee":{"$gte":"1"}}`:                                      "dg",
		`{"$and":[{"amount":{"$gte":-1}},{"amount":{"$lte":"2"}}]}`: "cdg",
	} {
		got := listLedger(t, resource, url.Values{"filter": {filterDoc}})
		assert.Equal(t, want, got, filterDoc)
	}

	p, err := resource.ParseMergePatch([]byte(`{"amount":"10.50","fee":"0.10"}`))
	require.NoError(t, err)
	res, err := applyUpdate(t, resource, false, p, quarry.ByID("c"), quarry.Scope{})
	require.NoError(t, err)
	require.Len(t, res.Changed, 1)
	row := res.Changed[0]
	assert.True(t, decimal.RequireFromString("10.5").Equal(row.Amount), row.Amount.String())
	require.NotNil(t, row.Fee)
	assert.True(t, decimal.RequireFromString("0.1").Equal(*row.Fee), row.Fee.String())
	assert.Equal(t, "c", listLedger(t, resource, url.Values{"amount": {"10.5"}}))
}

// PostgreSQL holds and compares decimals beyond float64's precision.
func decimalSQLPostgresIsExact(t *testing.T, engine Engine) {
	b := sqlBackendOf(engine)
	provider, db := b.open(t)
	b.create(t, db, ledgerTable())
	_, err := db.ExecContext(t.Context(), `INSERT INTO ledger_lines VALUES ('a','0.1',NULL), ('b','0.10000000000000001',NULL),
		('c','123456789012345678901234567890.5',NULL), ('d','123456789012345678901234567890.25',NULL)`)
	require.NoError(t, err)
	resource := quarry.MustNew[quarrytest.LedgerLine](provider, "ledger_lines")
	for filterDoc, want := range map[string]string{
		`{"amount":"0.1"}`:                                       "a",
		`{"amount":"0.10000000000000001"}`:                       "b",
		`{"amount":{"$gt":0.1,"$lt":1}}`:                         "b",
		`{"amount":{"$gt":"123456789012345678901234567890.25"}}`: "c",
	} {
		assert.Equal(t, want, listLedger(t, resource, url.Values{"filter": {filterDoc}}), filterDoc)
	}

	// Paging resumes from a cursor that holds the exact key.
	var walked []string
	cursor := ""
	for n := 0; ; n++ {
		require.Less(t, n, 5, "walk did not terminate")
		q := url.Values{"sort": {"amount"}, "page_size": {"1"}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		req, err := resource.ParseList(q)
		require.NoError(t, err)
		page := listPage(t, resource, req, quarry.Scope{})
		walked = append(walked, quarrytest.ItemIDs(page.Items, ledgerLineID)...)
		if !page.PageInfo.HasNextPage {
			break
		}
		cursor = string(page.PageInfo.EndCursor)
	}
	assert.Equal(t, []string{"a", "b", "d", "c"}, walked)
}

func ledgerLineID(l quarrytest.LedgerLine) string { return l.ID }

// listLedger runs one list request and returns the matched ids, sorted.
func listLedger(t *testing.T, resource *quarry.Resource[quarrytest.LedgerLine], q url.Values) string {
	t.Helper()
	req, err := resource.ParseList(q)
	require.NoError(t, err)
	ledger := strings.Join(sortedIDs(listPage(t, resource, req, quarry.Scope{}).Items, ledgerLineID), "")
	return ledger
}

func float32FilterAndPatchSQLiteParity(t *testing.T, engine Engine) {
	type row struct {
		ID    int64   `json:"id" db:"id" quarry:"filter,sort"`
		Ratio float32 `json:"ratio" db:"ratio" quarry:"filter,patch"`
	}
	p, err := quarry.New[row](providertest.Compile(filter.SQLiteDialect{}), "ratios")
	require.NoError(t, err)
	db := sqlBackendOf(engine).db(t)
	_, err = db.ExecContext(t.Context(), "CREATE TABLE ratios (id INTEGER PRIMARY KEY, ratio REAL)")
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), "INSERT INTO ratios VALUES (1, ?)", float64(float32(0.1)))
	require.NoError(t, err)

	// A request literal must select a value stored from the declared Go type.
	parsed, err := p.ParseFilter(`{"ratio":0.1}`)
	require.NoError(t, err)
	where, err := filter.NewSQLBuilder(p.FilterSchema(), filter.SQLiteDialect{}).Build(parsed.AST())
	require.NoError(t, err)
	var count int
	require.NoError(t, db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM ratios WHERE "+where.Where, where.Args...).Scan(&count))
	require.Equal(t, 1, count)

	// SQL writes and in-memory application must keep the same precision.
	change, err := p.ParseMergePatch([]byte(`{"ratio":0.2}`))
	require.NoError(t, err)
	got, err := p.ApplyValidatedPatch(change, row{ID: 1})
	require.NoError(t, err)
	update, err := patch.BuildPatchSQL(change, filter.SQLiteDialect{})
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), "UPDATE ratios SET "+update.SetClause+" WHERE id = 1", update.Args...)
	require.NoError(t, err)
	var stored float64
	require.NoError(t, db.QueryRowContext(t.Context(), "SELECT ratio FROM ratios WHERE id = 1").Scan(&stored))
	require.Equal(t, math.Float64bits(float64(got.Ratio)), math.Float64bits(stored), "the stored float and the applied one are the same bits")
}

// amount is a float32 field over a column of double precision, which
// holds a float32 as its widened value: 0.1 as 0.10000000149011612.
type amount struct {
	ID string  `json:"id" db:"id" quarry:"filter,sort"`
	V  float32 `json:"v"  db:"v"  quarry:"filter" filter_ops:"eq,ne,in,nin"`
}

// A filter's operand on a float32 field is the float32 widened, alone or
// in a set, so $in of a value selects what $eq of it does and $nin what
// $ne does. Row a holds 0.1 as a float32 is stored, row c the double
// 0.1, which no float32 is: a set member read as its shortest float32
// text, "0.1", is the double 0.1, which found c instead of a.
func float32SetMembersMatchEquality(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, db := b.open(t)
		rows := [][]any{{"a", float64(float32(0.1))}, {"b", 0.25}}
		others := []string{"b"}
		// The Memory engine's column holds float32s, and no double that no
		// float32 is.
		if b.engine != Memory {
			rows = append(rows, []any{"c", 0.1})
			others = append(others, "c")
		}
		b.load(t, db, sqlTable{name: "amounts", key: []string{"id"}, columns: []sqlColumn{
			column[string]("id").required(), column[float32]("v").holding(Postgres, "double precision").holding(Cockroach, "FLOAT8").holding(SQLite, "REAL"),
		}}, rows)
		r, err := quarry.New[amount](p, "amounts")
		require.NoError(t, err)
		for _, tt := range []struct {
			filter string
			want   []string
		}{
			{filter: `{"v":{"$eq":0.1}}`, want: []string{"a"}},
			{filter: `{"v":{"$in":[0.1]}}`, want: []string{"a"}},
			{filter: `{"v":{"$in":[0.1,0.25]}}`, want: []string{"a", "b"}},
			{filter: `{"v":{"$ne":0.1}}`, want: others},
			{filter: `{"v":{"$nin":[0.1]}}`, want: others},
		} {
			t.Run(tt.filter, func(t *testing.T) {
				req, err := r.ParseList(url.Values{filter.ParamFilter: {tt.filter}})
				require.NoError(t, err)
				page := listPage(t, r, req, quarry.Scope{})
				assert.Equal(t, tt.want, sortedIDs(page.Items, func(a amount) string { return a.ID }))
			})
		}
	})
}

// The row shapes below are ones whose columns a by-name driver mapping (the
// db tag, else the Go name) assigns to the wrong field or to none. Each
// table holds one row whose every column holds "value-of-<column>".

type ContractStamps struct {
	CreatedBy string `json:"created_by" db:"created_by"`
}

// contractEmbedded promotes a column from an embedded pointer.
type contractEmbedded struct {
	ID string `json:"id" db:"id" quarry:"filter,sort"`
	*ContractStamps
}

// contractConvention names a column by its JSON name, untagged.
type contractConvention struct {
	ID    string `json:"id" db:"id" quarry:"filter,sort"`
	Title string `json:"name" quarry:"filter"`
}

// contractColumnTag names its columns by the sql tag.
type contractColumnTag struct {
	ID   string `json:"id" sql:"doc_id" quarry:"filter,sort"`
	Name string `json:"name" sql:"doc_name"`
}

// contractCrossed's untagged JSON names cross its Go names.
type contractCrossed struct {
	ID    string `json:"id" db:"id" quarry:"filter,sort"`
	Left  string `json:"right"`
	Right string `json:"left"`
}

// loadRowContract loads tables whose every column holds its own name, as
// "value-of-<column>".
func loadRowContract(t *testing.T, b sqlBackend, db *sql.DB) {
	t.Helper()
	for _, table := range []struct {
		name    string
		columns []string
	}{
		{"embedded", []string{"id", "created_by"}},
		{"convention", []string{"id", "name"}},
		{"column_tag", []string{"doc_id", "doc_name"}},
		{"crossed", []string{"id", "left", "right"}},
	} {
		columns := make([]sqlColumn, len(table.columns))
		row := make([]any, len(table.columns))
		for i, name := range table.columns {
			columns[i] = column[string](name)
			row[i] = "value-of-" + name
		}
		b.load(t, db, sqlTable{name: table.name, key: table.columns[:1], columns: columns}, [][]any{row})
	}
}

// Each shape pages on each backend with every field holding the column the
// resource compiled it from.
func rowContract(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, db := b.open(t)
		loadRowContract(t, b, db)
		runRowContract(t, p)
	})
}

func runRowContract(t *testing.T, p *quarry.Provider) {
	t.Helper()
	t.Run("embedded pointer", func(t *testing.T) {
		items := contractPage(t, quarry.MustNew[contractEmbedded](p, "embedded"))
		require.NotNil(t, items[0].ContractStamps, "the embedded pointer is allocated")
		assert.Equal(t, contractEmbedded{ID: "value-of-id", ContractStamps: &ContractStamps{CreatedBy: "value-of-created_by"}}, items[0])
	})
	t.Run("convention-named column", func(t *testing.T) {
		items := contractPage(t, quarry.MustNew[contractConvention](p, "convention"))
		assert.Equal(t, contractConvention{ID: "value-of-id", Title: "value-of-name"}, items[0])
	})
	t.Run("configured column tag", func(t *testing.T) {
		items := contractPage(t, quarry.MustNew[contractColumnTag](p, "column_tag", quarry.PrimaryKey("doc_id"),
			quarry.ParserOptions(core.WithGeneratorOptions(core.WithColumnTag("sql")))))
		assert.Equal(t, contractColumnTag{ID: "value-of-doc_id", Name: "value-of-doc_name"}, items[0])
	})
	t.Run("crossed names", func(t *testing.T) {
		items := contractPage(t, quarry.MustNew[contractCrossed](p, "crossed"))
		assert.Equal(t, contractCrossed{ID: "value-of-id", Left: "value-of-right", Right: "value-of-left"}, items[0],
			"each field holds the column its JSON name compiles to")
	})
}

func contractPage[T any](t *testing.T, r *quarry.Resource[T]) []T {
	t.Helper()
	req, err := r.ParseList(url.Values{})
	require.NoError(t, err)
	page := listPage(t, r, req, quarry.Scope{})
	require.Len(t, page.Items, 1)
	return page.Items
}

func networkEventTable() sqlTable {
	table := sqlTable{name: "network_events", key: []string{"id"}, columns: []sqlColumn{
		column[string]("id"), column[core.LocalTime]("at"), column[core.Interval]("retention"), column[core.Inet]("actor_ip"),
		column[core.CIDR]("network"), column[core.MACAddr]("device"), column[[]core.Inet]("allowed_ips"), column[[]core.Interval]("spans"),
	}}
	return table
}

// sqlTextValuesSQL writes each value type, reads back its canonical text,
// and checks the rows every filter the type offers selects; each engine is
// held to the same rows.
func sqlTextValuesSQL(t *testing.T, engine Engine) {
	// PostgreSQL's connections write intervals in another style than its
	// default: reads must not depend on it.
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		provider, db := b.open(t)
		table := networkEventTable()
		b.create(t, db, table)
		resource := quarry.MustNew[quarrytest.NetworkEvent](provider, "network_events")
		insert := func(id string, at core.LocalTime, retention core.Interval, actorIP, network string, device any, spans []string, allowed ...string) {
			t.Helper()
			ip, err := core.ParseInet(actorIP)
			require.NoError(t, err)
			cidr, err := core.ParseCIDR(network)
			require.NoError(t, err)
			b.insert(t, db, table, []any{id, at, retention, ip, cidr, device, allowed, spans})
		}
		// LocalTime and MACAddr values converted from non-canonical text
		// write their canonical text.
		insert("a", "10:30:00.500", core.Interval{Months: 1}, "192.168.0.5/32", "10.0.0.0/8", core.MACAddr("08-00-2B-01-02-03"),
			[]string{"P1M"}, "10.0.0.1", "2001:db8::1")
		insert("b", "09:00:00", core.Interval{Days: 30}, "2001:db8::1", "2001:db8::/32", core.MACAddr("08:00:2b:01:02:04"),
			[]string{"P30D", "PT1H"}, "10.0.0.2")
		insert("c", "23:59:59.999999", core.Interval{Days: 1, Microseconds: -3_600_000_000}, "192.168.0.5/24", "192.168.0.0/24", nil, nil)
		// 720:00:00, a third spelling of P1M's value.
		insert("d", "12:00:00", core.Interval{Microseconds: 720 * 3_600_000_000}, "10.9.9.9", "10.9.0.0/16", nil, []string{"PT720H"})

		list := func(filterJSON, sort string) []quarrytest.NetworkEvent {
			t.Helper()
			query, err := resource.ParseList(url.Values{"filter": {filterJSON}, "sort": {sort}})
			require.NoError(t, err)
			if b.engine == Memory {
				items := listPage(t, resource, query, quarry.Scope{}).Items
				return items
			}
			quarrytest.Checked(t, resource.Provider())
			plan, err := resource.BuildList(query, quarry.Scope{})
			require.NoError(t, err)
			resourceRows := quarrytest.ResourceRows(t, resource, plan.Page)
			return resourceRows
		}
		ids := func(filterJSON string) []string {
			t.Helper()
			ids := quarrytest.ItemIDs(list(filterJSON, "id"), func(e quarrytest.NetworkEvent) string { return e.ID })
			return ids
		}

		for _, tt := range []struct {
			filter string
			want   []string
		}{
			// An interval compares by value, as PostgreSQL's own equality
			// does: a month is 30 days and a day 24 hours, so 1 mon,
			// 30 days and 720:00:00 are one value.
			{`{"retention":"P30D"}`, []string{"a", "b", "d"}},
			{`{"retention":"PT720H"}`, []string{"a", "b", "d"}},
			{`{"retention":{"$in":["P1M"]}}`, []string{"a", "b", "d"}},
			{`{"retention":{"$in":["P1M","P30D","PT23H"]}}`, []string{"a", "b", "c", "d"}},
			{`{"retention":{"$ne":"P1M"}}`, []string{"c"}},
			{`{"retention":{"$nin":["P30D"]}}`, []string{"c"}},
			{`{"retention":{"$nin":["PT23H"]}}`, []string{"a", "b", "d"}},
			{`{"retention":"P1DT-1H"}`, []string{"c"}},
			{`{"retention":"PT23H"}`, []string{"c"}},
			{`{"retention":"P1D"}`, nil},
			// A host and the same address with a /24 prefix differ.
			{`{"actor_ip":"192.168.0.5"}`, []string{"a"}},
			{`{"actor_ip":"2001:0DB8::0001"}`, []string{"b"}},
			{`{"actor_ip":{"$in":["192.168.0.5/24","2001:db8::1"]}}`, []string{"b", "c"}},
			{`{"network":"2001:DB8::/32"}`, []string{"b"}},
			{`{"device":"08-00-2B-01-02-03"}`, []string{"a"}},
			{`{"device":{"$ne":"08:00:2b:01:02:03"}}`, []string{"b"}},
			{`{"at":{"$gte":"10:30:00.500"}}`, []string{"a", "c", "d"}},
			{`{"at":{"$lt":"10:30:00.5"}}`, []string{"b"}},
			{`{"allowed_ips":{"$contains":["2001:0db8::1"]}}`, []string{"a"}},
			{`{"allowed_ips":{"$some":{"$in":["10.0.0.2","192.0.2.1"]}}}`, []string{"b"}},
			{`{"allowed_ips":{"$none":{"$eq":"10.0.0.1"}}}`, []string{"b", "c", "d"}},
			// As for a scalar interval, P30D is P1M: a holds P1M, b P30D and
			// PT1H, d PT720H. b holds both of two listed values, PT3600S
			// as PT1H, and two listed spellings of one value need one
			// element.
			{`{"spans":{"$contains":["P30D"]}}`, []string{"a", "b", "d"}},
			{`{"spans":{"$contains":["P1M","PT3600S"]}}`, []string{"b"}},
			{`{"spans":{"$contains":["P1M","P30D","PT720H"]}}`, []string{"a", "b", "d"}},
			{`{"spans":{"$some":{"$eq":"P1M"}}}`, []string{"a", "b", "d"}},
			{`{"spans":{"$some":{"$in":["PT60M"]}}}`, []string{"b"}},
			{`{"spans":{"$some":{"$ne":"P30D"}}}`, []string{"b"}},
			{`{"spans":{"$some":{"$nin":["P1M","PT1H"]}}}`, nil},
			{`{"spans":{"$none":{"$eq":"PT720H"}}}`, []string{"c"}},
		} {
			assert.Equal(t, tt.want, ids(tt.filter), tt.filter)
		}

		ordered := list(`{}`, "at")
		require.Len(t, ordered, 4)
		assert.Equal(t, []string{"b", "a", "d", "c"}, []string{ordered[0].ID, ordered[1].ID, ordered[2].ID, ordered[3].ID}, "time sorts chronologically")
		wire, err := json.Marshal(ordered[1])
		require.NoError(t, err)
		assert.JSONEq(t, `{"id":"a","at":"10:30:00.5","retention":"P1M","actor_ip":"192.168.0.5","network":"10.0.0.0/8",
			"device":"08:00:2b:01:02:03","allowed_ips":["10.0.0.1","2001:db8::1"],"spans":["P1M"]}`, string(wire))
		wire, err = json.Marshal(ordered[2])
		require.NoError(t, err)
		assert.JSONEq(t, `{"id":"d","at":"12:00:00","retention":"PT720H","actor_ip":"10.9.9.9","network":"10.9.0.0/16",
			"device":null,"allowed_ips":null,"spans":["PT720H"]}`, string(wire), "each spelling of one value reads back as stored")
		wire, err = json.Marshal(ordered[3])
		require.NoError(t, err)
		assert.JSONEq(t, `{"id":"c","at":"23:59:59.999999","retention":"P1DT-1H","actor_ip":"192.168.0.5/24","network":"192.168.0.0/24",
			"device":null,"allowed_ips":null,"spans":null}`, string(wire))

		patch, err := resource.ParseMergePatch([]byte(`{"at":"07:15:00.250000","retention":"PT90M","actor_ip":"::ffff:10.0.0.9",
			"network":"10.1.0.0/16","device":"0800.2b01.0205","allowed_ips":["2001:0db8:0:0:0:0:0:2"],"spans":["P1W","PT3600S"]}`))
		require.NoError(t, err)
		var updated []quarrytest.NetworkEvent
		if b.engine == Memory {
			res, err := applyUpdate(t, resource, false, patch, quarry.ByID("b"), quarry.Scope{})
			require.NoError(t, err)
			updated = res.Changed
		} else {
			quarrytest.Checked(t, resource.Provider())
			update, err := resource.BuildUpdate(patch, quarry.ByID("b"), quarry.Scope{})
			require.NoError(t, err)
			updated = planOwnerRows(t, db, resource, update)
		}
		require.Len(t, updated, 1)
		wire, err = json.Marshal(updated[0])
		require.NoError(t, err)
		assert.JSONEq(t, `{"id":"b","at":"07:15:00.25","retention":"PT1H30M","actor_ip":"::ffff:10.0.0.9","network":"10.1.0.0/16",
			"device":"08:00:2b:01:02:05","allowed_ips":["2001:db8::2"],"spans":["P7D","PT1H"]}`, string(wire))
		assert.Equal(t, []string{"b"}, ids(`{"retention":"PT90M"}`), "the patch stored the canonical text")
	}, sessionParams(Postgres, map[string]string{"IntervalStyle": "sql_standard"}), sessionParams(Cockroach, map[string]string{"IntervalStyle": "sql_standard"}))
}

// heldText is a row of held_text, whose day a text column holds: a field's
// column need not be of the field's type.
type heldText struct {
	ID  string    `json:"id"  db:"id"  quarry:"filter,sort"`
	Day core.Date `json:"day" db:"day" quarry:"filter,patch" filter_ops:"eq,in,nin"`
	At  time.Time `json:"at"  db:"at"  quarry:"filter" filter_ops:"eq,in,nin"`
}

// heldNum reads held_text's num, a text column, as the integer it holds:
// filters only, since pgx scans no text into an int64.
type heldNum struct {
	ID  string `json:"id"  db:"id"  quarry:"filter"`
	Num int64  `json:"num" db:"num" quarry:"filter" filter_ops:"eq,in,nin"`
}

// On PostgreSQL and CockroachDB every value binds as its canonical text,
// which the column's own input reads, so `$eq` finds a date or an integer a
// text column holds by its text, `$in` selects what `$eq` selects for its
// member and `$nin` the rest, and a timestamp is found by the microsecond
// the database rounds its text to. A key set of one column (Dialect.KeyIn), which a relation's
// writes and lookups compare keys with, binds the same way, an integer key a
// text column holds among them, and a date written to a text column is
// stored as the text its filters find.
func setsMatchAsEqualityMatches(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		provider, db := b.open(t)
		dbtest.Exec(t, db,
			"CREATE TABLE held_text (id text PRIMARY KEY, day text NOT NULL, num text NOT NULL, at timestamptz NOT NULL)",
			`INSERT INTO held_text VALUES ('a', '2026-01-02', '7', '2026-01-02T03:04:05.0000015Z'), ('b', '2026-01-03', '8', '2026-01-03T03:04:05Z')`)
		resource := quarry.MustNew[heldText](provider, "held_text")
		ids := func(filterJSON string) []string {
			t.Helper()
			query, err := resource.ParseList(url.Values{"filter": {filterJSON}, "sort": {"id"}})
			require.NoError(t, err)
			ids := quarrytest.ItemIDs(listPage(t, resource, query, quarry.Scope{}).Items, func(r heldText) string { return r.ID })
			return ids
		}
		nums := quarry.MustNew[heldNum](provider, "held_text")
		numIDs := func(filterJSON string) []string {
			t.Helper()
			f, err := nums.ParseFilter(filterJSON)
			require.NoError(t, err)
			got, err := b.filterIDs(t, db, nums.FilterSchema())(t, f)
			require.NoError(t, err)
			slices.Sort(got)
			return got
		}
		for _, tc := range []struct {
			field, member string
			ids           func(filterJSON string) []string
		}{
			{"day", `"2026-01-02"`, ids},
			{"num", `7`, numIDs},
			{"at", `"2026-01-02T03:04:05.0000015Z"`, ids},
		} {
			equal := tc.ids(`{"` + tc.field + `":` + tc.member + `}`)
			assert.Equal(t, []string{"a"}, equal, tc.field)
			assert.Equal(t, equal, tc.ids(`{"`+tc.field+`":{"$in":[`+tc.member+`]}}`), "%s: $in selects what $eq selects", tc.field)
			assert.Equal(t, []string{"b"}, tc.ids(`{"`+tc.field+`":{"$nin":[`+tc.member+`]}}`), "%s: $nin selects the rest", tc.field)
		}
		for _, tc := range []struct {
			column string
			key    core.TypeInfo
			value  any
		}{
			{"day", core.TypeInfo{Type: core.FieldTypeDate}, "2026-01-02"},
			{"num", core.TypeInfo{Type: core.FieldTypeInt, NumberKind: reflect.Int64}, int64(7)},
			{"at", core.TypeInfo{Type: core.FieldTypeTimestamp}, "2026-01-02T03:04:05.0000015Z"},
		} {
			for member, want := range map[bool][]string{true: {"a"}, false: {"b"}} {
				var args []any
				bind := func(v any) string {
					args = append(args, v)
					bind := b.dialect.Placeholder(len(args))
					return bind
				}
				in, err := b.dialect.KeyIn("held_text", "held_text", []string{tc.column}, []core.TypeInfo{tc.key}, []core.Key{{tc.value}}, member, bind)
				require.NoError(t, err)
				assert.Equal(t, want, dbtest.QueryRows[string](t, db, "SELECT id FROM held_text WHERE "+in+" ORDER BY id", args...), "%s, member %t", tc.column, member)
			}
		}

		parsed, err := resource.ParseMergePatch([]byte(`{"day":"2026-01-04"}`))
		require.NoError(t, err)
		_, err = applyUpdate(t, resource, false, parsed, quarry.ByID("b"), quarry.Scope{})
		require.NoError(t, err)
		assert.Equal(t, []string{"2026-01-04"}, dbtest.QueryRows[string](t, db, "SELECT day FROM held_text WHERE id = 'b'"), "the date is stored as its text")
		assert.Equal(t, []string{"b"}, ids(`{"day":"2026-01-04"}`))
	})
}

// heldAffinity is a row of held_affinity, whose integer and date fields
// each have a TEXT column and an INTEGER one, whose float field has those
// and a REAL one, and whose string field has a NOCASE column.
type heldAffinity struct {
	ID      string    `json:"id"      db:"id"      quarry:"filter"`
	NText   int64     `json:"n_text"  db:"n_text"  quarry:"filter" filter_ops:"eq,in,nin"`
	NInt    int64     `json:"n_int"   db:"n_int"   quarry:"filter" filter_ops:"eq,in,nin"`
	FText   float64   `json:"f_text"  db:"f_text"  quarry:"filter" filter_ops:"eq,in,nin"`
	FInt    float64   `json:"f_int"   db:"f_int"   quarry:"filter" filter_ops:"eq,in,nin"`
	FReal   float64   `json:"f_real"  db:"f_real"  quarry:"filter" filter_ops:"eq,in,nin"`
	DText   core.Date `json:"d_text"  db:"d_text"  quarry:"filter" filter_ops:"eq,in,nin"`
	DInt    core.Date `json:"d_int"   db:"d_int"   quarry:"filter" filter_ops:"eq,in,nin"`
	SNoCase string    `json:"s_nocase" db:"s_nocase" quarry:"filter" filter_ops:"eq,in,nin"`
}

// On SQLite a set's member compares with a column as `$eq`'s parameter
// does, under the column's affinity and collation: a TEXT column holds an
// integer or a float bound to it as its text, which `$in` finds by the
// member's value, an integral float ('100.0') and one needing 17 digits
// among them; an INTEGER column holds the integral float as the integer
// 100 and a REAL one as 100.0, which the member 100 finds in both; an
// INTEGER column holds a date as text, which a member's text finds; and a
// NOCASE column's collation compares a member as it compares `$eq`'s
// operand. `$in` selects what `$eq` selects for each member and `$nin` the
// rest, and a key set of one column (Dialect.KeyIn) finds an integer key a
// TEXT column holds.
func setsMatchAsEqualityMatchesUnderAffinity(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		provider, db := b.open(t)
		dbtest.Exec(t, db, "CREATE TABLE held_affinity (id TEXT PRIMARY KEY, n_text TEXT, n_int INTEGER, "+
			"f_text TEXT, f_int INTEGER, f_real REAL, d_text TEXT, d_int INTEGER, s_nocase TEXT COLLATE NOCASE)")
		// Each value bound as the driver binds the Go value, which each
		// column's affinity then converts.
		for _, row := range [][]any{
			{"a", int64(7), int64(7), 2.5, 2.5, 2.5, "2026-01-02", "2026-01-02", "abc"},
			{"b", int64(8), int64(8), 100.0, 100.0, 100.0, "2026-01-03", "2026-01-03", "Def"},
			{"c", int64(9), int64(9), 0.30000000000000004, 0.30000000000000004, 0.30000000000000004, "2026-01-04", "2026-01-04", "ghi"},
		} {
			_, err := db.ExecContext(t.Context(), "INSERT INTO held_affinity VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)", row...)
			require.NoError(t, err)
		}
		require.Equal(t, [][]any{{"100.0", "integer", "real"}}, dbtest.QueryRows[[]any](t, db, "SELECT f_text, typeof(f_int), typeof(f_real) FROM held_affinity WHERE id = 'b'"),
			"a TEXT column holds the integral float's text, an INTEGER one the integer, a REAL one the real")
		r := quarry.MustNew[heldAffinity](provider, "held_affinity")
		ids := func(filterJSON string) []string {
			t.Helper()
			f, err := r.ParseFilter(filterJSON)
			require.NoError(t, err)
			got, err := b.filterIDs(t, db, r.FilterSchema())(t, f)
			require.NoError(t, err)
			slices.Sort(got)
			return got
		}
		rows := []string{"a", "b", "c"}
		integers := map[string]string{"a": `7`, "b": `8`, "c": `9`}
		floats := map[string]string{"a": `2.5`, "b": `100`, "c": `0.30000000000000004`}
		dates := map[string]string{"a": `"2026-01-02"`, "b": `"2026-01-03"`, "c": `"2026-01-04"`}
		for _, field := range []struct {
			name    string
			members map[string]string
		}{
			{"n_text", integers}, {"n_int", integers},
			{"f_text", floats}, {"f_int", floats}, {"f_real", floats},
			{"d_text", dates}, {"d_int", dates},
			{"s_nocase", map[string]string{"a": `"ABC"`, "b": `"dEF"`, "c": `"GHI"`}},
		} {
			field, members := field.name, field.members
			for _, id := range rows {
				member := members[id]
				equal := ids(`{"` + field + `":` + member + `}`)
				assert.Equal(t, []string{id}, equal, "%s: $eq %s", field, member)
				assert.Equal(t, equal, ids(`{"`+field+`":{"$in":[`+member+`]}}`), "%s: $in [%s] selects what $eq selects", field, member)
				rest := slices.DeleteFunc(slices.Clone(rows), func(r string) bool {
					del := r == id
					return del
				})
				assert.Equal(t, rest, ids(`{"`+field+`":{"$nin":[`+member+`]}}`), "%s: $nin [%s] selects the rest", field, member)
			}
		}
		for member, want := range map[bool][]string{true: {"a"}, false: {"b", "c"}} {
			var args []any
			bind := func(v any) string {
				args = append(args, v)
				bind := b.dialect.Placeholder(len(args))
				return bind
			}
			in, err := b.dialect.KeyIn("held_affinity", "held_affinity", []string{"n_text"},
				[]core.TypeInfo{{Type: core.FieldTypeInt, NumberKind: reflect.Int64}}, []core.Key{{int64(7)}}, member, bind)
			require.NoError(t, err)
			assert.Equal(t, want, dbtest.QueryRows[string](t, db, "SELECT id FROM held_affinity WHERE "+in+" ORDER BY id", args...), "member %t", member)
		}
	})
}

// Timestamps on each backend. SQLite's column holds each row's canonical
// text, declared TEXT or DATETIME; modernc.org/sqlite scans the DATETIME
// column's text into a time.Time of the same instant. PostgreSQL's
// TIMESTAMPTZ column is read on sessions whose TimeZone and DateStyle are
// neither UTC nor ISO, which the facet keys must not depend on;
// CockroachDB's on sessions whose TimeZone is not UTC and whose DateStyle
// reads day first, since it writes ISO alone.
func timestamps(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		switch b.engine {
		case Memory:
			provider, db := b.open(t)
			runTimestamps(t, b, provider, db)
			return
		case Postgres, Cockroach:
			provider, db := b.open(t)
			var zone, style string
			require.NoError(t, db.QueryRowContext(t.Context(), "SELECT current_setting('TimeZone'), current_setting('DateStyle')").Scan(&zone, &style))
			require.Equal(t, "Asia/Kolkata", zone)
			require.Equal(t, b.variant.SessionParams["DateStyle"], style)
			runTimestamps(t, b, provider, db)
			return
		}
		for _, atType := range []string{"TEXT", "DATETIME"} {
			t.Run(atType, func(t *testing.T) {
				b := b.with(storing(core.FieldTypeTimestamp, atType))
				provider, db := b.open(t)
				runTimestamps(t, b, provider, db)
				if atType != "DATETIME" {
					return
				}
				schema, err := filtertest.TimestampSchema()
				require.NoError(t, err)
				var at time.Time
				require.NoError(t, db.QueryRowContext(t.Context(), "SELECT at FROM "+schema.Name+" WHERE id = 'a'").Scan(&at))
				assert.True(t, filtertest.TimestampRecords()[0].At.Equal(at), "scanned %v", at)
			})
		}
	}, sessionParams(Postgres, map[string]string{"TimeZone": "Asia/Kolkata", "DateStyle": "SQL, DMY"}),
		sessionParams(Cockroach, map[string]string{"TimeZone": "Asia/Kolkata", "DateStyle": "ISO, DMY"}))
}

// runTimestamps writes TimestampRecords through the dialect's MarshalValue,
// each row in its own offset, then checks that facets, filters, sorts and
// keyset walks on the column read instants: the buckets, rows and orders
// the fixture names, the same on every backend. provider is the one on db.
func runTimestamps(t *testing.T, b sqlBackend, provider *quarry.Provider, db *sql.DB) {
	t.Helper()
	schema, err := filtertest.TimestampSchema()
	require.NoError(t, err)
	table := schemaTable(schema)
	b.load(t, db, table, recordRows(t, table, filtertest.TimestampRecords()))
	res, err := quarry.New[filtertest.TimestampRecord](provider, schema.Name, quarry.PageSize(walkPage, walkPage))
	require.NoError(t, err)

	t.Run("facet", func(t *testing.T) {
		got := facetCounts(t, db, b.dialect, schema, "at")
		assert.Equal(t, map[string]map[string]int64{"at": filtertest.TimestampFacets}, got)
	})

	selected := b.filterIDs(t, db, schema)
	for _, doc := range slices.Sorted(maps.Keys(filtertest.TimestampFilters)) {
		t.Run("filter "+doc, func(t *testing.T) {
			f, err := res.ParseFilter(doc)
			require.NoError(t, err)
			ids, err := selected(t, f)
			require.NoError(t, err)
			slices.Sort(ids)
			assert.Equal(t, filtertest.TimestampFilters[doc], strings.Join(ids, ""))
		})
	}

	walkOrders(t, walker[filtertest.TimestampRecord]{resource: res,
		id: func(r filtertest.TimestampRecord) string { return r.ID }}, filtertest.TimestampOrders)
}

func typedDocumentSQLiteParity(t *testing.T, engine Engine) {
	type dimensions struct {
		W int `json:"w"`
		H int `json:"h"`
	}
	type document struct {
		Dims     dimensions            `json:"dims"`
		Optional *dimensions           `json:"optional,omitempty"`
		Label    string                `json:"label,omitempty"`
		ByName   map[string]dimensions `json:"by_name"`
		Labels   map[string]string     `json:"labels,omitempty"`
	}
	type row struct {
		ID  string   `json:"id,omitempty" db:"id"`
		Doc document `json:"doc" db:"doc" quarry:"patch"`
	}
	p, err := quarry.New[row](providertest.Compile(filter.SQLiteDialect{}), "rows")
	require.NoError(t, err)
	for _, tc := range []struct {
		name, body string
		merge      bool
	}{
		{"replacement canonicalizes missing fields", `[{"op":"replace","path":"/doc","value":{"dims":{"w":9}}}]`, false},
		{"partial nested merge preserves sibling", `{"doc":{"dims":{"w":9}}}`, true},
		{"nullable complete creation", `{"doc":{"optional":{"w":9,"h":0}}}`, true},
		{"omitted member deletion", `{"doc":{"label":null}}`, true},
		{"typed map complete insertion", `{"doc":{"by_name":{"new":{"w":9,"h":0}}}}`, true},
		{"omitted map safe removal and insertion", `{"doc":{"labels":{"old":null,"new":"value"}}}`, true},
		{"omitted map canonical replacement", `[{"op":"replace","path":"/doc","value":{"dims":{"w":9},"labels":{}}}]`, false},
		{"typed map deletion", `{"doc":{"by_name":{"old":null}}}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := sqlBackendOf(engine).db(t)
			ctx := t.Context()
			_, err := db.ExecContext(ctx, `CREATE TABLE docs (doc TEXT NOT NULL)`)
			require.NoError(t, err)
			initial := row{Doc: document{Dims: dimensions{W: 2, H: 7}, Label: "old", Labels: map[string]string{"old": "value"}, ByName: map[string]dimensions{"old": {W: 3, H: 4}}}}
			start, err := json.Marshal(initial.Doc)
			require.NoError(t, err)
			_, err = db.ExecContext(ctx, `INSERT INTO docs (doc) VALUES (?)`, string(start))
			require.NoError(t, err)
			var parsed *patch.ParsedPatch
			if tc.merge {
				parsed, err = p.ParseMergePatch([]byte(tc.body))
			} else {
				parsed, err = p.ParsePatch([]byte(tc.body))
			}
			require.NoError(t, err)
			set, err := patch.BuildPatchSQL(parsed, filter.SQLiteDialect{})
			require.NoError(t, err)
			_, err = db.ExecContext(ctx, "UPDATE docs SET "+set.SetClause, set.Args...)
			require.NoError(t, err)
			got, err := p.ApplyValidatedPatch(parsed, initial)
			require.NoError(t, err)
			encoded, err := json.Marshal(got.Doc)
			require.NoError(t, err)
			var stored string
			require.NoError(t, db.QueryRowContext(ctx, "SELECT doc FROM docs").Scan(&stored))
			assert.JSONEq(t, string(encoded), stored, "SQL and Go agree")
		})
	}
}

type numericEntity struct {
	ID    int64          `json:"id"    db:"id"    quarry:"filter,sort"`
	Small int8           `json:"small" db:"small" quarry:"filter,patch"`
	U8    uint8          `json:"u8"    db:"u8"    quarry:"filter,patch"`
	PU64  *uint64        `json:"pu64"  db:"pu64"  quarry:"patch"`
	PI    *int           `json:"pi"    db:"pi"    quarry:"patch"`
	Big   int64          `json:"big"   db:"big"   quarry:"filter,patch" patch_ops:"replace,test"`
	Ratio float32        `json:"ratio" db:"ratio" quarry:"patch"`
	Meta  map[string]any `json:"meta"  db:"meta"  quarry:"patch"`
}

// An integer beyond float64's exact range reaches the database as the
// client sent it: a patch binds and stores 2^53+1 itself, and a filter on it
// selects that row, not its float64 neighbour, on every ingress.
func exactIntegers(t *testing.T, engine Engine) {
	runOn(t, engine, runExactIntegers)
}

func runExactIntegers(t *testing.T, b sqlBackend) {
	// setup is the resource on a fresh database whose rows 1 to 3 hold 2^53
	// and its two neighbours above.
	setup := func(t *testing.T) (*quarry.Resource[numericEntity], *sql.DB) {
		t.Helper()
		p, db := b.open(t)
		integer := func(name string) sqlColumn {
			integer := column[int64](name).required()
			return integer
		}
		b.load(t, db, sqlTable{name: "numeric_entities", key: []string{"id"}, columns: []sqlColumn{
			integer("id"), integer("small"), integer("u8"), integer("big"), column[float32]("ratio").required(),
		}}, [][]any{{1, 0, 0, int64(9007199254740992), 0}, {2, 0, 0, int64(9007199254740993), 0}, {3, 0, 0, int64(9007199254740994), 0}})
		r, err := quarry.New[numericEntity](p, "numeric_entities")
		require.NoError(t, err)
		return r, db
	}

	t.Run("a patch stores the integer it was sent", func(t *testing.T) {
		r, db := setup(t)
		parsed, err := r.ParseMergePatch([]byte(`{"big": 9007199254740993}`))
		require.NoError(t, err)
		if b.engine == Memory {
			res, err := applyUpdate(t, r, false, parsed, quarry.ByID(1), quarry.Scope{})
			require.NoError(t, err)
			require.Len(t, res.Changed, 1)
			assert.Equal(t, int64(9007199254740993), res.Changed[0].Big)
		} else {
			typed := patchDialectOn(t, b, db)
			res, err := patch.BuildPatchSQL(parsed, typed, patch.WithTable("numeric_entities"))
			require.NoError(t, err)
			// PostgreSQL and CockroachDB bind the integer's text, SQLite
			// the integer.
			bound := any(int64(9007199254740993))
			if b.postgresFamily() {
				bound = "9007199254740993"
			}
			require.Equal(t, []any{bound}, res.Args)
			_, err = db.ExecContext(t.Context(), "UPDATE numeric_entities SET "+res.SetClause+" WHERE id = 1", res.Args...)
			require.NoError(t, err)
		}
		stored := map[int64]int64{}
		for _, row := range b.tableRows(t, db, "numeric_entities", "id", "big") {
			stored[asInt64(t, row[0])] = asInt64(t, row[1])
		}
		assert.Equal(t, int64(9007199254740993), stored[1])
	})

	r, db := setup(t)
	ingresses := map[string]func() (*filter.FilterAST, error){
		"json eq": func() (*filter.FilterAST, error) {
			f, err := r.ParseFilter(`{"big": 9007199254740993}`)
			if err != nil {
				return nil, err
			}
			ast := f.AST()
			return ast, nil
		},
		"json in": func() (*filter.FilterAST, error) {
			f, err := r.ParseFilter(`{"big": {"$in": [9007199254740993]}}`)
			if err != nil {
				return nil, err
			}
			ast := f.AST()
			return ast, nil
		},
		"typed map": func() (*filter.FilterAST, error) {
			f, err := r.ParseFilterMap(map[string]any{"big": map[string]any{"$in": []int64{9007199254740993}}})
			if err != nil {
				return nil, err
			}
			ast := f.AST()
			return ast, nil
		},
		"query params": func() (*filter.FilterAST, error) {
			qp, err := filter.NewQueryParamParser(r.FilterSchema())
			if err != nil {
				return nil, err
			}
			filterAST, err := qp.Parse(map[string][]string{"big": {"9007199254740993"}})
			return filterAST, err
		},
	}
	for name, parseFn := range ingresses {
		t.Run("a filter by "+name+" selects the exact row", func(t *testing.T) {
			ast, err := parseFn()
			require.NoError(t, err)
			ids, err := b.filterIDs(t, db, r.FilterSchema())(t, filter.NewParsedFilter(ast))
			require.NoError(t, err)
			assert.Equal(t, []string{"2"}, ids)
		})
	}
}

// wideCount is an unsigned counter and a list of them, which every backend
// stores as 64-bit signed integers: a BIGINT and a BIGINT[] on PostgreSQL,
// an INTEGER and JSON text on SQLite.
type wideCount struct {
	ID     int64    `json:"id"     db:"id"     quarry:"filter,sort"`
	Count  uint64   `json:"count"  db:"count"  quarry:"filter,sort,patch" filter_ops:"eq,in"`
	Counts []uint64 `json:"counts" db:"counts" quarry:"filter,patch" filter_ops:"contains"`
}

// An unsigned value above int64's range is one the field's Go type holds
// and no backend stores. Filtering by it is the request's E2073 and writing
// it the request's E2077, on every backend before any statement runs, never
// a database's out-of-range error, and the write changes nothing. A cursor
// bound beyond it comes from no page quarry served, since every bound is a
// stored value: E2082, the invalid cursor.
func integersBeyondStorage(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, db := b.open(t)
		table := sqlTable{name: "wide_counts", key: []string{"id"}, columns: []sqlColumn{
			column[int64]("id"), column[uint64]("count").required(), column[[]uint64]("counts").required(),
		}}
		b.load(t, db, table, [][]any{{int64(1), int64(7), []uint64{7}}})
		r, err := quarry.New[wideCount](p, "wide_counts", quarry.CustomizeSchemas(func(s quarry.Schemas) error {
			err := s.Patch.AddPath("/counts/*", &patch.PathSchema{AllowedOps: []patch.PatchOp{patch.PatchOpAdd}, DataType: core.FieldTypeAny})
			return err
		}))
		require.NoError(t, err)
		for name, body := range map[string]string{
			"eq": `{"count": 9223372036854775808}`,
			"in": `{"count": {"$in": [7, 9223372036854775808]}}`,
		} {
			t.Run(name, func(t *testing.T) {
				req, err := r.ParseList(url.Values{filter.ParamFilter: {body}})
				require.NoError(t, err, "a uint64 holds the value")
				_, err = r.List(t.Context(), req, quarry.Scope{})
				requireParseCode(t, err, filter.ECodeValueTypeMismatch)
			})
		}
		t.Run("contains", func(t *testing.T) {
			// An array's elements are read as JSON's portable integers.
			_, err := r.ParseList(url.Values{filter.ParamFilter: {`{"counts": {"$contains": [9223372036854775808]}}`}})
			requireParseCode(t, err, filter.ECodeValueTypeMismatch)
		})
		for name, write := range map[string]func() (*patch.ParsedPatch, error){
			"write": func() (*patch.ParsedPatch, error) {
				mergePatch, parseMergePatchErr := r.ParseMergePatch([]byte(`{"count": 9223372036854775808}`))
				return mergePatch, parseMergePatchErr
			},
			"array": func() (*patch.ParsedPatch, error) {
				mergePatch, parseMergePatchErr := r.ParseMergePatch([]byte(`{"counts": [7, 9223372036854775808]}`))
				return mergePatch, parseMergePatchErr
			},
			"append": func() (*patch.ParsedPatch, error) {
				rPatch, parsePatchErr := r.ParsePatch([]byte(`[{"op":"array_append","path":"/counts","value":9223372036854775808}]`))
				return rPatch, parsePatchErr
			},
			"add at the end": func() (*patch.ParsedPatch, error) {
				rPatch, parsePatchErr := r.ParsePatch([]byte(`[{"op":"add","path":"/counts/-","value":9223372036854775808}]`))
				return rPatch, parsePatchErr
			},
			"add at the end of a replaced array": func() (*patch.ParsedPatch, error) {
				rPatch, parsePatchErr := r.ParsePatch([]byte(`[{"op":"replace","path":"/counts","value":[8]},{"op":"add","path":"/counts/-","value":9223372036854775808}]`))
				return rPatch, parsePatchErr
			},
		} {
			t.Run(name, func(t *testing.T) {
				parsed, err := write()
				require.NoError(t, err, "a uint64 holds the value")
				_, err = applyUpdate(t, r, false, parsed, quarry.ByID(int64(1)), quarry.Scope{})
				requireParseCode(t, err, patch.ECodePatchValueInvalid)
				req, err := r.ParseList(url.Values{})
				require.NoError(t, err)
				page := listPage(t, r, req, quarry.Scope{})
				assert.Equal(t, []wideCount{{ID: 1, Count: 7, Counts: []uint64{7}}}, page.Items, "nothing is written")
			})
		}
		t.Run("cursor", func(t *testing.T) {
			cursor := mintCursor(t, false,
				filter.CursorField{Name: "count", Value: uint64(math.MaxInt64) + 1, Direction: filter.SortAsc},
				filter.CursorField{Name: "id", Value: int64(1), Direction: filter.SortAsc})
			req, err := r.ParseListInput(quarry.ListInput{Sort: "count", Cursor: cursor})
			require.NoError(t, err)
			_, err = r.List(t.Context(), req, quarry.Scope{})
			requireParseCode(t, err, filter.ECodeInvalidCursor)
		})
	})
}
