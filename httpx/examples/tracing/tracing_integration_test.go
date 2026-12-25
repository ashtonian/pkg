//go:build integration

package tracing

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/cache"
	"github.com/ashtonian/pkg/httpx/retry"
	"github.com/ashtonian/pkg/httpx/transport"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// origin is a local server that records the traceparent of every request it
// receives and answers 503 to the first failures of them.
type origin struct {
	server *httptest.Server

	mu           sync.Mutex
	failures     int
	traceparents []string
}

func newOrigin(t *testing.T, failures int) *origin {
	t.Helper()
	o := &origin{failures: failures}
	o.server = httptest.NewServer(http.HandlerFunc(o.serve))
	t.Cleanup(o.server.Close)
	return o
}

func (o *origin) serve(w http.ResponseWriter, r *http.Request) {
	o.mu.Lock()
	o.traceparents = append(o.traceparents, r.Header.Get("Traceparent"))
	fail := len(o.traceparents) <= o.failures
	o.mu.Unlock()
	if fail {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Cache-Control", "max-age=60")
	_, err := io.WriteString(w, "ok")
	if err != nil {
		return
	}
}

func (o *origin) received() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	received := slices.Clone(o.traceparents)
	return received
}

// tracedClient returns an httpx client over NewTransport, and the exporter
// its spans end in.
func tracedClient(t *testing.T, opts ...httpx.Option) (*http.Client, trace.Tracer, *tracetest.InMemoryExporter) {
	t.Helper()
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() {
		err := provider.Shutdown(context.WithoutCancel(t.Context()))
		if err != nil {
			t.Error(err)
		}
	})

	base, err := transport.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(base.CloseIdleConnections)
	traced, err := NewTransport(base,
		otelhttp.WithTracerProvider(provider),
		otelhttp.WithPropagators(propagation.TraceContext{}))
	if err != nil {
		t.Fatal(err)
	}
	all := append([]httpx.Option{httpx.WithTransport(traced)}, opts...)
	client, err := httpx.NewClient(all...)
	if err != nil {
		t.Fatal(err)
	}
	tracer := provider.Tracer("tracing_test")
	return client, tracer, exporter
}

// get sends one GET through client and reads the answer to its end, which
// is when otelhttp ends the span.
func get(ctx context.Context, t *testing.T, client *http.Client, url string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(io.Discard, resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	err = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode
}

// clientSpans returns the exported client spans by the traceparent each put
// on the wire.
func clientSpans(exporter *tracetest.InMemoryExporter) map[string]tracetest.SpanStub {
	spans := map[string]tracetest.SpanStub{}
	for _, span := range exporter.GetSpans() {
		if span.SpanKind != trace.SpanKindClient {
			continue
		}
		sc := span.SpanContext
		traceparent := fmt.Sprintf("00-%s-%s-%s", sc.TraceID(), sc.SpanID(), sc.TraceFlags())
		spans[traceparent] = span
	}
	return spans
}

// resendCountOf returns span's http.request.resend_count, and whether it has
// one.
func resendCountOf(span tracetest.SpanStub) (int64, bool) {
	for _, attr := range span.Attributes {
		if attr.Key == "http.request.resend_count" {
			return attr.Value.AsInt64(), true
		}
	}
	return 0, false
}

func TestEachAttemptIsItsOwnClientSpan(t *testing.T) {
	o := newOrigin(t, 2)
	client, tracer, exporter := tracedClient(t,
		httpx.WithRetry(retry.WithMaxAttempts(3), retry.WithBackoff(time.Millisecond, time.Millisecond, 1)))

	ctx, operation := tracer.Start(t.Context(), "operation")
	status := get(ctx, t, client, o.server.URL)
	operation.End()
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200 from the third attempt", status)
	}

	received := o.received()
	spans := clientSpans(exporter)
	if len(received) != 3 || len(spans) != 3 {
		t.Fatalf("%d requests on the wire and %d client spans, want 3 of each", len(received), len(spans))
	}
	for attempt, traceparent := range received {
		span, ok := spans[traceparent]
		if !ok {
			t.Fatalf("attempt %d carried %q, which is no client span's context", attempt+1, traceparent)
		}
		if span.Parent.SpanID() != operation.SpanContext().SpanID() {
			t.Errorf("attempt %d: the span's parent is not the caller's span", attempt+1)
		}
		count, resent := resendCountOf(span)
		if attempt == 0 && resent {
			t.Errorf("the first send has resend count %d, want none", count)
		}
		if attempt > 0 && (!resent || count != int64(attempt)) {
			t.Errorf("attempt %d: resend count = %d (set: %t), want %d", attempt+1, count, resent, attempt)
		}
	}
}

func TestACacheHitHasNoSpan(t *testing.T) {
	o := newOrigin(t, 0)
	store, err := cache.NewMemory()
	if err != nil {
		t.Fatal(err)
	}
	var life httpx.Lifecycle
	t.Cleanup(func() {
		err := life.Close()
		if err != nil {
			t.Error(err)
		}
	})
	client, _, exporter := tracedClient(t, httpx.WithCache(store), httpx.WithLifecycle(&life))

	for range 2 {
		status := get(t.Context(), t, client, o.server.URL)
		if status != http.StatusOK {
			t.Fatalf("status = %d", status)
		}
	}

	received := o.received()
	spans := clientSpans(exporter)
	if len(received) != 1 || len(spans) != 1 {
		t.Fatalf("%d requests on the wire and %d client spans, want 1 of each: the second GET is a cache hit", len(received), len(spans))
	}
}

func TestNewTransportRefusesANilBase(t *testing.T) {
	_, err := NewTransport(nil)
	if !errors.Is(err, ErrNilBase) {
		t.Fatalf("err = %v, want ErrNilBase", err)
	}
}
