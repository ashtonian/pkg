//go:build unit

package exchange

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
)

type device struct {
	ID       string `json:"id"       db:"id"`
	Category string `json:"category" db:"category" quarry:"patch" enum:"a,b"`
	Name     string `json:"name"     db:"name"     quarry:"patch"`
}

// problemJSON is the problem body Problem answers err with, as JSON.
func problemJSON(t *testing.T, err error) string {
	t.Helper()
	res, unanswered := Problem(err)
	require.NoError(t, unanswered)
	body, err := json.Marshal(res.Body)
	require.NoError(t, err)
	text := string(body)
	return text
}

// A parse error anywhere in the chain is answered with its code's status
// and its members, never its cause.
func TestProblem_AnswersACodedError(t *testing.T) {
	pe := core.NewError(filter.ECodeInvalidUUID, "invalid UUID", core.WithField("ref"), core.WithCause(errors.New("hidden")))
	res, unanswered := Problem(fmt.Errorf("list devices: %w", pe))
	require.NoError(t, unanswered)
	assert.Equal(t, 400, res.Status)
	assert.Equal(t, client.Error{Code: "E2116", Status: 400, Message: "invalid UUID", Details: map[string]any{"field": "ref"}}, res.Body)
	assert.NotNil(t, res.Header, "a binding adds to the problem's header")
}

// A patch error names its member and its operation in the body, so a client
// binds it to a form field or a JSON Patch operation without reading the
// message.
func TestProblem_AnswersAPatchErrorsPathAndIndex(t *testing.T) {
	devices, err := quarry.New[device](onSQLite, "devices")
	require.NoError(t, err)

	_, err = devices.ParseMergePatch([]byte(`{"name":"n","category":"nope"}`))
	var body client.Error
	require.NoError(t, json.Unmarshal([]byte(problemJSON(t, err)), &body))
	assert.Equal(t, "/category", body.Path)

	_, err = devices.ParsePatch([]byte(`[{"op":"replace","path":"/name","value":"n"},{"op":"replace","path":"/category","value":"nope"}]`))
	body = client.Error{}
	require.NoError(t, json.Unmarshal([]byte(problemJSON(t, err)), &body))
	assert.Equal(t, "/category", body.Path)
	require.NotNil(t, body.Index)
	assert.Equal(t, 1, *body.Index)

	_, err = devices.ParsePatch([]byte(`[{"op":"replace","path":"/category","value":"nope"}]`))
	assert.Contains(t, problemJSON(t, err), `"index":0`, "the first operation is named too")
}

// A server that marshals an Error itself writes the members a problem
// does: the module has one error body.
func TestProblem_WritesWhatAnErrorMarshals(t *testing.T) {
	pe := core.NewError(core.CodePatchValueInvalid, "m",
		core.WithPath("/a/b"), core.WithIndex(2), core.WithCause(errors.New("hidden")))
	marshalled, err := json.Marshal(pe)
	require.NoError(t, err)
	answered := problemJSON(t, pe)
	assert.JSONEq(t, string(marshalled), answered)
	assert.JSONEq(t, `{"code":"E2077","message":"m","path":"/a/b","index":2,"details":{"field":"a"}}`, answered)
}

// A store's refusal is answered with what the request names and no more:
// the key or a declared constraint, and the batch row; never a reference's
// or a check's constraint, nor the store's error under it.
func TestProblem_AnswersAStoresRefusal(t *testing.T) {
	violated := func(ce *core.ConstraintError) error {
		err := &quarry.StatementError{Table: "items", Statement: "INSERT INTO items …", Err: ce}
		return err
	}
	for _, tt := range []struct {
		name string
		err  error
		want string
	}{
		{"the key", violated(&core.ConstraintError{Kind: core.ConstraintUnique, Key: true, Index: 1}),
			`{"code":"E2093","message":"a row with this key exists already","index":1,"details":{"key":true}}`},
		{"a unique constraint", violated(&core.ConstraintError{Kind: core.ConstraintUnique, Constraint: "items_sku", Index: -1}),
			`{"code":"E2093","message":"a unique constraint holds the value already","details":{"constraint":"items_sku"}}`},
		{"a reference", violated(&core.ConstraintError{Kind: core.ConstraintReference, Constraint: "items_owner_fkey", Index: -1}),
			`{"code":"E2099","message":"a reference refuses the write"}`},
		{"a check", violated(&core.ConstraintError{Kind: core.ConstraintCheck, Constraint: "items_rank_check", Index: -1}),
			`{"code":"E2100","message":"a check constraint refuses the row"}`},
		{"no row", fmt.Errorf("quarry: items: %w", quarry.ErrNotFound),
			`{"code":"E2101","message":"the scope reaches no row with this key"}`},
		{"no key", fmt.Errorf("quarry: items: %w", quarry.ErrNoSuchKey),
			`{"code":"E2101","message":"the scope reaches no row with this key"}`},
		{"too many rows", fmt.Errorf("quarry: items: %w", quarry.ErrTooManyRows),
			`{"code":"E2098","message":"the request reaches more rows than one request may"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assert.JSONEq(t, tt.want, problemJSON(t, tt.err))
		})
	}
}

// An error quarry does not code is the application's, and a nil error has
// nothing to answer.
func TestProblem_LeavesOtherErrorsToTheCaller(t *testing.T) {
	cause := errors.New("connection refused")
	res, err := Problem(fmt.Errorf("listing: %w", cause))
	require.ErrorIs(t, err, cause)
	assert.Zero(t, res.Status)
	assert.Nil(t, res.Body)

	res, err = Problem(&core.ConstraintError{Kind: core.ConstraintKind(99)})
	require.Error(t, err, "a constraint of no kind a code answers")
	assert.Zero(t, res.Status)

	res, err = Problem(nil)
	require.ErrorIs(t, err, ErrNoError)
	assert.Zero(t, res.Status)
}

// A coded server failure is answered with the catalog message alone, and
// its error comes back beside the answer for the caller to report.
func TestProblem_AnswersAServerFailureAndReturnsIt(t *testing.T) {
	failure := fmt.Errorf("quarry: widgets: %w", quarry.ErrTenantUnbound)
	res, err := Problem(failure)
	require.ErrorIs(t, err, quarry.ErrTenantUnbound)
	assert.Equal(t, 500, res.Status)
	body, ok := res.Body.(client.Error)
	require.True(t, ok, "%T", res.Body)
	assert.Equal(t, client.CodeTenantUnbound, body.Code)
	assert.Equal(t, "tenant scope unbound", body.Message, "nothing of the table or the cause")
	assert.Empty(t, body.Details)
}
