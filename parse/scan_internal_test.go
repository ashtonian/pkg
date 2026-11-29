//go:build unit

package parse

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/jsonvalue"
	"github.com/ashtonian/pkg/parse/core"
	"github.com/ashtonian/pkg/parse/filter"
	"github.com/ashtonian/pkg/parse/internal/jsonkeys"
)

type decodedJSON struct {
	Value string
	Calls int
}

var errJSONDecode = errors.New("custom JSON decoder rejected value")

func (v *decodedJSON) UnmarshalJSON(raw []byte) error {
	v.Calls++
	err := json.Unmarshal(raw, &v.Value)
	if err != nil {
		return err
	}
	if v.Value == "reject" {
		return errJSONDecode
	}
	return nil
}

// decodeHeld decodes src, a driver's value of a document column, into
// target's zero value as a row scan does: held through the driver's scan,
// then decoded.
func decodeHeld(t *testing.T, target any, src any) error {
	t.Helper()
	field := reflect.ValueOf(target).Elem()
	keys, err := jsonkeys.ValidatorFor(field.Type())
	require.NoError(t, err)
	held := heldDocument{column: &rowColumn{name: "doc", keys: keys}}
	held.point(field)
	err = held.Scan(src)
	if err != nil {
		return err
	}
	return held.decode()
}

func TestHeldDocument_DecodesOnlyPresentCanonicalDocuments(t *testing.T) {
	var value map[int]string
	require.NoError(t, decodeHeld(t, &value, `{"1":"one"}`))
	assert.Equal(t, map[int]string{1: "one"}, value)
	for _, input := range []string{`{"01":"lossy"}`, `{"1":"one","01":"collision"}`, `{"1":"one","1":"duplicate"}`, `{"2":`, `null`} {
		var value map[int]string
		require.Error(t, decodeHeld(t, &value, input), input)
	}
	var null map[int]string
	require.NoError(t, decodeHeld(t, &null, nil))
	assert.Nil(t, null)
	assert.ErrorContains(t, decodeHeld(t, &null, 7), "JSON scan source must be string or []byte, got int")
}

func TestHeldDocument_CustomDecoderAndPresence(t *testing.T) {
	var value decodedJSON
	require.NoError(t, decodeHeld(t, &value, []byte(`"accepted"`)))
	assert.Equal(t, decodedJSON{Value: "accepted", Calls: 1}, value)
	var rejected decodedJSON
	require.ErrorIs(t, decodeHeld(t, &rejected, `"reject"`), errJSONDecode)

	var raw json.RawMessage
	require.NoError(t, decodeHeld(t, &raw, `null`))
	assert.Equal(t, json.RawMessage(`null`), raw)
	var dynamic any
	require.Error(t, decodeHeld(t, &dynamic, `null`))
	var pointer *string
	require.Error(t, decodeHeld(t, &pointer, `null`))
	require.NoError(t, decodeHeld(t, &pointer, nil))
	assert.Nil(t, pointer)
}

// pgx hands a json or jsonb column's bytes, its own memory, to ScanBytes;
// the document decoded from them shares none of it.
func TestHeldDocument_ScanBytesCopiesTheDriversMemory(t *testing.T) {
	var raw json.RawMessage
	field := reflect.ValueOf(&raw).Elem()
	held := heldDocument{column: &rowColumn{name: "doc"}}
	held.point(field)
	driver := []byte(`{"a":1}`)
	require.NoError(t, held.ScanBytes(driver))
	copy(driver, `{"b":2}`)
	require.NoError(t, held.decode())
	assert.JSONEq(t, `{"a":1}`, string(raw))

	held.point(field)
	require.NoError(t, held.ScanBytes(nil))
	require.NoError(t, held.decode())
}

type scannedDocRow struct {
	ID   string          `json:"id"   db:"id"`
	Raw  json.RawMessage `json:"raw"  db:"raw"`
	Tags []string        `json:"tags" db:"tags"`
	At   time.Time       `json:"at"   db:"at"`
}

// handOver is how a fake driver hands a column's text to the scan.
type handOver int

const (
	// asString hands it over as a string, as modernc.org/sqlite does TEXT.
	asString handOver = iota
	// asReusedBytes hands it to Scan as bytes in one buffer every column
	// overwrites, which database/sql allows a driver's []byte.
	asReusedBytes
	// asScanBytes hands a document to ScanBytes in that buffer, as pgx does
	// its read buffer.
	asScanBytes
)

func (h handOver) String() string {
	return [...]string{"string", "reused bytes", "ScanBytes"}[h]
}

// bytesScanner is pgx's pgtype.BytesScanner, which pgx plans ahead of
// sql.Scanner for a json or jsonb column.
type bytesScanner interface{ ScanBytes(v []byte) error }

// fakeDriver scans rows of text into a scan's destinations: a holder's
// column handed over as mode says, through buf, which every column of
// every row reuses; a field's column as the string it is.
type fakeDriver struct {
	mode handOver
	buf  []byte
}

func newFakeDriver(mode handOver) *fakeDriver {
	driver := &fakeDriver{mode: mode, buf: make([]byte, 0, 256)}
	return driver
}

func (d *fakeDriver) scan(row []any, dest []any) error {
	for i, src := range row {
		err := d.column(src, dest[i])
		if err != nil {
			return err
		}
	}
	return nil
}

func (d *fakeDriver) column(src any, dest any) error {
	field, isField := dest.(*string)
	if isField {
		*field = src.(string)
		return nil
	}
	holder, takesBytes := dest.(bytesScanner)
	if takesBytes && d.mode == asScanBytes {
		return holder.ScanBytes(d.reuse(src))
	}
	scanner := dest.(sql.Scanner)
	if d.mode == asString || src == nil {
		return scanner.Scan(src)
	}
	return scanner.Scan(d.reuse(src))
}

// reuse copies src's text over the buffer's previous text; nil stays nil.
func (d *fakeDriver) reuse(src any) []byte {
	if src == nil {
		return nil
	}
	d.buf = append(d.buf[:0], src.(string)...)
	return d.buf
}

// clobber overwrites the whole buffer, as a driver's next read would.
func (d *fakeDriver) clobber() {
	d.buf = d.buf[:cap(d.buf)]
	for i := range d.buf {
		d.buf[i] = 'x'
	}
}

// docRows are a result the fake driver scans, of rows of text.
type docRows struct {
	driver *fakeDriver
	rows   [][]any
	next   int
}

func (r *docRows) Next() bool {
	r.next++
	return r.next <= len(r.rows)
}

func (r *docRows) Scan(dest ...any) error {
	return r.driver.scan(r.rows[r.next-1], dest)
}

func (*docRows) Err() error { return nil }

func (*docRows) Documents() []string { return nil }

// A result's rows reuse one scan's destinations and document buffers, and
// the driver reuses its own buffer, yet no row's document shares memory
// with either: every row reads as its text was after the rows after it are
// scanned and the driver's buffer is overwritten, however the driver hands
// the text over. A row whose document fails fails the result.
func TestScanRowsOver_RowsShareNoDocumentMemory(t *testing.T) {
	r := MustResource[scannedDocRow](compiling(filter.SQLiteDialect{}), "scanned_docs")
	require.Equal(t, []string{"id", "raw", "tags", "at"}, r.ColumnNames())
	at := time.Date(2026, time.January, 1, 3, 0, 0, 0, time.UTC)
	text := core.FormatTimestamp(at)
	// Longest first: a later row's shorter text would show through an
	// earlier row aliasing a buffer.
	result := [][]any{
		{"a", `{"n":1,"note":"the longest document of the result"}`, `["x","y","w"]`, text},
		{"b", `{"n":22}`, `["z"]`, text},
		{"c", nil, nil, text},
		{"d", `{"n":3}`, `[]`, text},
	}
	for _, mode := range []handOver{asString, asReusedBytes, asScanBytes} {
		t.Run(mode.String(), func(t *testing.T) {
			driver := newFakeDriver(mode)
			items, err := r.scanRowsOver(&docRows{driver: driver, rows: result}, nil, 0)
			require.NoError(t, err)
			driver.clobber()
			require.Len(t, items, 4)
			assert.JSONEq(t, `{"n":1,"note":"the longest document of the result"}`, string(items[0].Raw))
			assert.Equal(t, []string{"x", "y", "w"}, items[0].Tags)
			assert.JSONEq(t, `{"n":22}`, string(items[1].Raw))
			assert.Equal(t, []string{"z"}, items[1].Tags)
			assert.Nil(t, items[2].Raw)
			assert.Nil(t, items[2].Tags)
			assert.JSONEq(t, `{"n":3}`, string(items[3].Raw))
			assert.Equal(t, []string{}, items[3].Tags)
			for _, item := range items {
				assert.Equal(t, at, item.At)
			}
		})
	}

	failing := [][]any{{"a", `{"n":1}`, `["x"]`, text}, {"b", `{"n":`, `[]`, text}}
	items, err := r.scanRowsOver(&docRows{driver: newFakeDriver(asString), rows: failing}, nil, 0)
	require.ErrorContains(t, err, "column raw")
	assert.Nil(t, items)
}

// Scans through one RowScanner from many goroutines at once each take a
// pooled state of their own: every row reads as its own driver wrote it,
// after every goroutine's scans and with each driver's buffer overwritten.
func TestRowScanner_ConcurrentScansShareNoState(t *testing.T) {
	r := MustResource[scannedDocRow](compiling(filter.SQLiteDialect{}), "scanned_docs")
	scanner, err := r.RowScanner()
	require.NoError(t, err)
	text := core.FormatTimestamp(time.Date(2026, time.January, 1, 3, 0, 0, 0, time.UTC))
	const goroutines, rowsEach = 8, 50
	scanned := make([][]scannedDocRow, goroutines)
	failures := make([]error, goroutines)
	var wg sync.WaitGroup
	for g := range goroutines {
		wg.Go(func() {
			driver := newFakeDriver(handOver(g % 3))
			for i := range rowsEach {
				id := fmt.Sprintf("%d-%d", g, i)
				row := []any{id, fmt.Sprintf(`{"g":%d,"i":%d}`, g, i), fmt.Sprintf(`[%q]`, id), text}
				item, err := scanner.Scan(func(dest ...any) error { return driver.scan(row, dest) })
				if err != nil {
					failures[g] = err
					return
				}
				scanned[g] = append(scanned[g], item)
			}
			driver.clobber()
		})
	}
	wg.Wait()
	for g := range goroutines {
		require.NoError(t, failures[g])
		require.Len(t, scanned[g], rowsEach)
		for i, item := range scanned[g] {
			id := fmt.Sprintf("%d-%d", g, i)
			assert.Equal(t, id, item.ID)
			assert.JSONEq(t, fmt.Sprintf(`{"g":%d,"i":%d}`, g, i), string(item.Raw))
			assert.Equal(t, []string{id}, item.Tags)
		}
	}
}

type rawDocRow struct {
	ID  string          `json:"id"  db:"id"`
	Raw json.RawMessage `json:"raw" db:"raw"`
	At  time.Time       `json:"at"  db:"at"`
}

// A row scan allocates only what decoding the row's document allocates,
// and none of its destinations or holders, and a result allocated for its
// rows never grows: a result of ten times the rows, each allocated for its
// rows, allocates that decode's allocations a row more and nothing else.
// The decode's own count is measured, as encoding/json and jsonvalue make
// it.
func TestScanRowsOver_AllocatesOnlyTheRowsValues(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector's instrumentation allocates")
	}
	r := MustResource[rawDocRow](compiling(filter.SQLiteDialect{}), "raw_docs")
	decode := rawDocDecodeAllocs(t)
	var scanErr error
	allocs := func(n int) float64 {
		result := make([][]any, n)
		for i := range result {
			result[i] = rawDocText()
		}
		return testing.AllocsPerRun(20, func() {
			_, err := r.scanRowsOver(&docRows{driver: newFakeDriver(asString), rows: result}, nil, n)
			if err != nil {
				scanErr = err
			}
		})
	}
	few, many := allocs(10), allocs(100)
	require.NoError(t, scanErr)
	perRow := (many - few) / 90
	assert.LessOrEqual(t, perRow, decode, "allocations a row: %.0f for 10 rows, %.0f for 100, %.0f a decode", few, many, decode)
}

// A row scanned on its own through a RowScanner allocates only what
// decoding its document allocates: its destinations, its holders and the
// row it is scanned into come from the scanner's pool.
func TestRowScanner_AllocatesOnlyTheRowsValues(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector's instrumentation allocates, and sync.Pool drops entries at random")
	}
	r := MustResource[rawDocRow](compiling(filter.SQLiteDialect{}), "raw_docs")
	scanner, err := r.RowScanner()
	require.NoError(t, err)
	decode := rawDocDecodeAllocs(t)
	driver := newFakeDriver(asString)
	row := rawDocText()
	scanRow := func(dest ...any) error { return driver.scan(row, dest) }
	var scanErr error
	perRow := testing.AllocsPerRun(100, func() {
		_, scanErr = scanner.Scan(scanRow)
	})
	require.NoError(t, scanErr)
	assert.LessOrEqual(t, perRow, decode, "allocations a row: %.0f, %.0f a decode", perRow, decode)
}

// rawDocText is a rawDocRow's columns as SQLite's text.
func rawDocText() []any {
	at := core.FormatTimestamp(time.Date(2026, time.January, 1, 3, 0, 0, 0, time.UTC))
	row := []any{"id", `{"n":1}`, at}
	return row
}

// rawDocDecodeAllocs is the allocations decoding rawDocText's document
// into a zero field takes, as encoding/json and jsonvalue make them.
func rawDocDecodeAllocs(t *testing.T) float64 {
	t.Helper()
	doc := []byte(rawDocText()[1].(string))
	var decoded json.RawMessage
	var decodeErr error
	decode := testing.AllocsPerRun(20, func() {
		decoded = nil
		decodeErr = jsonvalue.UnmarshalPresent(doc, &decoded)
	})
	require.NoError(t, decodeErr)
	return decode
}

// A timestamp column answers in UTC, whatever location the driver's
// time.Time or the stored text names, and NULL only into a pointer.
func TestTimestampColumn_AnswersInUTC(t *testing.T) {
	at := time.Date(2026, time.January, 1, 3, 0, 0, 0, time.UTC)
	elsewhere := at.In(time.FixedZone("CST", -6*60*60))
	var value time.Time
	column := timestampColumn{target: reflect.ValueOf(&value).Elem()}
	for _, src := range []any{elsewhere, elsewhere.Format(time.RFC3339Nano), []byte(core.FormatTimestamp(at))} {
		require.NoError(t, column.Scan(src))
		assert.Equal(t, at, value, "%v", src)
		assert.Same(t, time.UTC, value.Location(), "%v", src)
	}
	require.ErrorContains(t, column.Scan(nil), "NULL into time.Time")

	var pointer *time.Time
	column = timestampColumn{target: reflect.ValueOf(&pointer).Elem()}
	require.NoError(t, column.Scan(elsewhere))
	require.NotNil(t, pointer)
	assert.Same(t, time.UTC, pointer.Location())
	require.NoError(t, column.Scan(nil))
	assert.Nil(t, pointer)
}

// textStoring is a provider's storage that holds the values of the types it
// names as text a row scan decodes, and every other value as the driver's
// own.
type textStoring map[core.FieldType]bool

func (textStoring) Name() string { return "texty" }

func (s textStoring) StoresAsText(t core.FieldType) bool { return s[t] }

// TestRowDecodeOf_DecodesOnlyTheTextItReads: a scan decodes the text a
// provider stores a timestamp, a document or an array as, leaves every
// other value to the driver where the provider stores it as its own, a
// timestamp to be put in UTC after, and refuses a provider that stores one
// of another type as text, which no decoder reads.
func TestRowDecodeOf_DecodesOnlyTheTextItReads(t *testing.T) {
	all := textStoring{core.FieldTypeTimestamp: true, core.FieldTypeObject: true, core.FieldTypeJSON: true, core.FieldTypeArray: true, core.FieldTypeInt: true, core.FieldTypeString: true}
	for _, tc := range []struct {
		name    string
		t       reflect.Type
		json    bool
		d       textStoring
		want    rowDecode
		refused bool
	}{
		{name: "a declared JSON column", t: reflect.TypeFor[string](), json: true, d: textStoring{}, want: decodeJSON},
		{name: "a timestamp stored as text", t: reflect.TypeFor[time.Time](), d: all, want: decodeTimestamp},
		{name: "a document stored as text", t: reflect.TypeFor[map[string]int](), d: all, want: decodeJSON},
		{name: "raw JSON stored as text", t: reflect.TypeFor[json.RawMessage](), d: all, want: decodeJSON},
		{name: "an array stored as text", t: reflect.TypeFor[[]string](), d: all, want: decodeJSON},
		{name: "a scanner the driver fills", t: reflect.TypeFor[core.Interval](), d: all, want: decodeDriver},
		{name: "a timestamp stored as itself", t: reflect.TypeFor[time.Time](), d: textStoring{}, want: decodeDriverUTC},
		{name: "a nullable timestamp stored as itself", t: reflect.TypeFor[*time.Time](), d: nil, want: decodeDriverUTC},
		{name: "a timestamp wrapper the driver fills", t: reflect.TypeFor[sql.NullTime](), d: textStoring{}, want: decodeDriver},
		{name: "a document stored as itself", t: reflect.TypeFor[map[string]int](), d: textStoring{}, want: decodeDriver},
		{name: "an integer stored as text", t: reflect.TypeFor[int](), d: all, refused: true},
		{name: "a string stored as text", t: reflect.TypeFor[string](), d: all, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := rowDecodeOf(tc.t, tc.json, tc.d)
			if tc.refused {
				require.ErrorContains(t, err, "provider texty stores")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}
