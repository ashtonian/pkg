// Package errcontract holds the types that packages share to give their errors
// codes: the definition of a code, the interfaces an error with a code
// satisfies, and a set of sentinels for the usual kinds of failure.
//
// A package declares its codes as [CodeDef] values and makes its errors from
// them with [ErrorOf]. A program that needs more than that, such as details on
// an error or a catalog of every code it can return, implements [Builder] and
// [Store] in one place. The packages that declare codes never import that
// implementation.
//
// The package has no dependencies and keeps no state.
package errcontract

import "errors"

// Class says whether trying again can help.
type Class string

const (
	// ClassPermanent is an error that a retry does not resolve.
	ClassPermanent Class = "permanent"
	// ClassTransient is an error that a retry may resolve.
	ClassTransient Class = "transient"
	// ClassUnknown is an error whose class is not known.
	ClassUnknown Class = "unknown"
)

// defaultHTTPStatus is the status of an error whose definition has none.
const defaultHTTPStatus = 500

// CodeDef describes an error code. It is plain data: [ErrorOf] or a [Builder]
// makes an error from it.
type CodeDef struct {
	// Code identifies the error, such as "E3001". A program gives each code one
	// meaning, and clients may match on it.
	Code string
	// HTTPStatus is the HTTP status of the error, such as 404. An error made
	// from a definition without one is a 500, and a Store refuses it.
	HTTPStatus int
	// Class says whether trying again can help.
	Class Class
	// UserFacing reports whether the text of an error with this code is safe to
	// show to end users.
	UserFacing bool
	// Message is the fixed text of the code.
	Message string
	// Sentinel is an error that every error with this code matches with
	// errors.Is, such as [ErrNotFoundSentinel]. It is optional.
	Sentinel error
	// Package names the package that owns the code, for the report of a code
	// that is defined twice.
	Package string
}

// IsZero reports whether the definition has no code.
func (c CodeDef) IsZero() bool {
	isZero := c.Code == ""
	return isZero
}

// HasHTTPStatus reports whether HTTPStatus is one a response can have, 100 to
// 599. http.ResponseWriter.WriteHeader panics on 0.
func (c CodeDef) HasHTTPStatus() bool {
	hasHTTPStatus := c.HTTPStatus >= 100 && c.HTTPStatus <= 599
	return hasHTTPStatus
}

// String returns the code.
func (c CodeDef) String() string { return c.Code }

// Coder is an error with a code.
type Coder interface {
	error
	ErrorCode() string
}

// HTTPStatuser is implemented by errors that know their HTTP status.
type HTTPStatuser interface {
	ErrorHTTPStatus() int
}

// Classifier is implemented by errors that know their class.
type Classifier interface {
	ErrorClass() Class
}

// UserFacer is implemented by errors that know whether their text is safe to
// show to end users.
type UserFacer interface {
	IsErrorUserFacing() bool
}

// Messager is implemented by errors that have a message for users beside the
// text of Error.
type Messager interface {
	ErrorMessage() string
}

// Definer is implemented by errors that carry the [CodeDef] of their code. The
// definition's Message is the fixed text of the code, where [Messager] and
// Error may describe one occurrence. An error whose code came without a
// definition, such as one read from a response, returns the zero CodeDef.
type Definer interface {
	ErrorCodeDef() CodeDef
}

// APIError is everything a reader can ask of an error with a code. Methods that
// add to an error belong on the implementation's own type, since each returns
// that type for chaining.
type APIError interface {
	error
	Coder
	HTTPStatuser
	Classifier
	UserFacer
	Messager

	// Unwrap returns the errors that errors.Is and errors.As look through.
	Unwrap() []error
}

// Builder makes an [APIError] from a definition. A package that needs one takes
// it as a constructor argument, usually as an interface of its own with the one
// or two methods it calls.
type Builder interface {
	NewFromCode(def CodeDef, message string) APIError
	NewFromCodef(def CodeDef, format string, args ...any) APIError
	WrapWithCode(err error, def CodeDef, message string) APIError
	WrapWithCodef(err error, def CodeDef, format string, args ...any) APIError
}

// Store is the catalog of every code a program can return. The program fills it
// when it starts, and looks a code up when an error arrives as text, without
// the type it was made with.
type Store interface {
	// Register adds a definition. A code that is empty or already registered,
	// and a definition for which HasHTTPStatus is false, are mistakes in the
	// program: an implementation reports them when the program starts, by a
	// panic or by an error from the call that fills the store.
	Register(def CodeDef)
	// Lookup returns the definition of code, and false when there is none.
	Lookup(code string) (CodeDef, bool)
	// All returns a copy of every registered definition.
	All() []CodeDef
}

// ErrorOf returns an error with the code of def. It satisfies [Coder],
// [HTTPStatuser], [Classifier], [UserFacer], [Messager] and [Definer], and it
// is meant for the errors a package declares:
//
//	var (
//		CodeInvalidCursor = errcontract.CodeDef{Code: "E2050", HTTPStatus: 400}
//		ErrInvalidCursor  = errcontract.ErrorOf(CodeInvalidCursor)
//	)
//
// errors.Is matches it by code: it holds against any error in the chain that
// has the same code, whoever made that error. An empty code matches nothing.
// The error also unwraps to def.Sentinel.
//
// Its text is the code and def.Message, which say nothing about the occurrence.
// They may be shown even when def.UserFacing is false. The text of an error
// that wraps this one may not.
func ErrorOf(def CodeDef) error {
	err := &codeError{def: def}
	return err
}

type codeError struct {
	def CodeDef
}

func (e *codeError) Error() string {
	if e.def.Message == "" {
		return e.def.Code
	}
	text := "[" + e.def.Code + "] " + e.def.Message
	return text
}

func (e *codeError) ErrorCode() string { return e.def.Code }

func (e *codeError) ErrorHTTPStatus() int {
	if e.def.HasHTTPStatus() {
		return e.def.HTTPStatus
	}
	return defaultHTTPStatus
}

// ErrorClass returns ClassUnknown for a definition without a class, so that
// retry logic never has to interpret an empty one.
func (e *codeError) ErrorClass() Class {
	if e.def.Class == "" {
		return ClassUnknown
	}
	return e.def.Class
}

func (e *codeError) IsErrorUserFacing() bool { return e.def.UserFacing }
func (e *codeError) ErrorMessage() string    { return e.def.Message }
func (e *codeError) ErrorCodeDef() CodeDef   { return e.def }
func (e *codeError) Unwrap() error           { return e.def.Sentinel }

// Is reports whether target has the same code. A target without a code, such as
// a plain sentinel, is left to Unwrap.
func (e *codeError) Is(target error) bool {
	coder, ok := target.(Coder)
	matched := ok && e.def.Code != "" && coder.ErrorCode() == e.def.Code
	return matched
}

// The sentinels name the usual kinds of failure, so that a caller can check for
// one without knowing which package failed. errors.Is compares them by
// identity, which is why every package has to use these and not its own.
var (
	// ErrNotFoundSentinel is a resource that does not exist.
	ErrNotFoundSentinel = errors.New("not found")
	// ErrUnauthorizedSentinel is authentication that is missing or not valid.
	ErrUnauthorizedSentinel = errors.New("unauthorized")
	// ErrForbiddenSentinel is a caller without permission.
	ErrForbiddenSentinel = errors.New("forbidden")
	// ErrConflictSentinel is a request that conflicts with the resource, such as
	// a duplicate.
	ErrConflictSentinel = errors.New("conflict")
	// ErrRateLimitedSentinel is a request over a rate limit.
	ErrRateLimitedSentinel = errors.New("rate limited")
	// ErrValidationSentinel is input that is not valid.
	ErrValidationSentinel = errors.New("validation failed")
	// ErrTimeoutSentinel is an operation that ran out of time.
	ErrTimeoutSentinel = errors.New("timeout")
	// ErrUnavailableSentinel is a service that cannot be used now.
	ErrUnavailableSentinel = errors.New("unavailable")
	// ErrDependencySentinel is a change that something else depends on.
	ErrDependencySentinel = errors.New("dependency error")
	// ErrImmutableSentinel is a resource that cannot be changed.
	ErrImmutableSentinel = errors.New("immutable")
	// ErrInvalidTransitionSentinel is a change of state that is not allowed.
	ErrInvalidTransitionSentinel = errors.New("invalid transition")
)
