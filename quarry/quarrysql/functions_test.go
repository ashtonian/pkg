//go:build unit || concurrency

package quarrysql_test

import (
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"modernc.org/sqlite"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/geo"
	"github.com/ashtonian/pkg/quarry/quarrysql"
)

func TestRegisterIsIdempotent(t *testing.T) {
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Go(func() { errs[i] = quarrysql.Register() })
	}
	wg.Wait()
	for _, err := range errs {
		assert.NoError(t, err)
	}
	assert.NoError(t, quarrysql.Register())
}

func open(t *testing.T) *sql.DB {
	t.Helper()
	require.NoError(t, quarrysql.Register())
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// constructedDriver is a sqlite.Driver of the test's own with the functions
// registered on it alone. Package-level registrations never reach a
// constructed driver, so its connections have only what RegisterOn installed.
var constructedDriver = sync.OnceValues(func() (*sqlite.Driver, error) {
	d := &sqlite.Driver{}
	err := quarrysql.RegisterOn(d)
	return d, err
})

func openOn(t *testing.T, d *sqlite.Driver) *sql.DB {
	t.Helper()
	db := sql.OpenDB(connector{driver: d, dsn: ":memory:"})
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

type database struct {
	name string
	db   *sql.DB
}

// databases opens one in-memory database per way of installing the
// functions: Register on the "sqlite" driver, RegisterOn on a constructed one.
func databases(t *testing.T) []database {
	t.Helper()
	d, err := constructedDriver()
	require.NoError(t, err)
	values := []database{{"registered", open(t)}, {"constructed", openOn(t, d)}}
	return values
}

// Functions is the table both registrations install, under the names
// filter.SQLiteDialect calls.
func TestFunctions(t *testing.T) {
	var names []string
	for _, fn := range quarrysql.Functions() {
		names = append(names, fn.Name)
	}
	assert.Equal(t, []string{
		quarrysql.DecimalFunc, quarrysql.DecimalKeyFunc, quarrysql.DecimalFloat32Func, quarrysql.NetworkKeyFunc, quarrysql.IntervalKeyFunc,
		quarrysql.GeoNearFunc, quarrysql.GeoInBoxFunc, quarrysql.GeoCoveredByFunc, quarrysql.CanonicalFunc,
		quarrysql.FoldFunc, quarrysql.StampFunc,
	}, names)

	fns := quarrysql.Functions()
	fns[0].Name = "changed"
	assert.Equal(t, quarrysql.DecimalFunc, quarrysql.Functions()[0].Name, "Functions returns a copy")

	// A function called through the table answers as the exported function.
	got, err := quarrysql.Functions()[0].Call([]driver.Value{"1.50"})
	require.NoError(t, err)
	assert.Equal(t, "1.5", got)
}

// quarry_stamp is the later of the stamp's time and the stored stamp plus
// the step, the time for a NULL one, reading a BLOB as text; a stored
// stamp that is no RFC 3339 text and a step that is no positive INTEGER
// fail the statement.
func TestStamp(t *testing.T) {
	const at = "2026-12-01T12:00:00.000000000Z"
	for _, tc := range []struct {
		name   string
		stored driver.Value
		step   driver.Value
		want   driver.Value
		err    string
	}{
		{name: "a NULL stamp", stored: nil, step: int64(1), want: at},
		{name: "a stamp behind the time", stored: "2026-12-01T11:00:00.000000000Z", step: int64(1), want: at},
		{name: "a stamp at the time", stored: at, step: int64(1), want: "2026-12-01T12:00:00.000001000Z"},
		{name: "a BLOB stamp ahead of the time", stored: []byte("2026-12-01T13:00:00.000000000Z"), step: int64(1000), want: "2026-12-01T13:00:00.001000000Z"},
		{name: "SQLite's own text", stored: "2026-12-01 12:00:00", step: int64(1), err: "quarry_stamp: stored stamp: invalid timestamp, expected RFC 3339"},
		{name: "a zero step", stored: at, step: int64(0), err: "quarry_stamp: step 0 is not a positive number of microseconds"},
		{name: "a REAL step", stored: at, step: 1.5, err: "quarry_stamp: step 1.5 is not a positive number of microseconds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := quarrysql.Stamp(at, tc.stored, tc.step)
			if tc.err != "" {
				require.EqualError(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

// A constructed driver without RegisterOn has none of the functions.
func TestConstructedDriverNeedsRegisterOn(t *testing.T) {
	db := openOn(t, &sqlite.Driver{})
	var got any
	err := db.QueryRow("SELECT parse_decimal('1.50')").Scan(&got)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no such function: parse_decimal")
}

// When a name is already taken, RegisterOn names it and leaves the functions
// before it in the table registered and those after it not.
func TestRegisterOnNameTaken(t *testing.T) {
	d := &sqlite.Driver{}
	require.NoError(t, d.RegisterDeterministicScalarFunction(quarrysql.DecimalFloat32Func, 1,
		func(*sqlite.FunctionContext, []driver.Value) (driver.Value, error) { return "taken", nil }))

	err := quarrysql.RegisterOn(d)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "quarrysql: registering "+quarrysql.DecimalFloat32Func)

	db := openOn(t, d)
	var got any
	require.NoError(t, db.QueryRow("SELECT parse_decimal_key('1.5') IS NOT NULL").Scan(&got))
	assert.Equal(t, int64(1), got, "registered before the taken name")
	require.NoError(t, db.QueryRow("SELECT parse_decimal_float32(1)").Scan(&got))
	assert.Equal(t, "taken", got, "the taken name keeps its function")
	assert.Error(t, db.QueryRow("SELECT parse_geo_in_box(NULL, 'lat', 'lon', 0, 1, 0, 1)").Scan(&got), "after the taken name")
}

func TestDecimal(t *testing.T) {
	tests := []struct {
		name string
		expr string
		want any
	}{
		{"an integer past double precision", "parse_decimal(9007199254740993)", "9007199254740993"},
		{"decimal text of 38 digits", "parse_decimal('12345678901234567890.123456789012345678')", "12345678901234567890.123456789012345678"},
		{"text with a scale and an exponent", "parse_decimal('1.0500e1')", "10.5"},
		{"a member's number as written", `parse_decimal('{"p":9007199254740993.5}' -> '$.p')`, "9007199254740993.5"},
		{"a member's string", `parse_decimal('{"p":"9.50"}' -> '$.p')`, "9.5"},
		{"a member's string with an exponent", `parse_decimal('{"p":"1e3"}' -> '$.p')`, nil},
		{"a member of another kind", `parse_decimal('{"p":true}' -> '$.p')`, nil},
		{"a missing member", `parse_decimal('{}' -> '$.p')`, nil},
		{"text that is no number", "parse_decimal('ten')", nil},
		{"a blob of no text", "parse_decimal(x'00')", nil},
		{"a blob of decimal text", "parse_decimal(CAST('10.50' AS BLOB))", nil},
		{"a blob literal of decimal text", "parse_decimal(x'31302E3530')", nil},
		{"the key of a blob of decimal text", "parse_decimal_key(CAST('10.50' AS BLOB))", nil},
		{"NULL", "parse_decimal(NULL)", nil},
	}
	for _, d := range databases(t) {
		for _, tt := range tests {
			t.Run(d.name+"/"+tt.name, func(t *testing.T) {
				var got any
				require.NoError(t, d.db.QueryRow("SELECT "+tt.expr).Scan(&got))
				assert.Equal(t, tt.want, got)
			})
		}
	}
}

// A float32 field's REAL holds the double of its float32; the function
// keys the float32.
func TestDecimalFloat32(t *testing.T) {
	tests := []struct {
		name string
		expr string
		want any
	}{
		{"a REAL holding a float32", "(SELECT parse_decimal_float32(v) FROM f)", "0.1"},
		{"the same REAL read as a double", "(SELECT parse_decimal(v) FROM f)", "0.10000000149011612"},
		{"an integer", "parse_decimal_float32(2)", "2"},
		{"an integer past float32 precision", "parse_decimal_float32(16777217)", "16777216"},
		{"a REAL with an exponent", "parse_decimal_float32(1.5e-7)", "0.00000015"},
		{"negative zero", "parse_decimal_float32(-0.0)", "0"},
		{"a number literal", "parse_decimal_float32('2.50')", "2.5"},
		{"beyond float32's range", "parse_decimal_float32(1e39)", nil},
		{"a JSON string literal", `parse_decimal_float32('"2.5"')`, nil},
		{"text that is no number", "parse_decimal_float32('NaN')", nil},
		{"a blob of decimal text", "parse_decimal_float32(CAST('2.50' AS BLOB))", nil},
		{"NULL", "parse_decimal_float32(NULL)", nil},
	}
	for _, d := range databases(t) {
		_, err := d.db.Exec("CREATE TABLE f (v REAL)")
		require.NoError(t, err)
		_, err = d.db.Exec("INSERT INTO f VALUES (?)", float64(float32(0.1)))
		require.NoError(t, err)
		for _, tt := range tests {
			t.Run(d.name+"/"+tt.name, func(t *testing.T) {
				var got any
				require.NoError(t, d.db.QueryRow("SELECT "+tt.expr).Scan(&got))
				assert.Equal(t, tt.want, got)
			})
		}
	}
}

// The function's float32 is the one database/sql scans the same value into,
// so a float32 field's facet key names the value its rows read back as:
// a REAL at a float32 rounding midpoint, and an INTEGER a double cannot
// hold, which rounding through a double first would round twice.
func TestDecimalFloat32_IsTheScannedFloat32(t *testing.T) {
	for _, d := range databases(t) {
		for _, v := range []any{
			float64(float32(0.1)),
			1 + 0x1p-24, // between 1 and float32's next value, exactly halfway
			1 + 0x1p-24 + 0x1p-40,
			int64(16777217),            // 2^24 + 1
			int64(1152921573326323713), // 2^60 + 2^36 + 1
		} {
			t.Run(d.name, func(t *testing.T) {
				var scanned float32
				require.NoError(t, d.db.QueryRowContext(t.Context(), "SELECT ?", v).Scan(&scanned))
				var key string
				require.NoError(t, d.db.QueryRowContext(t.Context(), "SELECT parse_decimal_float32(?)", v).Scan(&key))
				want, err := core.DecimalText(scanned)
				require.NoError(t, err)
				assert.Equal(t, want, key, "%v", v)
			})
		}
	}
}

// The comparisons CAST(… AS NUMERIC) gets wrong past double precision
// (pkg#144) order exactly through the key.
func TestDecimalKeyOrdersExactly(t *testing.T) {
	for _, expr := range []string{
		"parse_decimal_key('12345678901234567.1') < parse_decimal_key('12345678901234567.2')",
		"parse_decimal_key('99999999999999999999') < parse_decimal_key('100000000000000000000')",
		`parse_decimal_key('{"a":9007199254740993.5}' -> '$.a') < parse_decimal_key('9007199254740993.6')`,
		"parse_decimal_key('-0.5') > parse_decimal_key('-0.51')",
		"parse_decimal_key('10.50') = parse_decimal_key(10.5)",
		"parse_decimal_key('ten') IS NULL",
	} {
		for _, d := range databases(t) {
			var holds bool
			require.NoError(t, d.db.QueryRow("SELECT "+expr).Scan(&holds), d.name, expr)
			assert.True(t, holds, d.name, expr)
		}
	}
}

// parse_network_key orders network values as PostgreSQL does, equal for
// two spellings of one value, NULL for NULL, and fails a statement that
// keys anything else; the corpus holds its order to PostgreSQL's on every
// value of ordertest's cases.
func TestNetworkKey(t *testing.T) {
	for _, expr := range []string{
		"parse_network_key('9.255.0.0/16') < parse_network_key('10.0.0.0/7')",
		"parse_network_key('10.0.0.128/24') < parse_network_key('10.0.0.1')",
		"parse_network_key('255.255.255.255') < parse_network_key('::/0')",
		"parse_network_key('::ffff:10.0.0.1') > parse_network_key('10.0.0.1')",
		"parse_network_key('10.0.0.1/32') = parse_network_key('10.0.0.1')",
		"parse_network_key('2001:DB8::/32') = parse_network_key('2001:db8::/32')",
		"parse_network_key(NULL) IS NULL",
	} {
		for _, d := range databases(t) {
			var holds bool
			require.NoError(t, d.db.QueryRowContext(t.Context(), "SELECT "+expr).Scan(&holds), d.name, expr)
			assert.True(t, holds, d.name, expr)
		}
	}
	for _, expr := range []string{"parse_network_key('ten')", "parse_network_key(x'0a000001')", "parse_network_key(10)"} {
		for _, d := range databases(t) {
			var got any
			err := d.db.QueryRowContext(t.Context(), "SELECT "+expr).Scan(&got)
			assert.ErrorContains(t, err, quarrysql.NetworkKeyFunc, d.name, expr)
		}
	}
}

// parse_interval_key equates intervals as PostgreSQL does, a month as 30
// days and a day as 24 hours, orders them as it does, and is NULL for NULL
// and for anything that holds no interval's ISO 8601 text. The key's bytes
// are pinned against core.IntervalKey's golden vectors.
func TestIntervalKey(t *testing.T) {
	for _, expr := range []string{
		"parse_interval_key('P1M') = parse_interval_key('P30D')",
		"parse_interval_key('P30D') = parse_interval_key('PT720H')",
		"parse_interval_key('P1DT-1H') = parse_interval_key('PT23H')",
		"parse_interval_key('P1DT-0.000001S') = parse_interval_key('PT23H59M59.999999S')",
		"parse_interval_key('P1M') < parse_interval_key('P1MT0.000001S')",
		"parse_interval_key('PT-1H') < parse_interval_key('PT0S')",
		"parse_interval_key('P-1M') < parse_interval_key('P-29D')",
		"parse_interval_key('P1Y') > parse_interval_key('P359DT23H59M59.999999S')",
		"hex(parse_interval_key('P1M')) = '800000000000001E0000000000000000'",
		"hex(parse_interval_key('PT-0.000001S')) = '7FFFFFFFFFFFFFFF000000141DD75FFF'",
		"parse_interval_key(NULL) IS NULL",
		"parse_interval_key('1 mon') IS NULL",
		"parse_interval_key('infinity') IS NULL",
		"parse_interval_key(x'01') IS NULL",
		"parse_interval_key(30) IS NULL",
	} {
		for _, d := range databases(t) {
			var holds bool
			require.NoError(t, d.db.QueryRowContext(t.Context(), "SELECT "+expr).Scan(&holds), d.name, expr)
			assert.True(t, holds, d.name, expr)
		}
	}
}

// quarry_fold lower-cases text, and a BLOB read as text, by Unicode's
// simple mapping, one code point to one, keeping each byte that is not
// UTF-8; NULL stays NULL and a number is returned as it is.
func TestFold(t *testing.T) {
	for _, expr := range []string{
		"quarry_fold('ÉCLAIR') = 'éclair'",
		"quarry_fold('İSTANBUL') = 'istanbul'",
		"quarry_fold('ΟΔΟΣ') = 'οδοσ'",
		"quarry_fold('STRAẞE') = 'straße'",
		"quarry_fold('ſ') = 'ſ'",
		"quarry_fold(x'C389') = 'é'",
		"hex(quarry_fold(x'41FF')) = '61FF'",
		"quarry_fold(NULL) IS NULL",
		"typeof(quarry_fold(10)) = 'integer' AND quarry_fold(10) = 10",
		"typeof(quarry_fold(1.5)) = 'real'",
	} {
		for _, d := range databases(t) {
			var holds bool
			require.NoError(t, d.db.QueryRowContext(t.Context(), "SELECT "+expr).Scan(&holds), d.name, expr)
			assert.True(t, holds, d.name, expr)
		}
	}
}

// parse_canonical gives two stored values of one value one form, and keeps
// a value that holds none of its kind, a BLOB included, as it is.
func TestCanonical(t *testing.T) {
	tests := []struct {
		name string
		expr string
		want any
	}{
		{"a document's members, spacing and numbers", `parse_canonical('{"b":1.50e1, "a":[1e2,-0,1.0,1e100000]}', 'document')`, `{"a":[1e2,0,10e-1,1e100000],"b":150e-1}`},
		{"a UUID in upper case", "parse_canonical('0190A5B4-7C1E-7D8A-9B2C-3D4E5F6A7B8C', 'uuid')", "0190a5b4-7c1e-7d8a-9b2c-3d4e5f6a7b8c"},
		{"a decimal's scale", "parse_canonical('1.50', 'decimal')", "1.5"},
		{"a decimal REAL", "parse_canonical(1.5, 'decimal')", "1.5"},
		{"a decimal INTEGER", "parse_canonical(2, 'decimal')", "2"},
		{"a timestamp's offset", "parse_canonical('2025-12-31T19:00:00-05:00', 'timestamp')", "2026-01-01T00:00:00.000000000Z"},
		{"an array's spacing and elements", `parse_canonical('["0190A5B4-7C1E-7D8A-9B2C-3D4E5F6A7B8C", null]', 'array:uuid')`, `["0190a5b4-7c1e-7d8a-9b2c-3d4e5f6a7b8c",null]`},
		{"text that holds no value of the kind", "parse_canonical('ten', 'uuid')", "ten"},
		{"a BLOB that holds no value of the kind", "parse_canonical(x'31', 'decimal')", []byte("1")},
		{"a BLOB of JSON text", `parse_canonical(x'7b7d', 'document')`, "{}"},
		{"NULL", "parse_canonical(NULL, 'document')", nil},
	}
	for _, d := range databases(t) {
		for _, tt := range tests {
			t.Run(d.name+"/"+tt.name, func(t *testing.T) {
				var got any
				require.NoError(t, d.db.QueryRowContext(t.Context(), "SELECT "+tt.expr).Scan(&got))
				assert.Equal(t, tt.want, got)
			})
		}
		for _, tt := range []struct{ expr, err string }{
			{"parse_canonical('x', 1)", "parse_canonical: want the comparison kind as text, got int64"},
			{"parse_canonical(NULL, 'string')", `parse_canonical: no comparison kind "string"`},
			{"parse_canonical('not json', 'document')", "parse_canonical: document: decoding the stored document: invalid character"},
			{"parse_canonical(x'7b', 'array:uuid')", "parse_canonical: array:uuid: decoding the stored document: unexpected EOF"},
		} {
			t.Run(d.name+"/"+tt.expr, func(t *testing.T) {
				var got any
				err := d.db.QueryRowContext(t.Context(), "SELECT "+tt.expr).Scan(&got)
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.err)
			})
		}
	}
}

// The geo functions read the stored point from its JSON text, as
// PostgreSQL reads (doc->>'lat')::float8, and are NULL when it is NULL.
func TestGeoFunctions(t *testing.T) {
	square := "x'" + hex.EncodeToString(geo.AppendPolygonWKB(nil, []geo.Point{{Lat: 0, Lon: 0}, {Lat: 0, Lon: 30}, {Lat: 30, Lon: 30}, {Lat: 30, Lon: 0}})) + "'"
	near := func(point string) string {
		near := "parse_geo_near(" + point + ", 'lat', 'lon', 10, 20, 1)"
		return near
	}
	tests := []struct {
		name string
		expr string
		want any
	}{
		{"near itself", near(`'{"lat":10,"lon":20}'`), int64(1)},
		{"near, members held as strings", near(`'{"lat":"10","lon":" 20 "}'`), int64(1)},
		{"near, a duplicated member read by its last value", near(`'{"lat":50,"lon":20,"lat":10}'`), int64(1)},
		{"near, a latitude beyond the pole", "parse_geo_near('{\"lat\":100,\"lon\":20}', 'lat', 'lon', 80, 20, 1)", int64(1)},
		{"not near", near(`'{"lat":10.01,"lon":20}'`), int64(0)},
		{"near on the ellipsoid along a meridian", "parse_geo_near('{\"lat\":0,\"lon\":0}', 'lat', 'lon', 1, 0, 110600)", int64(1)},
		{"not near on the ellipsoid along a meridian", "parse_geo_near('{\"lat\":0,\"lon\":0}', 'lat', 'lon', 1, 0, 110500)", int64(0)},
		{"near, a NaN member", near(`'{"lat":"NaN","lon":20}'`), int64(0)},
		{"near, declared members", "parse_geo_near('{\"y\":10,\"x\":20}', 'y', 'x', 10, 20, 1)", int64(1)},
		{"near, a missing member", near(`'{"lat":10}'`), nil},
		{"near, a null member", near(`'{"lat":null,"lon":20}'`), nil},
		{"near, a boolean member", near(`'{"lat":true,"lon":20}'`), nil},
		{"near, a member float8 refuses", near(`'{"lat":"1_0","lon":20}'`), nil},
		{"near, an array", near(`'[10,20]'`), nil},
		{"near, a NULL point", near("NULL"), nil},
		{"in a box", `parse_geo_in_box('{"lat":10,"lon":20}', 'lat', 'lon', 0, 10, 0, 20)`, int64(1)},
		{"outside a box", `parse_geo_in_box('{"lat":10,"lon":20}', 'lat', 'lon', 0, 9.5, 0, 20)`, int64(0)},
		{"in a box, a NULL point", "parse_geo_in_box(NULL, 'lat', 'lon', 0, 10, 0, 20)", nil},
		{"covered by a polygon", `parse_geo_covered_by('{"lat":10,"lon":20}', 'lat', 'lon', ` + square + ")", int64(1)},
		{"on a polygon's edge", `parse_geo_covered_by('{"lat":0,"lon":15}', 'lat', 'lon', ` + square + ")", int64(1)},
		{"outside a polygon", `parse_geo_covered_by('{"lat":31,"lon":15}', 'lat', 'lon', ` + square + ")", int64(0)},
		{"covered by a polygon, a NULL point", "parse_geo_covered_by(NULL, 'lat', 'lon', " + square + ")", nil},
	}
	dbs := databases(t)
	for _, d := range dbs {
		for _, tt := range tests {
			t.Run(d.name+"/"+tt.name, func(t *testing.T) {
				var got any
				require.NoError(t, d.db.QueryRow("SELECT "+tt.expr).Scan(&got))
				assert.Equal(t, tt.want, got)
			})
		}
	}
	for name, expr := range map[string]string{
		"a point that is not JSON":         "parse_geo_near('{', 'lat', 'lon', 1, 1, 1)",
		"a point that is a number":         "parse_geo_near(10, 'lat', 'lon', 1, 1, 1)",
		"member names that are not text":   "parse_geo_near('{}', 1, 2, 1, 1, 1)",
		"a center of text":                 "parse_geo_near('{\"lat\":1,\"lon\":1}', 'lat', 'lon', 'north', 1, 1)",
		"a box side of text":               "parse_geo_in_box('{\"lat\":1,\"lon\":1}', 'lat', 'lon', 0, 'ten', 0, 20)",
		"a polygon that is no blob":        "parse_geo_covered_by('{\"lat\":1,\"lon\":1}', 'lat', 'lon', 'square')",
		"a polygon blob of a point":        "parse_geo_covered_by('{\"lat\":1,\"lon\":1}', 'lat', 'lon', x'0101000000')",
		"a center of text, a NULL point":   "parse_geo_near(NULL, 'lat', 'lon', 'north', 1, 1)",
		"a box side of text, a NULL point": "parse_geo_in_box(NULL, 'lat', 'lon', 0, 'ten', 0, 20)",
		"a polygon of text, a NULL point":  "parse_geo_covered_by(NULL, 'lat', 'lon', 'square')",
		"a short polygon, a NULL point":    "parse_geo_covered_by(NULL, 'lat', 'lon', x'01030000000100000000000000')",
	} {
		for _, d := range dbs {
			t.Run(d.name+"/"+name, func(t *testing.T) {
				var got any
				assert.Error(t, d.db.QueryRow("SELECT "+expr).Scan(&got))
			})
		}
	}
}
