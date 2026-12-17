//go:build unit || concurrency

package quarry

import (
	"database/sql"
	"encoding/json"
	"time"
)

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
	s := [...]string{"string", "reused bytes", "ScanBytes"}[h]
	return s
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
		err := holder.ScanBytes(d.reuse(src))
		return err
	}
	scanner := dest.(sql.Scanner)
	if d.mode == asString || src == nil {
		err := scanner.Scan(src)
		return err
	}
	err := scanner.Scan(d.reuse(src))
	return err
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
	ok := r.next <= len(r.rows)
	return ok
}

func (r *docRows) Scan(dest ...any) error {
	err := r.driver.scan(r.rows[r.next-1], dest)
	return err
}

func (*docRows) Err() error { return nil }

func (*docRows) Documents([]string) []string { return nil }
