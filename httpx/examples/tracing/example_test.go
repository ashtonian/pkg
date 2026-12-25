package tracing_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/examples/tracing"
	"github.com/ashtonian/pkg/httpx/retry"
	"github.com/ashtonian/pkg/httpx/transport"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// A GET that is retried once makes two client spans, and the retry's says
// which resend it is.
func Example() {
	var calls atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer origin.Close()

	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))

	run := func(ctx context.Context) error {
		base, err := transport.New()
		if err != nil {
			return err
		}
		defer base.CloseIdleConnections()
		traced, err := tracing.NewTransport(base,
			otelhttp.WithTracerProvider(provider),
			otelhttp.WithPropagators(propagation.TraceContext{}))
		if err != nil {
			return err
		}
		client, err := httpx.NewClient(
			httpx.WithTransport(traced),
			httpx.WithRetry(retry.WithMaxAttempts(3), retry.WithBackoff(time.Millisecond, time.Millisecond, 1)),
		)
		if err != nil {
			return err
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin.URL, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		// otelhttp ends a span when its response body reaches the end or is
		// closed, so a body left open is a span that never ends.
		_, readErr := io.Copy(io.Discard, resp.Body)
		closeErr := resp.Body.Close()
		err = errors.Join(readErr, closeErr)
		return err
	}
	ctx := context.Background()
	err := run(ctx)
	if err != nil {
		fmt.Println(err)
	}

	for _, span := range exporter.GetSpans() {
		line := span.SpanKind.String()
		for _, attr := range span.Attributes {
			switch attr.Key {
			case "http.request.resend_count", "http.response.status_code":
				line += fmt.Sprintf(" %s=%d", attr.Key, attr.Value.AsInt64())
			}
		}
		fmt.Println(line)
	}
	// Shutting the provider down empties this exporter, so it comes last.
	err = provider.Shutdown(ctx)
	if err != nil {
		fmt.Println(err)
	}
	// Output:
	// client http.response.status_code=503
	// client http.request.resend_count=1 http.response.status_code=200
}
