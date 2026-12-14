package exchange

import (
	"errors"
	"slices"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/core"
)

// The HTTP contract's own codes, which no store verb raises.
const (
	// ECodePreconditionFailed is a write whose If-Match names no tag of
	// the row's state (ErrPrecondition), answered 412.
	ECodePreconditionFailed = core.CodePreconditionFailed
	// ECodePreconditionRequired is a one-row write without If-Match on
	// routes that require one (RequirePreconditions), answered 428.
	ECodePreconditionRequired = core.CodePreconditionRequired
	// ECodePreferenceRefused is a preference the server does not recognise
	// or cannot apply on the route, under Prefer: handling=strict,
	// answered 400; details.tokens names them.
	ECodePreferenceRefused = core.CodePreferenceRefused
)

// ErrPrecondition matches a write refused because the row's state is not
// the one If-Match names (errors.Is): E2094, nothing written.
var ErrPrecondition error = ECodePreconditionFailed

// preconditionFailed is the E2094 of a request whose If-Match or
// If-None-Match does not hold for the target's state.
func preconditionFailed() *core.Error {
	err := core.NewError(ECodePreconditionFailed, "a precondition the request names does not hold for the target's state")
	return err
}

// preconditionRequired is the E2095 of a one-row write without If-Match
// on routes that require one.
func preconditionRequired() *core.Error {
	err := core.NewError(ECodePreconditionRequired, "this write needs If-Match naming the row's ETag", core.WithDetail("header", "If-Match"))
	return err
}

// Problem answers err when quarry codes it (quarry.Coded): every store
// refusal, a parse error, a refused precondition or preference, as the
// code's status (Status) and the problem body (client.Error), with nil.
// An E2123 sends the media types its details name (core.DetailAccept) as
// Header.Accepted; set its Method to the request's to send Accept-Patch or
// Accept-Post beside Accept, as the routes do. A
// coded server failure, whose status is 500 (E2122, a tenant on a
// resource that declares no tenancy), is answered too, and err comes back
// beside the answer for the caller to report, as a route's Serve returns
// it. Any other error, an application's own or a failure no request is to
// blame for, comes back as it is with an empty Response, for the
// application to answer; a nil err is ErrNoError, since there is nothing
// to answer. A Response with a zero Status is no answer.
func Problem(err error) (Response, error) {
	res, err := problemFor(ResponseHeader{}, err)
	return res, err
}

// ErrNoError is Problem asked to answer a nil error.
var ErrNoError = errors.New("exchange: Problem of a nil error")

// problemFor is Problem's answer sent with h.
func problemFor(h ResponseHeader, err error) (Response, error) {
	if err == nil {
		return Response{}, ErrNoError
	}
	pe, ok := quarry.Coded(err)
	if !ok {
		return Response{}, err
	}
	res := problemWith(h, pe)
	if res.Status < statusServerError {
		return res, nil
	}
	return res, err
}

// problemWith is pe's problem answer, sent with h.
func problemWith(h ResponseHeader, pe *core.Error) Response {
	status := Status(core.Code(pe.Code))
	body := client.Error{
		Code:    client.Code(pe.Code),
		Status:  status,
		Message: pe.Message,
		Path:    pe.Path,
		Index:   pe.Index,
		Details: pe.Details,
	}
	accepted, ok := pe.Details[core.DetailAccept].([]string)
	if ok && pe.Code == string(quarry.ECodeUnsupportedMediaType) {
		h.Accepted.Media = slices.Clone(accepted)
	}
	res := Response{Status: status, Header: h, Body: body}
	return res
}
