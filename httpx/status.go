package httpx

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
)

// StatusError is the error [Get], [Query], [Post], [Put], [Patch], [Do] and
// [Delete] return for a response whose status is neither 2xx nor named by
// [WithAcceptedStatus]. The response is returned beside it, and its body
// replays what the server sent. [CheckStatus] returns one for a response the
// caller reads itself.
//
// Unwrap returns what else the body had to say: the [*Problem] it held, with
// [WithProblemErrors], or the error that kept it from being read or decoded.
// It is nil when there is neither.
type StatusError struct {
	// Method is the method of the request the response answers, which a
	// redirect can have changed from the caller's.
	Method     string
	StatusCode int
	// Status is the status line's text, such as "404 Not Found". Its reason
	// phrase is the server's, so it is untrusted.
	Status string
	// Header is a copy of the response's.
	Header http.Header

	cause error
}

// Error names the method and the status and nothing else: a URL can carry
// credentials in its query, and the body and the reason phrase are the
// server's text.
func (e *StatusError) Error() string {
	reason := http.StatusText(e.StatusCode)
	if reason == "" {
		msg := fmt.Sprintf("httpx: %s: HTTP %d", e.Method, e.StatusCode)
		return msg
	}
	msg := fmt.Sprintf("httpx: %s: HTTP %d %s", e.Method, e.StatusCode, reason)
	return msg
}

// Unwrap returns the error behind the status, if any.
func (e *StatusError) Unwrap() error { return e.cause }

// WithAcceptedStatus names statuses outside 2xx the caller handles itself,
// such as 404 for a lookup or 304 for a conditional request. A response with
// one of them returns the zero T and a nil error in place of a [*StatusError],
// also when it holds a problem document, and resp.Body replays its body.
// Repeated options add. A 2xx is always a success, so naming one, or a code
// that is no final HTTP status, is ErrInvalidConfig. DecodeResponse and
// DecodeProblem, which do not judge the status, ignore it.
func WithAcceptedStatus(codes ...int) DecodeOption {
	codes = slices.Clone(codes)
	decodeOption := func(c *decodeConfig) { c.acceptedStatuses = append(c.acceptedStatuses, codes...) }
	return decodeOption
}

// isSuccess reports whether code is a 2xx.
// CheckStatus returns nil for a response whose status is 2xx or one of
// accepted, and a [*StatusError] for any other. It is the check [Get] and its
// siblings make, for a response the caller got from an http.Client and reads
// itself: a stream, a download, a body in a format no codec has.
//
// It neither reads nor closes resp.Body, so the error holds no [*Problem]. Pass
// the response to [DecodeProblem] for that.
func CheckStatus(resp *http.Response, accepted ...int) error {
	if isSuccess(resp.StatusCode) || slices.Contains(accepted, resp.StatusCode) {
		return nil
	}
	err := newStatusError(resp.Request, resp)
	return err
}

func isSuccess(code int) bool {
	success := code >= 200 && code < 300
	return success
}

// accepts reports whether a response with this status is returned without a
// *StatusError.
func (c *decodeConfig) accepts(code int) bool {
	accepted := isSuccess(code) || slices.Contains(c.acceptedStatuses, code)
	return accepted
}

// newStatusError describes resp, the response to req. A response built by hand
// can have no request, and counts as a GET's.
func newStatusError(req *http.Request, resp *http.Response) *StatusError {
	method := http.MethodGet
	if req != nil && req.Method != "" {
		method = req.Method
	}
	statusErr := &StatusError{
		Method:     method,
		StatusCode: resp.StatusCode,
		Status:     resp.Status,
		Header:     resp.Header.Clone(),
	}
	return statusErr
}

// statusError describes the response to req, whose status the call does not
// accept and whose body is received.
func (c *decodeConfig) statusError(req *http.Request, resp *http.Response, body receivedBody) *StatusError {
	if resp.Request != nil {
		req = resp.Request
	}
	statusErr := newStatusError(req, resp)
	statusErr.cause = body.err
	if body.err != nil || !c.problemErrors || statusErr.Method == http.MethodHead {
		return statusErr
	}
	mediaType, err := c.problemMediaType(resp.Header)
	if err != nil {
		return statusErr
	}
	problem, err := parseProblem(body.data, mediaType, resp.Request)
	switch {
	case err == nil:
		statusErr.cause = problem
	case !errors.Is(err, ErrNotProblem):
		statusErr.cause = err
	}
	return statusErr
}
