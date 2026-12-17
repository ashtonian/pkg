//go:build unit

package backend

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
)

// A statement's failure names its resource's table once, and its stage
// with the relation an include reads; a transaction's own statement names
// no table.
func TestStatementFailed(t *testing.T) {
	cause := assert.AnError
	for _, tc := range []struct {
		name, table string
		stage       core.StageName
		relation    string
		statement   string
		want        string
	}{
		{"a resource's include", "widgets", core.StageInclude, "tags", "include tags", "quarry: widgets: include tags: " + cause.Error()},
		{"a resource's page", "widgets", core.StagePage, "", "page", "quarry: widgets: page: " + cause.Error()},
		{"a transaction's own statement", "", core.StageCommit, "", "commit", "commit: " + cause.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, StatementFailed(tc.table, tc.stage, tc.relation, nil))
			err := StatementFailed(tc.table, tc.stage, tc.relation, cause)
			require.ErrorIs(t, err, cause)
			require.EqualError(t, err, tc.want)
			failed, ok := errors.AsType[*StatementError](err)
			require.True(t, ok)
			assert.Equal(t, tc.table, failed.Table)
			assert.Equal(t, tc.statement, failed.Statement)
		})
	}
}

// The failure a transaction was rolled back for is returned as it is, and
// joined to the rollback's own only when that failed too.
func TestUndone(t *testing.T) {
	cause := errors.New("the application's own")
	assert.Same(t, cause, Undone(cause, nil))

	rollback := errors.New("connection lost")
	err := Undone(cause, rollback)
	require.ErrorIs(t, err, cause)
	require.ErrorIs(t, err, rollback)
}
