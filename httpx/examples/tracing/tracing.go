// Package tracing shows where OpenTelemetry's HTTP client instrumentation
// goes in an httpx client: under every layer, as the base transport.
//
// There, each request httpx sends is one client span, which is what the HTTP
// semantic conventions ask of a client that can see its attempts. A retry
// and a hedge are spans of their own, each with its own trace context on the
// wire. A request that is never sent, such as a cache hit or one an open
// circuit refuses, has no span.
package tracing

import (
	"errors"
	"net/http"

	"github.com/ashtonian/pkg/httpx/retry"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
)

// ErrNilBase is returned by NewTransport for a nil base transport.
var ErrNilBase = errors.New("tracing: nil base transport")

// NewTransport returns base traced by otelhttp, for httpx.WithTransport.
// opts are otelhttp's; without its WithTracerProvider and WithPropagators it
// uses the global ones.
func NewTransport(base http.RoundTripper, opts ...otelhttp.Option) (http.RoundTripper, error) {
	if base == nil {
		return nil, ErrNilBase
	}
	counted := resendCount{base: base}
	traced := otelhttp.NewTransport(counted, opts...)
	return traced, nil
}

// resendCount sets http.request.resend_count on the span of a retry or a
// hedge. otelhttp cannot tell those from a first send; httpx can. It sits
// under otelhttp, where the request's context holds the span otelhttp
// started for this send.
type resendCount struct {
	base http.RoundTripper
}

func (t resendCount) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	count := retry.ResendCount(ctx)
	if count > 0 {
		span := trace.SpanFromContext(ctx)
		span.SetAttributes(semconv.HTTPRequestResendCount(count))
	}
	resp, err := t.base.RoundTrip(req)
	return resp, err
}
