//go:build integration

package corpus

import (
	"database/sql"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// seam is a provider a case opened (sqlBackend.openSeam), with the executor
// under it: a case of a request no resource sends yet runs it through exec
// against the descriptor the root package built for a resource bound to p
// (descriptor), as a resource would.
type seam struct {
	p        *quarry.Provider
	db       *sql.DB
	exec     backend.DB
	declared *declarations
}

// newSeam is the provider of p, a provider's backend, whose database keeps
// each descriptor the root package declares (declaring), and the handle db
// on its database.
func newSeam(t testing.TB, p backend.Provider, db *sql.DB) *seam {
	t.Helper()
	declared := &declarations{resources: map[string]*backend.Resource{}}
	exec := p.DB
	p.DB = declaring{DB: exec, declared: declared}
	provider, err := quarry.NewProvider(p)
	require.NoError(t, err)
	s := &seam{p: provider, db: db, exec: exec, declared: declared}
	return s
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

// declaring is a provider's database that keeps each descriptor the root
// package declares to it (backend.Declarer).
type declaring struct {
	backend.DB
	declared *declarations
}

func (d declaring) Declare(res *backend.Resource) {
	d.declared.keep(res)
}
