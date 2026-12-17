package quarrysql

import (
	"database/sql/driver"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"time"

	"modernc.org/sqlite"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/canonical"
	"github.com/ashtonian/pkg/quarry/internal/decimals"
	"github.com/ashtonian/pkg/quarry/internal/dialect"
	"github.com/ashtonian/pkg/quarry/internal/geo"
)

// The functions' SQL names, as filter.SQLiteDialect calls them.
const (
	DecimalFunc        = decimals.SQLiteValueFunc
	DecimalKeyFunc     = decimals.SQLiteKeyFunc
	DecimalFloat32Func = decimals.SQLiteFloat32Func
	NetworkKeyFunc     = dialect.SQLiteNetworkKeyFunc
	IntervalKeyFunc    = dialect.SQLiteIntervalKeyFunc
	GeoNearFunc        = geo.SQLiteNearFunc
	GeoInBoxFunc       = geo.SQLiteInBoxFunc
	GeoCoveredByFunc   = geo.SQLiteCoveredByFunc
	CanonicalFunc      = canonical.SQLiteFunc
	FoldFunc           = dialect.SQLiteFoldFunc
	StampFunc          = dialect.SQLiteStampFunc
)

// Function is one of the SQL functions filter.SQLiteDialect calls: the name
// it calls, the number of arguments it passes, and the implementation over
// the argument values a database/sql driver hands a scalar function. Each is
// deterministic, and a driver must register it as such for an index on it to
// be usable.
type Function struct {
	Name  string
	NArgs int
	Call  func(args []driver.Value) (driver.Value, error)
}

// functions is the table Register and RegisterOn install, in that order.
var functions = [...]Function{
	{DecimalFunc, 1, func(a []driver.Value) (driver.Value, error) {
		decimal, err := Decimal(a[0])
		return decimal, err
	}},
	{DecimalKeyFunc, 1, func(a []driver.Value) (driver.Value, error) {
		decimalKey, err := DecimalKey(a[0])
		return decimalKey, err
	}},
	{DecimalFloat32Func, 1, func(a []driver.Value) (driver.Value, error) {
		decimalFloat32, err := DecimalFloat32(a[0])
		return decimalFloat32, err
	}},
	{NetworkKeyFunc, 1, func(a []driver.Value) (driver.Value, error) {
		networkKey, err := NetworkKey(a[0])
		return networkKey, err
	}},
	{IntervalKeyFunc, 1, func(a []driver.Value) (driver.Value, error) {
		intervalKey, err := IntervalKey(a[0])
		return intervalKey, err
	}},
	{GeoNearFunc, 6, func(a []driver.Value) (driver.Value, error) {
		geoNear, err := GeoNear(a[0], a[1], a[2], a[3], a[4], a[5])
		return geoNear, err
	}},
	{GeoInBoxFunc, 7, func(a []driver.Value) (driver.Value, error) {
		geoInBox, err := GeoInBox(a[0], a[1], a[2], a[3], a[4], a[5], a[6])
		return geoInBox, err
	}},
	{GeoCoveredByFunc, 4, func(a []driver.Value) (driver.Value, error) {
		geoCoveredBy, err := GeoCoveredBy(a[0], a[1], a[2], a[3])
		return geoCoveredBy, err
	}},
	{CanonicalFunc, 2, func(a []driver.Value) (driver.Value, error) {
		v, err := Canonical(a[0], a[1])
		return v, err
	}},
	{FoldFunc, 1, func(a []driver.Value) (driver.Value, error) {
		folded := Fold(a[0])
		return folded, nil
	}},
	{StampFunc, 3, func(a []driver.Value) (driver.Value, error) {
		stamp, err := Stamp(a[0], a[1], a[2])
		return stamp, err
	}},
}

// Functions returns the table of functions Register installs, for a SQLite
// driver other than modernc.org/sqlite to register under the same names.
// Each call returns a new slice.
func Functions() []Function {
	values := slices.Clone(functions[:])
	return values
}

// Register registers parse_decimal, parse_decimal_key,
// parse_decimal_float32, parse_network_key, parse_interval_key,
// parse_geo_near, parse_geo_in_box, parse_geo_covered_by, parse_canonical,
// quarry_fold and quarry_stamp with modernc.org/sqlite, for every connection the
// "sqlite" driver opens afterwards; connections already open lack them.
// It registers once per process: later calls, from any goroutine or
// package, return the first call's result. When a name is already taken,
// the functions before it in [Functions] are registered and the rest are
// not.
func Register() error {
	err := register()
	return err
}

var register = sync.OnceValue(func() error {
	err := registerAll(sqlite.RegisterDeterministicScalarFunction)
	return err
})

// RegisterOn registers the functions on d alone, so they reach only the
// connections d opens: a driver the caller constructs and registers under
// a name of its own with sql.Register, or opens through a connector. Call
// it once per driver, before d opens its first connection. When a name is
// already taken on d, the functions before it in [Functions] are
// registered and the rest are not.
func RegisterOn(d *sqlite.Driver) error {
	err := registerAll(d.RegisterDeterministicScalarFunction)
	return err
}

type registerFunc func(name string, nArgs int32, call func(*sqlite.FunctionContext, []driver.Value) (driver.Value, error)) error

func registerAll(register registerFunc) error {
	for _, fn := range functions {
		err := register(fn.Name, int32(fn.NArgs), func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			v, err := fn.Call(args)
			return v, err
		})
		if err != nil {
			err = fmt.Errorf("quarrysql: registering %s: %w", fn.Name, err)
			return err
		}
	}
	return nil
}

// Fold is quarry_fold for one SQLite value: text, or a BLOB read as text,
// lowercased by Unicode's simple mapping (core.FoldText), the fold
// substring search applies to its query in Go. NULL stays NULL, which
// matches nothing, and a number is returned as it is: its text has no case.
// It is exported for a SQLite driver other than modernc.org/sqlite to
// register under FoldFunc.
func Fold(v driver.Value) driver.Value {
	switch x := v.(type) {
	case string:
		folded := core.FoldText(x)
		return folded
	case []byte:
		folded := core.FoldText(string(x))
		return folded
	default:
		return v
	}
}

// Stamp is quarry_stamp for one SQLite row: the later of at, the stamp's
// time, and stored, the stamp the row holds, plus stepMicros microseconds,
// in canonical text (core.StampAfter); at's for a NULL stored stamp. It
// is exported for a SQLite driver other than modernc.org/sqlite to
// register under StampFunc.
func Stamp(at, stored, stepMicros driver.Value) (driver.Value, error) {
	micros, ok := stepMicros.(int64)
	if !ok || micros <= 0 {
		err := fmt.Errorf("%s: step %v is not a positive number of microseconds", StampFunc, stepMicros)
		return nil, err
	}
	step := time.Duration(micros) * time.Microsecond
	stamp, err := core.StampAfter(at, stored, step)
	if err != nil {
		err = fmt.Errorf("%s: %w", StampFunc, err)
		return nil, err
	}
	return stamp, nil
}

// Decimal is parse_decimal for one SQLite value: its canonical decimal
// text, or nil (SQL NULL) when it holds no decimal. It is exported for a
// SQLite driver other than modernc.org/sqlite to register under
// DecimalFunc.
func Decimal(v driver.Value) (driver.Value, error) {
	text, ok := decimals.Value(v)
	if !ok {
		return nil, nil
	}
	return text, nil
}

// DecimalKey is parse_decimal_key for one SQLite value: a BLOB whose bytes
// order as the decimal does, equal for equal decimals, or nil (SQL NULL)
// when it holds no decimal. It is exported for a SQLite driver other than
// modernc.org/sqlite to register under DecimalKeyFunc.
func DecimalKey(v driver.Value) (driver.Value, error) {
	text, ok := decimals.Value(v)
	if !ok {
		return nil, nil
	}
	decimalKey := decimals.Key(text)
	return decimalKey, nil
}

// DecimalFloat32 is parse_decimal_float32 for one SQLite value: the
// canonical decimal text of the float32 it holds (an INTEGER, a REAL or TEXT
// holding a JSON number literal, rounded to float32), or nil (SQL NULL). It
// is exported for a SQLite driver other than modernc.org/sqlite to register
// under DecimalFloat32Func.
func DecimalFloat32(v driver.Value) (driver.Value, error) {
	text, ok := decimals.Float32Value(v)
	if !ok {
		return nil, nil
	}
	return text, nil
}

// NetworkKey is parse_network_key for one SQLite value: core.NetworkKey of
// the inet or cidr text it holds, a BLOB SQLite orders bytewise as
// PostgreSQL orders the values, or nil (SQL NULL) for NULL. Any other
// value, text that is no network value or a BLOB, is an error, which fails
// the statement: a network key column holds its values' text, and a key
// that read another value as NULL would order it apart from core.NetworkKey
// and PostgreSQL. It is exported for a SQLite driver other than
// modernc.org/sqlite to register under NetworkKeyFunc.
func NetworkKey(v driver.Value) (driver.Value, error) {
	if v == nil {
		return nil, nil
	}
	text, ok := v.(string)
	if !ok {
		err := fmt.Errorf("%s: want an inet or cidr value's text, got %s", NetworkKeyFunc, gowalker.TypeText(reflect.TypeOf(v)))
		return nil, err
	}
	key, err := core.NetworkKey(text)
	if err != nil {
		err = fmt.Errorf("%s: %w", NetworkKeyFunc, err)
		return nil, err
	}
	return key, nil
}

// IntervalKey is parse_interval_key for one SQLite value: core.IntervalKey
// of the interval's ISO 8601 text it holds, a BLOB equal exactly where
// PostgreSQL holds the values equal (a month as 30 days and a day as 24
// hours, so P1M, P30D and PT720H share one) and ordered bytewise as it
// orders them, or nil (SQL NULL) for NULL and for any value that holds no
// interval's text, which then equals no interval, as a filter on the
// column finds no value there. It is exported for a SQLite driver other
// than modernc.org/sqlite to register under IntervalKeyFunc.
func IntervalKey(v driver.Value) (driver.Value, error) {
	text, ok := v.(string)
	if !ok {
		return nil, nil
	}
	key, err := core.IntervalKey(text)
	if err != nil {
		// No interval: NULL, as a filter reads a value of no interval.
		return nil, nil
	}
	return key, nil
}

// Canonical is parse_canonical for one SQLite value of a column compared
// as kind, a comparison kind's name ("document", "uuid", "array:uuid", …):
// the form two values of one value share, which the change predicate of a
// SkipUnchanged update compares and a document or an array is stored in
// (canonical.Value). NULL is nil, and a scalar that holds no value of kind,
// a BLOB included, is itself. A document or array that holds no JSON value
// is an error, which fails the statement, and so is a kind that is not text
// naming a comparison kind. It is exported for a SQLite driver other than
// modernc.org/sqlite to register under CanonicalFunc.
func Canonical(v, kind driver.Value) (driver.Value, error) {
	name, ok := kind.(string)
	if !ok {
		err := fmt.Errorf("%s: want the comparison kind as text, got %s", CanonicalFunc, gowalker.TypeText(reflect.TypeOf(kind)))
		return nil, err
	}
	k, ok := canonical.ParseKind(name)
	if !ok {
		err := fmt.Errorf("%s: no comparison kind %q", CanonicalFunc, name)
		return nil, err
	}
	form, err := canonical.Value(k, v)
	if err != nil {
		err = fmt.Errorf("%s: %s: %w", CanonicalFunc, name, err)
		return nil, err
	}
	return form, nil
}

// GeoNear is parse_geo_near: 1 when the stored point lies within meters of
// (lat, lon) by the WGS 84 geodesic distance, 0 when it does not, or nil
// (SQL NULL) when the point is NULL. A stored latitude beyond a pole is
// coerced as PostGIS coerces geography. It is exported for a SQLite driver
// other than modernc.org/sqlite to register under GeoNearFunc.
func GeoNear(point, latKey, lonKey, lat, lon, meters driver.Value) (driver.Value, error) {
	operands, err := numbers(GeoNearFunc, lat, lon, meters)
	if err != nil {
		return nil, err
	}
	p, ok, err := storedPoint(GeoNearFunc, point, latKey, lonKey)
	if !ok || err != nil {
		return nil, err
	}
	geoNear := truth(geo.Near(p, geo.Point{Lat: operands[0], Lon: operands[1]}, operands[2]))
	return geoNear, nil
}

// GeoInBox is parse_geo_in_box: 1 when the stored point lies in the box or
// on its edge, 0 when it does not, or nil (SQL NULL) when the point is
// NULL. It is exported for a SQLite driver other than modernc.org/sqlite to
// register under GeoInBoxFunc.
func GeoInBox(point, latKey, lonKey, south, north, west, east driver.Value) (driver.Value, error) {
	sides, err := numbers(GeoInBoxFunc, south, north, west, east)
	if err != nil {
		return nil, err
	}
	p, ok, err := storedPoint(GeoInBoxFunc, point, latKey, lonKey)
	if !ok || err != nil {
		return nil, err
	}
	geoInBox := truth(geo.Box{South: sides[0], North: sides[1], West: sides[2], East: sides[3]}.Covers(p))
	return geoInBox, nil
}

// GeoCoveredBy is parse_geo_covered_by: 1 when the stored point lies in the
// polygon or on its boundary, 0 when it does not, or nil (SQL NULL) when the
// point is NULL. polygon is a little-endian one-ring polygon WKB. It is
// exported for a SQLite driver other than modernc.org/sqlite to register
// under GeoCoveredByFunc.
func GeoCoveredBy(point, latKey, lonKey, polygon driver.Value) (driver.Value, error) {
	wkb, isBlob := polygon.([]byte)
	if !isBlob {
		err := fmt.Errorf("%s: want the polygon as a WKB blob, got %s", GeoCoveredByFunc, gowalker.TypeText(reflect.TypeOf(polygon)))
		return nil, err
	}
	// A filter's polygon holds at most 100 points; one more closes it.
	var buf [101]geo.Point
	ring, err := geo.ReadPolygonWKB(buf[:0], wkb)
	if err != nil {
		err = fmt.Errorf("%s: %w", GeoCoveredByFunc, err)
		return nil, err
	}
	p, ok, err := storedPoint(GeoCoveredByFunc, point, latKey, lonKey)
	if !ok || err != nil {
		return nil, err
	}
	geoCoveredBy := truth(geo.CoveredBy(p, ring))
	return geoCoveredBy, nil
}

// storedPoint reads the stored point: its JSON text and member names. ok is
// false when the point is NULL.
func storedPoint(fn string, point, latKey, lonKey driver.Value) (geo.Point, bool, error) {
	lat, latOK := latKey.(string)
	lon, lonOK := lonKey.(string)
	if !latOK || !lonOK {
		err := fmt.Errorf("%s: want the point's member names as text, got %s and %s", fn, gowalker.TypeText(reflect.TypeOf(latKey)), gowalker.TypeText(reflect.TypeOf(lonKey)))
		return geo.Point{}, false, err
	}
	var text []byte
	switch v := point.(type) {
	case nil:
		return geo.Point{}, false, nil
	case string:
		text = []byte(v)
	case []byte:
		text = v
	default:
		err := fmt.Errorf("%s: want the point as JSON text, got %s", fn, gowalker.TypeText(reflect.TypeOf(point)))
		return geo.Point{}, false, err
	}
	p, ok, err := geo.ReadPointJSON(text, lat, lon)
	if err != nil {
		err = fmt.Errorf("%s: %w", fn, err)
		return geo.Point{}, false, err
	}
	return p, ok, nil
}

// numbers reads the bound operands, INTEGERs or REALs.
func numbers(fn string, vs ...driver.Value) ([]float64, error) {
	out := make([]float64, len(vs))
	for i, v := range vs {
		switch n := v.(type) {
		case float64:
			out[i] = n
		case int64:
			out[i] = float64(n)
		default:
			err := fmt.Errorf("%s: want a number for operand %d, got %s", fn, i+1, gowalker.TypeText(reflect.TypeOf(v)))
			return nil, err
		}
	}
	return out, nil
}

func truth(b bool) int64 {
	if b {
		return 1
	}
	return 0
}
