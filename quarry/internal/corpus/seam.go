//go:build integration

package corpus

import (
	"database/sql"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/sqlexec"
)

// seam is a provider a case opened (sqlBackend.openSeam), with the database
// under it: a case of a request no resource sends yet runs it through exec,
// the database's writer, or in a transaction database begins, against the
// descriptor the root package built for a resource bound to p
// (descriptor), as a resource would.
type seam struct {
	p        *quarry.Provider
	db       *sql.DB
	database *sqlexec.Database
	exec     sqlexec.Executor
	declared *declarations
	// catalog is the provider's catalog reader, nil for one that reads
	// none, and keys the key constraints it found, by table (keyConstraint).
	catalog backend.CatalogReader
	keysMu  sync.Mutex
	keys    map[string]string
}

// newSeam is the provider cfg describes, which hands every descriptor the
// root package builds to the seam (sqlexec.Config.OnBind), the database
// its requests run on, opened from cfg as the provider opens its own, and
// the handle db on it.
func newSeam(t testing.TB, cfg sqlexec.Config, db *sql.DB) *seam {
	t.Helper()
	declared := &declarations{resources: map[string]*backend.Resource{}}
	cfg.OnBind = declared.keep
	provider, err := quarry.NewProvider(cfg)
	require.NoError(t, err)
	under := sqlexec.Open(cfg)
	s := &seam{p: provider, db: db, database: under, exec: under.Writer(), declared: declared, catalog: under.Catalog(), keys: map[string]string{}}
	return s
}

// keyConstraint is the name of table's key constraint, which a write
// request a case builds carries as the root package's requests carry it
// (backend.UpdateRequest.KeyConstraint): read through the provider's
// catalog reader on the first call for table, and "" for a provider that
// reads no catalog.
func (s *seam) keyConstraint(t testing.TB, table string) string {
	t.Helper()
	s.keysMu.Lock()
	defer s.keysMu.Unlock()
	key, read := s.keys[table]
	if read || s.catalog == nil {
		return key
	}
	found, err := s.catalog.ReadCatalog(t.Context(), table, []string{table})
	require.NoError(t, err)
	for _, index := range found.Constraints[table].Unique {
		if index.Primary {
			key = index.Name
		}
	}
	s.keys[table] = key
	return key
}

// descriptor is the descriptor of the resource last declared on table: a
// resource bound to the seam's provider, or the one a relation it gained
// declared again.
func (s *seam) descriptor(t testing.TB, table string) *backend.Resource {
	t.Helper()
	desc := s.declared.of(table)
	require.NotNil(t, desc, "no resource declared %s", table)
	return desc
}

// declarations are the descriptors the root package declared, by table:
// the latest of each.
type declarations struct {
	mu        sync.Mutex
	resources map[string]*backend.Resource
}

func (d *declarations) keep(res *backend.Resource) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.resources[res.Table] = res
}

func (d *declarations) of(table string) *backend.Resource {
	d.mu.Lock()
	defer d.mu.Unlock()
	res := d.resources[table]
	return res
}
