//go:build unit

package patch_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/patch"
)

// A request's validator closes over who is asking: the same patch passes
// for one caller and is E2077 for another, naming the operation, its error
// the cause.
func TestApplyPolicy_RequestValidatorsCloseOverTheCaller(t *testing.T) {
	errReadOnly := errors.New("a viewer writes nothing")
	writer := func(role string) patch.PatchValidator {
		validator := func(op *patch.PatchOperation) error {
			if role == "viewer" {
				return errReadOnly
			}
			return nil
		}
		return validator
	}
	body := `[{"op":"replace","path":"/tags","value":["a"]},{"op":"replace","path":"/other","value":{}}]`

	require.NoError(t, patch.ApplyPolicy(parseWrites(t, false, body), nil, writer("editor")))

	err := patch.ApplyPolicy(parseWrites(t, false, body), nil, writer("viewer"))
	requireCode(t, err, patch.ECodePatchValueInvalid.String())
	require.ErrorIs(t, err, errReadOnly)
	pe, _ := errors.AsType[*core.ParseError](err)
	require.NotNil(t, pe.Index)
	assert.Equal(t, 0, *pe.Index)
	assert.Equal(t, "/tags", pe.Path)
}

// Each operation is held to the policy's paths and values, then the
// policy's validators, then the request's, before the next operation; an
// operation the policy refuses reaches no validator.
func TestApplyPolicy_OrderOfJudgement(t *testing.T) {
	var seen []string
	record := func(name string) patch.PatchValidator {
		validator := func(op *patch.PatchOperation) error {
			seen = append(seen, name+" "+op.Path)
			return nil
		}
		return validator
	}
	pc := mustPolicy(t, patch.ForbidPaths("/doc/**"), patch.ValidateWith(record("policy")))

	err := patch.ApplyPolicy(parseWrites(t, false, `[{"op":"replace","path":"/tags","value":["a"]},{"op":"replace","path":"/other","value":{}}]`), pc, record("request"))
	require.NoError(t, err)
	assert.Equal(t, []string{"policy /tags", "request /tags", "policy /other", "request /other"}, seen)

	seen = nil
	err = patch.ApplyPolicy(parseWrites(t, false, `[{"op":"replace","path":"/doc","value":{}}]`), pc, record("request"))
	requireCode(t, err, patch.ECodePatchPolicyForbidden.String())
	assert.Empty(t, seen, "a forbidden operation reaches no validator")
}

// A nil validator is the server's mistake: a plain error, before any
// operation is judged.
func TestApplyPolicy_RefusesANilValidator(t *testing.T) {
	called := false
	first := func(*patch.PatchOperation) error {
		called = true
		return nil
	}
	err := patch.ApplyPolicy(parseWrites(t, false, `[{"op":"replace","path":"/tags","value":["a"]}]`), nil, first, nil)
	require.ErrorContains(t, err, "request validator 1 is nil")
	_, isParseError := errors.AsType[*core.ParseError](err)
	assert.False(t, isParseError)
	assert.False(t, called)
}

// The deprecated entry point is ApplyPolicy of its policy alone.
func TestApplyPatchPolicyConstraints_IsApplyPolicyOfThePolicy(t *testing.T) {
	pc := mustPolicy(t, patch.ForbidPaths("/doc/**"))
	err := patch.ApplyPatchPolicyConstraints(parseWrites(t, false, `[{"op":"replace","path":"/doc","value":{}}]`), pc, nil)
	requireCode(t, err, patch.ECodePatchPolicyForbidden.String())
	err = patch.ApplyPatchPolicyConstraints(parseWrites(t, false, `[{"op":"replace","path":"/tags","value":["a"]}]`), pc, nil)
	assert.NoError(t, err)
}
