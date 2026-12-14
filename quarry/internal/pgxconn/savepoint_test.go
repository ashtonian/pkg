//go:build unit

package pgxconn

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ashtonian/pkg/quarry/internal/providertest"
	"github.com/ashtonian/pkg/quarry/internal/sqlexec"
)

// A write in a transaction takes the savepoint every transport takes, and
// sends what quarrysql's does at each of its stages.
func TestTransaction_SavepointStages(t *testing.T) {
	const savepoint = "quarrypgx_update"
	providertest.SavepointStages(t, savepoint, func(exec providertest.Exec) sqlexec.Conn {
		tx := transaction{tx: execTx{exec: exec}, savepoint: savepoint}
		return tx
	})
}

// execTx is a pgx transaction whose Exec runs exec; a savepoint uses
// nothing else of it.
type execTx struct {
	pgx.Tx
	exec providertest.Exec
}

func (e execTx) Exec(ctx context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	err := e.exec(ctx, sql)
	return pgconn.CommandTag{}, err
}
