//go:build unit

package quarry_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
)

// A parse error is coded as itself, wherever it is in the chain. A store's
// refusal is coded by a new error that wraps it, so errors.Is and errors.As
// still find what the store returned.
func TestCoded_KeepsTheStoresError(t *testing.T) {
	pe := core.NewError(core.CodeInvalidListParam, "bad")
	coded, ok := quarry.Coded(fmt.Errorf("listing: %w", pe))
	require.True(t, ok)
	assert.Same(t, pe, coded)

	ce := &core.ConstraintError{Kind: core.ConstraintUnique, Key: true, Index: -1}
	violated := &quarry.StatementError{Table: "items", Statement: "INSERT INTO items …", Err: ce}
	for _, tt := range []struct {
		name string
		err  error
		code core.Code
	}{
		{"a violation", violated, quarry.ECodeConflict},
		{"no row", fmt.Errorf("quarry: items: %w", quarry.ErrNotFound), quarry.ECodeNotFound},
		{"too many rows", fmt.Errorf("quarry: items: %w", quarry.ErrTooManyRows), quarry.ECodeTooManyRows},
	} {
		t.Run(tt.name, func(t *testing.T) {
			refusal, isCoded := quarry.Coded(tt.err)
			require.True(t, isCoded)
			assert.Equal(t, tt.code.String(), refusal.Code)
			assert.ErrorIs(t, refusal, tt.err)
		})
	}
	coded, ok = quarry.Coded(violated)
	require.True(t, ok)
	found, isConstraint := errors.AsType[*core.ConstraintError](coded)
	require.True(t, isConstraint)
	assert.Same(t, ce, found)

	_, ok = quarry.Coded(errors.New("connection refused"))
	assert.False(t, ok, "an error the store did not refuse with is the application's")
}
