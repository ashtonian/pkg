//go:build unit

package filter_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/filter"
)

// planRows is a result of one text column per row, as EXPLAIN (FORMAT
// JSON) returns its plan.
type planRows struct {
	plans []string
	err   error
	next  int
}

func (r *planRows) Next() bool {
	if r.next >= len(r.plans) {
		return false
	}
	r.next++
	return true
}

func (r *planRows) Scan(dest ...any) error {
	text, ok := dest[0].(*string)
	if !ok {
		err := errors.New("planRows scans into a *string only")
		return err
	}
	*text = r.plans[r.next-1]
	return nil
}

func (r *planRows) Err() error { return r.err }

// The estimate is the top node's Plan Rows, rounded; a plan without one,
// or no plan, is an error rather than a zero total.
func TestScanEstimate(t *testing.T) {
	failed := errors.New("connection reset")
	for _, tt := range []struct {
		name    string
		rows    *planRows
		want    int64
		wantErr string
	}{
		{name: "top node", rows: &planRows{plans: []string{`[{"Plan":{"Node Type":"Seq Scan","Plan Rows":19320,"Plans":[{"Plan Rows":7}]}}]`}}, want: 19320},
		{name: "rounded", rows: &planRows{plans: []string{`[{"Plan":{"Plan Rows":2.5}}]`}}, want: 3},
		{name: "no rows estimated", rows: &planRows{plans: []string{`[{"Plan":{"Plan Rows":0}}]`}}, want: 0},
		{name: "no plan row", rows: &planRows{}, wantErr: "the plan holds no row estimate"},
		{name: "the rows' error", rows: &planRows{err: failed}, wantErr: "connection reset"},
		{name: "empty plan", rows: &planRows{plans: []string{`[]`}}, wantErr: "the plan holds no row estimate"},
		{name: "no Plan node", rows: &planRows{plans: []string{`[{"Planning Time":0.1}]`}}, wantErr: "the plan holds no row estimate"},
		{name: "no Plan Rows", rows: &planRows{plans: []string{`[{"Plan":{"Node Type":"Result"}}]`}}, wantErr: "the plan holds no row estimate"},
		{name: "negative", rows: &planRows{plans: []string{`[{"Plan":{"Plan Rows":-1}}]`}}, wantErr: "the plan holds no row estimate: -1 rows"},
		{name: "past int64", rows: &planRows{plans: []string{`[{"Plan":{"Plan Rows":1e19}}]`}}, wantErr: "the plan holds no row estimate"},
		{name: "a text plan", rows: &planRows{plans: []string{`Seq Scan on items  (cost=0.00..1.01 rows=1 width=4)`}}, wantErr: "decoding the row estimate's plan"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := filter.ScanEstimate(tt.rows)
			if tt.wantErr != "" {
				assert.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}
