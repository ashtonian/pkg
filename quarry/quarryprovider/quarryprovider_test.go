//go:build unit

package quarryprovider_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/providertest"
	"github.com/ashtonian/pkg/quarry/quarryprovider"
)

// compiled is a Database on a compile-only provider.
type compiled struct{ provider *quarry.Provider }

func (c compiled) Provider() *quarry.Provider                            { return c.provider }
func (compiled) Ping(context.Context) error                              { return nil }
func (compiled) Close() error                                            { return nil }
func (c compiled) open(context.Context) (quarryprovider.Database, error) { return c, nil }

// choice is a provider named name that opens a compile-only provider for d.
func choice(name string, d filter.Dialect) quarryprovider.Choice {
	c := quarryprovider.Choice{Name: name, Open: compiled{providertest.Compile(d)}.open}
	return c
}

func TestOpen_OpensTheNamedChoice(t *testing.T) {
	opened, err := quarryprovider.Open(t.Context(), "postgres", choice("sqlite", filter.SQLiteDialect{}), choice("postgres", filter.PostgresDialect{}))
	require.NoError(t, err)
	assert.Equal(t, "postgres", opened.Provider().Name())
}

// Open hands back the chosen provider's error as it is.
func TestOpen_ReturnsTheChoicesError(t *testing.T) {
	refused := errors.New("refused")
	failing := quarryprovider.Choice{Name: "sqlite", Open: func(context.Context) (quarryprovider.Database, error) { return nil, refused }}
	opened, err := quarryprovider.Open(t.Context(), "sqlite", failing)
	require.ErrorIs(t, err, refused)
	assert.Nil(t, opened)
}

func TestOpen_Refuses(t *testing.T) {
	for _, tc := range []struct {
		name    string
		chosen  string
		choices []quarryprovider.Choice
		want    string
	}{
		{"a name the binary does not link", "mysql", []quarryprovider.Choice{choice("sqlite", filter.SQLiteDialect{}), choice("postgres", filter.PostgresDialect{})}, `quarryprovider: provider: "mysql": this binary links postgres, sqlite`},
		{"an empty name", "", []quarryprovider.Choice{choice("sqlite", filter.SQLiteDialect{})}, `quarryprovider: provider: "": this binary links sqlite`},
		{"no choice", "sqlite", nil, "quarryprovider: no provider to choose from"},
		{"a choice given twice", "sqlite", []quarryprovider.Choice{choice("sqlite", filter.SQLiteDialect{}), choice("sqlite", filter.SQLiteDialect{})}, `quarryprovider: choice "sqlite": given twice`},
		{"a choice without a name", "sqlite", []quarryprovider.Choice{choice("", filter.SQLiteDialect{})}, "quarryprovider: choice 0: no name"},
		{"a choice without Open", "sqlite", []quarryprovider.Choice{{Name: "sqlite"}}, `quarryprovider: choice "sqlite": no Open`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opened, err := quarryprovider.Open(t.Context(), tc.chosen, tc.choices...)
			require.EqualError(t, err, tc.want)
			assert.Nil(t, opened)
		})
	}
}
