package validate

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"sync"

	"github.com/go-playground/validator/v10"

	"github.com/ashtonian/pkg/config/internal/cfgerr"
	"github.com/ashtonian/pkg/config/internal/schema"
	"github.com/ashtonian/pkg/gowalker"
)

// DefaultValidator is the validator Load uses when WithValidator sets none.
// It names fields by config key (see [schema.FieldName]). A Validate is safe for
// concurrent use and caches struct metadata, so one is shared.
var DefaultValidator = sync.OnceValue(func() *validator.Validate { //nolint:gochecknoglobals // one validator per process: it caches what it reads of each type
	v := validator.New()
	v.RegisterTagNameFunc(schema.FieldName)
	return v
})

// validatorPackage prefixes the name of every function go-playground's
// validator defines.
const validatorPackage = "github.com/go-playground/validator/v10."

// Default validates cfg with the default validator. The validator
// panics on a rule it cannot apply — min=abc, len or oneof on a kind they
// do not measure, required_if with an odd number of params, a dive or an
// unreadable tag in a struct behind a pointer, a collection or an
// interface, which [DefaultRules] leaves to the value — wherever validation
// meets it. Such a panic is the declaration's fault, not the value's, and
// is returned as an ErrSchema naming the field the validator was
// validating, by key, and carrying the validator's message. A panic raised
// in the caller's own code, such as a method a validateFn rule calls, is
// left to propagate.
func Default(ctx context.Context, cfg any) (err error) {
	// The validator calls a filter with each field's namespace as it enters
	// the field, and its own panics seldom name one: the last namespace is
	// where it was.
	var at []byte
	enter := func(ns []byte) bool {
		at = append(at[:0], ns...)
		return false
	}
	returned := false
	defer func() {
		if returned || !raisedByValidator() {
			return
		}
		r := recover()
		root := reflect.ValueOf(cfg)
		var where string
		if len(at) > 0 {
			node, _ := schema.Root(schema.DerefType(root.Type()))
			where = " at " + validationKey(root, node, string(at), string(at))
		}
		err = fmt.Errorf("validating config: %w: a validate tag of %s does not apply to its field%s: %s", cfgerr.ErrSchema, gowalker.TypeText(schema.DerefType(root.Type())), where, panicText(r))
	}()
	err = DefaultValidator().StructFilteredCtx(ctx, cfg, enter)
	returned = true
	return err
}

// raisedByValidator reports whether the panic unwinding through its caller,
// a deferred function, was raised by go-playground's own code: the first
// frame beneath the deferred call that is neither the runtime's, which
// raises a fault's panic, nor reflect's, which panics for the validator
// when it reads a value as a kind it is not.
func raisedByValidator() bool {
	pcs := make([]uintptr, 32)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs)])
	for {
		f, more := frames.Next()
		if !strings.HasPrefix(f.Function, "runtime.") && !strings.HasPrefix(f.Function, "reflect.") {
			hasPrefix := strings.HasPrefix(f.Function, validatorPackage)
			return hasPrefix
		}
		if !more {
			return false
		}
	}
}

// panicText is the message of a panic the validator raised. The validator
// panics with text it formats from a rule, its params, a type and a field's
// name, and through reflect or the runtime with an error naming a kind; an
// error of any other kind could quote the operating system's view of a
// field's value, a path, and is named by its type alone.
func panicText(r any) string {
	var re runtime.Error
	var ve *reflect.ValueError
	switch v := r.(type) {
	case string:
		return v
	case error:
		if errors.As(v, &re) || errors.As(v, &ve) {
			text := v.Error()
			return text
		}
	}
	text := fmt.Sprintf("a %T", r)
	return text
}

// RuleViolation is err, the validator's failure for cfg, as a load reports
// it: ErrValidation with err kept whole as the cause, so a wrapper's own
// sentinels and types stay reachable. The go-playground field errors found
// inside it only shape the message, each named by its key.
func RuleViolation(cfg reflect.Value, err error) error {
	summary := err.Error()
	ve, ok := errors.AsType[validator.ValidationErrors](err)
	if ok {
		summary = fieldErrorSummary(cfg, ve)
	}
	violation := &Error{
		Msg:   fmt.Sprintf("validating config: %s: %s", cfgerr.ErrValidation, summary),
		Cause: err,
	}
	return violation
}

// Error carries ErrValidation together with the validator's own
// error, whole: callers errors.As to validator.ValidationErrors for field
// details, or to whatever a WithValidator validator wraps them in.
type Error struct {
	Msg   string
	Cause error
}

func (e *Error) Error() string {
	return e.Msg
}

func (e *Error) Unwrap() []error {
	errs := []error{cfgerr.ErrValidation, e.Cause}
	return errs
}
