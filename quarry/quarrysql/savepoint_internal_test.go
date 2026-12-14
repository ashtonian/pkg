//go:build unit

package quarrysql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"testing"

	"github.com/ashtonian/pkg/quarry/internal/providertest"
	"github.com/ashtonian/pkg/quarry/internal/sqlexec"
)

// A write in a transaction takes the savepoint every transport takes, and
// sends what pgxconn's does at each of its stages.
func TestOpenTx_SavepointStages(t *testing.T) {
	providertest.SavepointStages(t, savepoint, func(exec providertest.Exec) sqlexec.Conn {
		tx := openTx{q: execQuerier{exec: exec}}
		return tx
	})
}

// execQuerier is a transaction whose ExecContext runs exec; a savepoint
// queries nothing.
type execQuerier struct {
	exec providertest.Exec
}

func (e execQuerier) ExecContext(ctx context.Context, query string, _ ...any) (sql.Result, error) {
	err := e.exec(ctx, query)
	return driver.RowsAffected(0), err
}

func (execQuerier) QueryContext(context.Context, string, ...any) (*sql.Rows, error) {
	err := errors.New("execQuerier: a savepoint queries nothing")
	return nil, err
}
