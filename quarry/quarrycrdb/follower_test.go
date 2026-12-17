//go:build unit

package quarrycrdb

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/sqlexec"
	"github.com/ashtonian/pkg/quarry/patch"
)

// ledgerAccount is a row of the accounts table the recording transport
// stands in for: soft-deleted, so it has a restore, and keyed by the
// client, so a create names its rows.
type ledgerAccount struct {
	ID        string     `json:"id"         db:"id"         quarry:"filter,sort"`
	Balance   int64      `json:"balance"    db:"balance"    quarry:"filter,patch"`
	DeletedAt *time.Time `json:"deleted_at" db:"deleted_at"`
}

// accountsCatalog is the catalog of the accounts table, which types the
// statements CockroachDB's dialect compiles.
type accountsCatalog struct{}

func (accountsCatalog) ReadCatalog(context.Context, backend.Request, []string) (backend.CatalogRead, error) {
	columns := core.Catalog{"accounts": {
		"id":         {Type: "text", Base: "text"},
		"balance":    {Type: "bigint", Base: "bigint"},
		"deleted_at": {Type: "timestamp with time zone", Base: "timestamp with time zone"},
	}}
	read := backend.CatalogRead{Columns: columns}
	return read, nil
}

// recording is a transport that records what the executor sends in place
// of a CockroachDB connection: each statement, and a SAVEPOINT for each
// write that enters a transaction (Transact), as pgxconn's transaction
// sends one. A read finds no rows.
type recording struct {
	sent *[]string
}

func (r recording) Send(_ context.Context, _ backend.Request, steps ...sqlexec.Step) error {
	for _, step := range steps {
		*r.sent = append(*r.sent, step.SQL)
		if step.Read != nil {
			err := step.Read(noRows{})
			if err != nil {
				return err
			}
		}
		if step.Changed != nil {
			step.Changed(0)
		}
	}
	return nil
}

func (r recording) Transact(_ context.Context, op backend.Request, _ time.Duration, apply func(sqlexec.Conn, backend.Request) error) error {
	*r.sent = append(*r.sent, "SAVEPOINT "+savepoint)
	err := apply(r, op)
	return err
}

func (r recording) Snapshot(ctx context.Context, op backend.Request, _ time.Duration, read func(sqlexec.Sender, backend.Request) ([]sqlexec.Step, error)) error {
	err := sqlexec.ReadThrough(ctx, r, op, read)
	return err
}

func (recording) Commit(context.Context) error   { return nil }
func (recording) Rollback(context.Context) error { return nil }

func (recording) Begin(context.Context, backend.Request, time.Duration) (sqlexec.Tx, error) {
	err := errors.New("recording: the test begins no transaction on the database")
	return nil, err
}

func (recording) Attempts(_ context.Context, op backend.Request, attempt func(backend.Request) (bool, error)) error {
	_, err := attempt(op)
	return err
}

// noRows is a statement's result with no rows.
type noRows struct{}

func (noRows) Next() bool                  { return false }
func (noRows) Err() error                  { return nil }
func (noRows) Documents([]string) []string { return nil }

func (noRows) Scan(...any) error {
	err := errors.New("noRows: no row to scan")
	return err
}

// followerAccounts is the accounts resource, checked, on a provider whose
// database is a recording transport, and a follower read on that
// transport the resource runs in; sent records the statements either
// sends.
func followerAccounts(t *testing.T) (scoped *quarry.Resource[ledgerAccount], sent *[]string) {
	t.Helper()
	sent = &[]string{}
	transport := recording{sent: sent}
	p, err := quarry.NewProvider(sqlexec.Config{
		Name: Name, Dialect: filter.CockroachDialect{}, DB: transport, Settle: quarry.DefaultSettleTimeout, CatalogTimeout: quarry.DefaultCatalogTimeout, Catalog: accountsCatalog{},
	})
	require.NoError(t, err)
	r, err := quarry.New[ledgerAccount](p, "accounts", quarry.DeletedColumn("deleted_at"))
	require.NoError(t, err)
	require.NoError(t, p.Check(t.Context()))
	scoped, err = r.In(followerRead(transport))
	require.NoError(t, err)
	return scoped, sent
}

// Every write in a follower read, whichever verb sends it and whether or
// not it runs in a composition of several (a create's OnConflict), is
// refused before anything is sent, not even its savepoint, as the
// capability the read lacks.
func TestFollowerRead_RefusesEveryWriteBeforeSendingAnything(t *testing.T) {
	ctx := t.Context()
	writes := []struct {
		name  string
		write func(r *quarry.Resource[ledgerAccount]) error
	}{
		{"create", func(r *quarry.Resource[ledgerAccount]) error {
			_, err := r.Create(ctx, created(t, r), quarry.Scope{})
			return err
		}},
		{"create skipping existing rows", func(r *quarry.Resource[ledgerAccount]) error {
			_, err := r.Create(ctx, created(t, r), quarry.Scope{}, quarry.OnConflict(quarry.KeyConflict, quarry.SkipExisting()))
			return err
		}},
		{"create merging into existing rows", func(r *quarry.Resource[ledgerAccount]) error {
			_, err := r.Create(ctx, created(t, r), quarry.Scope{}, quarry.OnConflict(quarry.KeyConflict, quarry.MergeExisting()))
			return err
		}},
		{"replace", func(r *quarry.Resource[ledgerAccount]) error {
			req, err := r.ParseReplace([]byte(`{"id":"a","balance":5}`))
			require.NoError(t, err)
			_, err = r.Replace(ctx, req, quarry.Key{"a"}, quarry.Scope{})
			return err
		}},
		{"update", func(r *quarry.Resource[ledgerAccount]) error {
			_, err := r.Update(ctx, balance(t, r), quarry.ByID("a"), quarry.Scope{})
			return err
		}},
		{"update batch", func(r *quarry.Resource[ledgerAccount]) error {
			rows := []quarry.RowUpdate{{Key: quarry.Key{"a"}, Patch: balance(t, r)}}
			_, err := r.UpdateBatch(ctx, rows, quarry.Scope{})
			return err
		}},
		{"soft delete", func(r *quarry.Resource[ledgerAccount]) error {
			_, err := r.Delete(ctx, quarry.ByID("a"), quarry.Scope{})
			return err
		}},
		{"hard delete", func(r *quarry.Resource[ledgerAccount]) error {
			_, err := r.Delete(ctx, quarry.ByID("a"), quarry.Scope{}, quarry.Hard())
			return err
		}},
		{"restore", func(r *quarry.Resource[ledgerAccount]) error {
			_, err := r.Restore(ctx, quarry.ByID("a"), quarry.Scope{})
			return err
		}},
	}
	for _, tt := range writes {
		t.Run(tt.name, func(t *testing.T) {
			scoped, sent := followerAccounts(t)

			err := tt.write(scoped)
			require.ErrorIs(t, err, quarry.ErrUnsupported)
			unsupported, ok := errors.AsType[*quarry.UnsupportedError](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, Name, unsupported.Provider)
			assert.Equal(t, followerReadCapability, unsupported.Capability)
			require.EqualError(t, err, "quarry: accounts: the cockroachdb provider does not support writes in a follower read")
			assert.Empty(t, *sent, "nothing is sent")
		})
	}
}

// A follower read still reads: the refusal is of writes alone.
func TestFollowerRead_Reads(t *testing.T) {
	scoped, sent := followerAccounts(t)

	page, err := scoped.List(t.Context(), nil, quarry.Scope{})
	require.NoError(t, err)
	assert.Empty(t, page.Items)
	require.Len(t, *sent, 1, "the page is read")
	assert.Contains(t, (*sent)[0], `FROM "accounts"`)
}

// created is a create of one account.
func created(t *testing.T, r *quarry.Resource[ledgerAccount]) []*quarry.CreateRequest {
	t.Helper()
	req, err := r.ParseCreate([]byte(`{"id":"a","balance":5}`))
	require.NoError(t, err)
	rows := []*quarry.CreateRequest{req}
	return rows
}

// balance is a patch of an account's balance.
func balance(t *testing.T, r *quarry.Resource[ledgerAccount]) *patch.ParsedPatch {
	t.Helper()
	p, err := r.ParseMergePatch([]byte(`{"balance":5}`))
	require.NoError(t, err)
	return p
}
