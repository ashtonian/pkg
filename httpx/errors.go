package httpx

import (
	"errors"
	"fmt"
)

// ErrCircuitOpen is returned when the circuit breaker is open.
var ErrCircuitOpen = errors.New("httpx: circuit breaker is open")

// ErrAttemptTimeout is returned when the last attempt of a request outlasts
// WithAttemptTimeout.
var ErrAttemptTimeout = errors.New("httpx: attempt timeout")

// ErrLimiterTimeout is returned when acquiring a slot times out.
var ErrLimiterTimeout = errors.New("httpx: limiter acquire timeout")

// ErrResponseTooLarge is returned by the decoding helpers when a response
// body exceeds WithMaxResponseBytes.
var ErrResponseTooLarge = errors.New("httpx: response body too large to decode")

// ErrRateLimited is returned when the rate limit is exceeded.
var ErrRateLimited = errors.New("httpx: rate limit exceeded")

// ErrAuthRefresh is returned when token refresh fails.
var ErrAuthRefresh = errors.New("httpx: auth token refresh failed")

// ErrNoCodec is returned when the call has no codec for the response
// content type, or when a response has a body and names no usable type.
var ErrNoCodec = errors.New("httpx: no codec for content type")

// ErrInvalidConfig is wrapped by every construction-time validation
// failure returned from NewClient, NewStandard, NewBaseTransport and the
// New*Transport constructors.
var ErrInvalidConfig = errInvalidConfig

// errInvalidConfig is the error every invalid option wraps.
var errInvalidConfig = errors.New("httpx: invalid configuration")

// invalidConfig builds an error that matches errInvalidConfig.
func invalidConfig(format string, args ...any) error {
	err := fmt.Errorf("%w: %s", errInvalidConfig, fmt.Sprintf(format, args...))
	return err
}
