// Package cfgerr holds the errors more than one of config's packages answers
// for: the category sentinels, each declared again in the package that
// documents it, as the same value, and the error of an ended context.
//
// It imports no other package of config.
package cfgerr

import (
	"context"
	"errors"
	"fmt"
)

var (
	// ErrValidation is config.ErrValidation.
	ErrValidation = errors.New("configuration validation failed")
	// ErrSchema is config.ErrSchema.
	ErrSchema = errors.New("invalid configuration schema")
	// ErrKey is config.ErrKey.
	ErrKey = errors.New("invalid configuration key")
	// ErrApply is reload.ErrApply. It is here because config.Diagnose names
	// its category, and config does not import reload.
	ErrApply = errors.New("configuration not fully applied")
)

// Ended is why ctx ended, nil while it has not: ctx.Err(), with the cause
// [context.WithCancelCause] or a deadline's cause gave, so errors.Is reaches
// either.
func Ended(ctx context.Context) error {
	err := ctx.Err()
	if err == nil {
		return nil
	}
	cause := context.Cause(ctx)
	if !errors.Is(cause, err) {
		err = fmt.Errorf("%w: %w", err, cause)
		return err
	}
	return err
}
