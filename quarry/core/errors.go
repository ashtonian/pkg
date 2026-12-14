package core

import (
	"fmt"
)

// The Details keys an Error carries: DetailField names the request
// field a refusal is about, DetailParameter the list parameter,
// DetailRows the rows of a batch it is about, DetailConstraint the
// unique constraint they share values of, DetailAccept the media types
// a refused body may be in, and DetailCount and DetailLimit how many of
// something the request names and the most it may.
const (
	DetailField      = "field"
	DetailParameter  = "parameter"
	DetailRows       = "rows"
	DetailConstraint = "constraint"
	DetailAccept     = "accept"
	DetailCount      = "count"
	DetailLimit      = "limit"
)

// Error is the error a request is refused with. Build one with
// NewError. Configuration errors are plain errors (see the package
// documentation).
type Error struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Path    string         `json:"path,omitempty"`
	Index   *int           `json:"index,omitempty"`   // pointer so op index 0 survives the wire
	Details map[string]any `json:"details,omitempty"` // keyed by the Detail constants
	Cause   error          `json:"-"`
}

// ErrorOption sets what an Error carries beside its code and message.
type ErrorOption func(*Error)

// NewError is the Error refusing a request with code and message, and
// what opts set: WithPath, WithIndex, WithField, WithParameter, WithDetail
// and WithCause.
func NewError(code Code, message string, opts ...ErrorOption) *Error {
	e := &Error{Code: string(code), Message: message}
	for _, opt := range opts {
		opt(e)
	}
	return e
}

// WithPath sets Path, the JSON Pointer of the patch member the error is
// about, and Details[DetailField] to the resource field its first token
// names, so the two cannot disagree. A pointer that does not parse, or
// whose first token is not valid text (CheckText), names no field; neither
// does the whole document.
func WithPath(pointer string) ErrorOption {
	errorOption := func(e *Error) {
		e.Path = pointer
		tokens, err := ParsePointer(pointer)
		failed := err != nil || len(tokens) == 0 || CheckText(tokens[0]) != nil
		if failed {
			return
		}
		e.setDetail(DetailField, tokens[0])
	}
	return errorOption
}

// WithIndex sets Index, the position of the JSON Patch operation the error
// is about.
func WithIndex(index int) ErrorOption {
	errorOption := func(e *Error) { e.Index = &index }
	return errorOption
}

// WithField sets Details[DetailField], the request field the error is
// about, as the request named it.
func WithField(name string) ErrorOption {
	errorOption := WithDetail(DetailField, name)
	return errorOption
}

// WithParameter sets Details[DetailParameter], the list parameter the error
// is about.
func WithParameter(name string) ErrorOption {
	errorOption := WithDetail(DetailParameter, name)
	return errorOption
}

// WithDetail sets Details[key].
func WithDetail(key string, value any) ErrorOption {
	errorOption := func(e *Error) { e.setDetail(key, value) }
	return errorOption
}

// WithCause sets Cause, the error Unwrap returns.
func WithCause(err error) ErrorOption {
	errorOption := func(e *Error) { e.Cause = err }
	return errorOption
}

// setDetail sets Details[key], allocating the map for the first entry so an
// error without details carries none.
func (e *Error) setDetail(key string, value any) {
	if e.Details == nil {
		e.Details = make(map[string]any, 1)
	}
	e.Details[key] = value
}

// Error implements the error interface.
func (e *Error) Error() string {
	msg := fmt.Sprintf("[%s] %s", e.Code, e.Message)
	return msg
}

// Unwrap returns the underlying cause for errors.Is/As compatibility.
func (e *Error) Unwrap() error {
	return e.Cause
}

// Is reports whether target carries the same E-code — any error with an
// ErrorCode() string method, including Code — so an Error matches its
// code's sentinel across wrap chains. An empty code matches nothing; Cause
// stays reachable through Unwrap.
func (e *Error) Is(target error) bool {
	c, ok := target.(interface{ ErrorCode() string })
	matched := ok && e.Code != "" && c.ErrorCode() == e.Code
	return matched
}

// ErrorCode returns the E-code string for middleware introspection.
func (e *Error) ErrorCode() string { return e.Code }

// ErrorMessage returns the human-readable message.
func (e *Error) ErrorMessage() string { return e.Message }

// IsErrorUserFacing reports whether the message is safe to show the caller,
// as its code's catalog row says: quarry raises an Error only for what
// the request did, so its message describes the request, never the
// database. A code outside the catalog vouches for nothing.
func (e *Error) IsErrorUserFacing() bool {
	isErrorUserFacing := Code(e.Code).IsErrorUserFacing()
	return isErrorUserFacing
}
