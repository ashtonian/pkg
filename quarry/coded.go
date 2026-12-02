package quarry

import (
	"errors"

	"github.com/ashtonian/pkg/quarry/core"
)

// The codes of the store's refusals, which Coded answers for the errors
// the verbs return.
const (
	// ECodeConflict is a write a unique constraint or the key refuses
	// (ErrConflict).
	ECodeConflict = core.CodeConflict
	// ECodeTooManyRows is a request that reaches more rows than its limit
	// (ErrTooManyRows) and does nothing.
	ECodeTooManyRows = core.CodeTooManyRows
	// ECodeReferenceViolated is a write a foreign key refuses: a delete a
	// relation's Restrict refuses, or a row naming a related row that does
	// not exist.
	ECodeReferenceViolated = core.CodeReferenceViolated
	// ECodeCheckViolated is a row a check constraint refuses.
	ECodeCheckViolated = core.CodeCheckViolated
	// ECodeNotFound is a key the scope reaches no row with (ErrNotFound),
	// or text no key column holds (ErrNoSuchKey).
	ECodeNotFound = core.CodeNotFound
	// ECodeTenantUnbound is a scope naming a tenant on a resource that
	// declares neither TenantColumn nor Global (ErrTenantUnbound): the
	// server's mistake, answered 500.
	ECodeTenantUnbound = core.CodeTenantUnbound
)

// Coded returns err as the coded error a client is answered with, and
// whether it has one: a *core.Error anywhere in its chain as it is;
// ErrNotFound and ErrNoSuchKey as E2101; a *ConstraintError as E2093 for
// the key or a unique constraint, E2099 for a reference and E2100 for a
// check; ErrTooManyRows as E2098; ErrTenantUnbound as E2122, the server's
// failure, with the catalog message alone. Every transport answers the
// same code for the same refusal through it. Any other error, an
// application's own among them, is not coded.
//
// A coded error discloses no more than the request names. E2101 is the
// same for a key no row has, a row outside the scope and text no key
// column holds. E2093 names the constraint (details.constraint) or the key
// (details.key) and, in a batch, the row (Index); a reference or check
// constraint is left unnamed, since the database names it and the name
// may describe the schema. The coded error wraps err, so errors.Is and
// errors.As still find the store's error under it.
func Coded(err error) (*core.Error, bool) {
	pe, ok := errors.AsType[*core.Error](err)
	if ok {
		return pe, true
	}
	ce, ok := errors.AsType[*core.ConstraintError](err)
	if ok {
		coded, known := constraintCoded(ce, err)
		return coded, known
	}
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrNoSuchKey):
		coded := core.NewError(ECodeNotFound, "the scope reaches no row with this key", core.WithCause(err))
		return coded, true
	case errors.Is(err, ErrTooManyRows):
		coded := core.NewError(ECodeTooManyRows, "the request reaches more rows than one request may", core.WithCause(err))
		return coded, true
	case errors.Is(err, ErrTenantUnbound):
		coded := core.NewError(ECodeTenantUnbound, ECodeTenantUnbound.ErrorMessage(), core.WithCause(err))
		return coded, true
	}
	return nil, false
}

// constraintCoded is the coded error of ce, a violation err carries, and
// whether ce is of a kind a code answers.
func constraintCoded(ce *core.ConstraintError, err error) (*core.Error, bool) {
	opts := []core.ErrorOption{core.WithCause(err)}
	switch {
	case ce.Key:
		opts = append(opts, core.WithDetail("key", true))
		if ce.Index >= 0 {
			opts = append(opts, core.WithIndex(ce.Index))
		}
		coded := core.NewError(ECodeConflict, "a row with this key exists already", opts...)
		return coded, true
	case ce.Kind == core.ConstraintUnique:
		if ce.Constraint != "" {
			opts = append(opts, core.WithDetail("constraint", ce.Constraint))
		}
		if ce.Index >= 0 {
			opts = append(opts, core.WithIndex(ce.Index))
		}
		coded := core.NewError(ECodeConflict, "a unique constraint holds the value already", opts...)
		return coded, true
	case ce.Kind == core.ConstraintReference:
		coded := core.NewError(ECodeReferenceViolated, "a reference refuses the write", opts...)
		return coded, true
	case ce.Kind == core.ConstraintCheck:
		coded := core.NewError(ECodeCheckViolated, "a check constraint refuses the row", opts...)
		return coded, true
	}
	return nil, false
}
