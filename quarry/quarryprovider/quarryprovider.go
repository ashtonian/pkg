// Package quarryprovider opens the one quarry provider an application's
// configuration names, among the providers its binary links. Each provider
// module owns its settings and how it opens (quarrysql.Config and
// quarrysql.Open, quarrypgx.Config and quarrypgx.Open); main hands Open a
// Choice for each provider it links, built from that provider's settings
// (quarrysql.Choice, quarrypgx.Choice). This package imports no provider, so a
// binary carries only the drivers of the providers it passes. The providers
// are alternatives: nothing here moves data between them or runs one beside
// another.
package quarryprovider

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/quarry"
)

// Database is an opened provider and the database under it. Each
// provider's own type (quarrysql.Database, quarrypgx.Database) also hands out
// its database handle, for the application's own SQL.
type Database interface {
	// Provider is the provider to build resources on (quarry.New).
	Provider() *quarry.Provider
	// Ping checks that the database answers, for a readiness probe.
	Ping(ctx context.Context) error
	// Close closes the database once the work on it is done.
	Close() error
}

// Choice is a provider the binary links: its name in configuration
// (quarry.Provider.Name), and how it opens from the settings it was built
// with.
type Choice struct {
	Name string
	Open func(ctx context.Context) (Database, error)
}

// Open opens the choice named name under ctx. It refuses a name no choice
// has, listing the providers the binary links, and choices that repeat a
// name or have no Open.
func Open(ctx context.Context, name string, choices ...Choice) (Database, error) {
	names := make([]string, 0, len(choices))
	var chosen *Choice
	for i, c := range choices {
		switch {
		case c.Name == "":
			err := fmt.Errorf("quarryprovider: choice %d: no name", i)
			return nil, err
		case c.Open == nil:
			err := fmt.Errorf("quarryprovider: choice %q: no Open", c.Name)
			return nil, err
		case slices.Contains(names, c.Name):
			err := fmt.Errorf("quarryprovider: choice %q: given twice", c.Name)
			return nil, err
		}
		names = append(names, c.Name)
		if c.Name == name {
			chosen = &choices[i]
		}
	}
	if len(names) == 0 {
		err := errors.New("quarryprovider: no provider to choose from")
		return nil, err
	}
	if chosen == nil {
		slices.Sort(names)
		err := fmt.Errorf("quarryprovider: provider: %q: this binary links %s", name, strings.Join(names, ", "))
		return nil, err
	}
	db, err := chosen.Open(ctx)
	if err != nil {
		return nil, err
	}
	return db, nil
}
