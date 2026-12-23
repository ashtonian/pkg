// Package cfgerr holds the errors more than one of config's packages answers
// for: the category sentinels, each declared again in the package that
// documents it, as the same value, the error of an ended context, and the
// error of a panic in code that reads a source.
//
// It imports no other package of config.
package cfgerr

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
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

// Recover calls read, which reads the source called source, and returns its
// error, or the panic it raised as one: a client meeting a state of its store
// it did not expect fails one load, and a reloader keeps its config. The
// stack goes to logger rather than into an error every caller prints.
func Recover(ctx context.Context, logger *slog.Logger, source string, read func() error) (err error) {
	defer func() {
		p := recover()
		if p == nil {
			return
		}
		stack := debug.Stack()
		logger.ErrorContext(ctx, "config source panicked", slog.String("source", source), slog.String("stack", string(stack)))
		err = fmt.Errorf("panicked: %v", p)
	}()
	err = read()
	return err
}
