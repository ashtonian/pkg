package filter

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
)

// errNoEstimate is a plan that holds no row estimate.
var errNoEstimate = errors.New("the plan holds no row estimate")

// planRows is the part of an EXPLAIN (FORMAT JSON) plan the estimate
// reads: the top node's estimated rows.
type planRows struct {
	Plan *struct {
		Rows *float64 `json:"Plan Rows"`
	} `json:"Plan"`
}

// ScanEstimate reads the row estimate ListResult.EstimateSQL returns
// (Dialect.EstimateRows): the top plan node's estimated rows, rounded. The
// planner estimates from the table's statistics, so the value is never a
// count; a table never analyzed is estimated from its size on disk.
func ScanEstimate(rows Rows) (int64, error) {
	if !rows.Next() {
		err := rows.Err()
		if err != nil {
			return 0, err
		}
		err = fmt.Errorf("scanning the row estimate: %w", errNoEstimate)
		return 0, err
	}
	var raw string
	err := rows.Scan(&raw)
	if err != nil {
		err = fmt.Errorf("scanning the row estimate: %w", err)
		return 0, err
	}
	var plans []planRows
	err = json.Unmarshal([]byte(raw), &plans)
	if err != nil {
		err = fmt.Errorf("decoding the row estimate's plan: %w", err)
		return 0, err
	}
	if len(plans) == 0 || plans[0].Plan == nil || plans[0].Plan.Rows == nil {
		err = fmt.Errorf("decoding the row estimate's plan: %w", errNoEstimate)
		return 0, err
	}
	estimate := *plans[0].Plan.Rows
	if estimate < 0 || estimate >= math.MaxInt64 {
		err = fmt.Errorf("decoding the row estimate's plan: %w: %v rows", errNoEstimate, estimate)
		return 0, err
	}
	rounded := int64(math.Round(estimate))
	return rounded, nil
}
