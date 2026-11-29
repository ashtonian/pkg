//go:build unit

package parse_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/ashtonian/pkg/parse"
	"github.com/ashtonian/pkg/parse/core"
)

// Rows declaring a database enum column (storage:"enum") as no resource
// can hold it.
type (
	enumOnInt struct {
		ID    int64 `json:"id"    db:"id"`
		Level int   `json:"level" db:"level" storage:"enum"`
	}
	enumWithoutLabels struct {
		ID    int64  `json:"id"    db:"id"`
		Level string `json:"level" db:"level" storage:"enum"`
	}
	enumListedTwice struct {
		ID    int64  `json:"id"    db:"id"`
		Level string `json:"level" db:"level" storage:"enum" enum:"low,high,low"`
	}
	enumRanged struct {
		ID    int64  `json:"id"    db:"id"`
		Level string `json:"level" db:"level" parse:"filter" filter_ops:"eq,gt" storage:"enum" enum:"low,high"`
	}
	enumOnIntTargets struct {
		ID     int64   `json:"id"     db:"id"`
		Levels []int64 `json:"levels" db:"-"  parse:"filter" relation:"ticket_levels,ticket_id,level" storage:"enum"`
	}
	enumSearched struct {
		ID    int64  `json:"id"    db:"id"`
		Level string `json:"level" db:"level" parse:"search" storage:"enum" enum:"low,high"`
	}
	enumLevel struct {
		ID    int64  `json:"id"    db:"id"`
		Level string `json:"level" db:"level" parse:"filter,sort" storage:"enum" enum:"low,high"`
	}
)

func TestDatabaseEnum_RefusesWhatItCannotDeclare(t *testing.T) {
	for name, tc := range map[string]struct {
		build func() error
		want  string
	}{
		"a field that is no string": {func() error {
			_, err := parse.NewResource[enumOnInt](onPostgres, "levels")
			return err
		}, `storage:"enum" declares a database enum column, which holds a string, not int`},
		"a relation to keys that are no strings": {func() error {
			_, err := parse.NewResource[enumOnIntTargets](onPostgres, "tickets")
			return err
		}, `storage:"enum" on a relation declares its target key's one column a database enum, which holds a string, not int`},
		"no labels": {func() error {
			_, err := parse.NewResource[enumWithoutLabels](onPostgres, "levels")
			return err
		}, `list its labels in the enum tag`},
		"a label listed twice": {func() error {
			_, err := parse.NewResource[enumListedTwice](onPostgres, "levels")
			return err
		}, `enum label "low" is listed twice`},
		"a range": {func() error {
			_, err := parse.NewResource[enumRanged](onPostgres, "levels")
			return err
		}, `operator "gt" does not apply to database enum fields`},
		"a search": {func() error {
			_, err := parse.NewResource[enumSearched](onPostgres, "levels")
			return err
		}, `a database enum field is not searchable`},
		"a column type besides it": {func() error {
			_, err := parse.NewResource[enumLevel](onPostgres, "levels", parse.ColumnType("level", core.SQLInet))
			return err
		}, `column "level" declares type inet besides storage:"enum"`},
		"a column type of enum": {func() error {
			_, err := parse.NewResource[session](onPostgres, "sessions", parse.ColumnType("id", core.SQLEnum))
			return err
		}, `a database enum column is declared by its field, with storage:"enum" and its labels in the enum tag`},
	} {
		t.Run(name, func(t *testing.T) {
			err := tc.build()
			assert.ErrorContains(t, err, tc.want)
		})
	}
}
