//go:build unit || integration || concurrency

// Package sqlexectest is a transport for tests of the statements a
// resource compiles without a database: NoDatabase, which sends nothing.
// The root package's own tests build their providers on it, as
// internal/providertest does for every other package's.
package sqlexectest

import (
	"context"
	"time"

	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/sqlexec"
)

// NoDatabase is a database, and a transaction on it, that answers every
// statement, begin and settle with Verdict (sqlexec.DB, sqlexec.Tx): a
// request compiles as the SQL executor compiles it, then fails where a
// statement would be sent.
type NoDatabase struct {
	Verdict error
}

func (n NoDatabase) Send(context.Context, backend.Request, ...sqlexec.Step) error {
	return n.Verdict
}

func (n NoDatabase) Transact(context.Context, backend.Request, time.Duration, func(sqlexec.Conn, backend.Request) error) error {
	return n.Verdict
}

func (n NoDatabase) Snapshot(context.Context, backend.Request, time.Duration, func(sqlexec.Sender, backend.Request) ([]sqlexec.Step, error)) error {
	return n.Verdict
}

func (n NoDatabase) Begin(context.Context, backend.Request, time.Duration) (sqlexec.Tx, error) {
	return nil, n.Verdict
}

func (n NoDatabase) Attempts(context.Context, backend.Request, func(backend.Request) (bool, error)) error {
	return n.Verdict
}

func (n NoDatabase) Commit(context.Context) error {
	return n.Verdict
}

func (n NoDatabase) Rollback(context.Context) error {
	return n.Verdict
}
