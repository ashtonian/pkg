//go:build unit

package rowtag

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/providertest"
)

func TestDigestExcludesServerAndHiddenColumns(t *testing.T) {
	type item struct {
		ID     int64  `json:"id" db:"id"`
		Name   string `json:"name" db:"name"`
		Note   string `json:"note" db:"internal_note" quarry:"server"`
		Hidden string `json:"-" db:"hidden"`
	}
	provider := providertest.Compile(filter.SQLiteDialect{})
	items, err := quarry.New[item](provider, "items")
	require.NoError(t, err)
	digest, err := Digest(items)
	require.NoError(t, err)

	row := quarry.Row[item]{Item: item{ID: 1, Name: "first"}}
	original, err := digest.Tag(row)
	require.NoError(t, err)

	row.Item.Note = "internal"
	server, err := digest.Tag(row)
	require.NoError(t, err)
	assert.Equal(t, original, server)

	row.Item.Hidden = "hidden"
	hidden, err := digest.Tag(row)
	require.NoError(t, err)
	assert.Equal(t, server, hidden)

	row.Item.Name = "second"
	visible, err := digest.Tag(row)
	require.NoError(t, err)
	assert.NotEqual(t, hidden, visible)
}
