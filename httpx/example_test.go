package httpx_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ashtonian/pkg/httpx"
)

func ExampleNewClient() {
	client, err := httpx.NewClient(
		httpx.WithCompression(),
		httpx.WithRetry(httpx.WithMaxAttempts(3)),
		httpx.WithCircuitBreaker(),
		httpx.WithTimeout(30*time.Second),
	)
	if err != nil {
		fmt.Println(err)
		return
	}

	// client is a standard *http.Client with resilience built in
	defer client.CloseIdleConnections()
	fmt.Println("client created")
	// Output: client created
}

func ExampleNewClient_full() {
	var background httpx.Lifecycle
	defer func() {
		// Stops the cache and closes the base's idle connections.
		closeErr := background.Close()
		if closeErr != nil {
			fmt.Println(closeErr)
		}
	}()
	client, err := httpx.NewClient(
		httpx.WithCompression(),
		httpx.WithCache(nil,
			httpx.WithStaleIfError(5*time.Minute),
		),
		httpx.WithLifecycle(&background),
		httpx.WithRetry(
			httpx.WithMaxAttempts(3),
			httpx.WithBackoff(100*time.Millisecond, 5*time.Second, 2.0),
		),
		httpx.WithCircuitBreaker(
			httpx.WithFailureThreshold(5),
			httpx.WithOpenTimeout(30*time.Second),
		),
		httpx.WithLimiter(10),
		httpx.WithRateLimit(100, 200),
		httpx.WithAuth("https://api.example.com", httpx.NewBearerTokenProvider("my-token")),
		httpx.WithMetrics(&httpx.CountingHook{}),
		httpx.WithTimeout(30*time.Second),
	)
	if err != nil {
		fmt.Println(err)
		return
	}

	fmt.Println("full client created, timeout", client.Timeout)
	// Output: full client created, timeout 30s
}

func ExampleNewChain() {
	chain := httpx.NewChain(
		httpx.WithCompressionT(),
		httpx.WithCircuitBreakerT(), // Counts each network attempt.
		httpx.WithRetryT(httpx.WithMaxAttempts(3)),
	)
	client, err := chain.Client(nil, 30*time.Second)
	if err != nil {
		fmt.Println(err)
		return
	}

	defer client.CloseIdleConnections()
	fmt.Println("chain client created")
	// Output: chain client created
}

func ExampleDefaultChain() {
	client, err := httpx.DefaultChain().Client(nil, 30*time.Second)
	if err != nil {
		fmt.Println(err)
		return
	}

	defer client.CloseIdleConnections()
	fmt.Println("default chain client created")
	// Output: default chain client created
}

func ExampleResilientChain() {
	var background httpx.Lifecycle
	defer func() {
		// Stops the cache and closes the base's idle connections.
		closeErr := background.Close()
		if closeErr != nil {
			fmt.Println(closeErr)
		}
	}()
	client, err := httpx.ResilientChain().ClientWithLifecycle(&background, nil, 30*time.Second)
	if err != nil {
		fmt.Println(err)
		return
	}

	fmt.Println("resilient chain client created, timeout", client.Timeout)
	// Output: resilient chain client created, timeout 30s
}

func ExampleAPIClientChain() {
	var background httpx.Lifecycle
	defer func() {
		// Stops the cache and closes the base's idle connections.
		closeErr := background.Close()
		if closeErr != nil {
			fmt.Println(closeErr)
		}
	}()
	client, err := httpx.APIClientChain().ClientWithLifecycle(&background, nil, 30*time.Second)
	if err != nil {
		fmt.Println(err)
		return
	}

	fmt.Println("API client chain created, timeout", client.Timeout)
	// Output: API client chain created, timeout 30s
}

func ExampleGet() {
	type User struct {
		Name string `json:"name"`
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"name":"Alice"}`)
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	user, resp, err := httpx.Get[User](ctx, srv.Client(), srv.URL)
	if resp != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if err != nil {
		fmt.Println(err)
		return
	}
	// A non-2xx response has nil err and a zero User; check the status.
	if resp.StatusCode != http.StatusOK {
		fmt.Println("unexpected status:", resp.Status)
		return
	}
	fmt.Printf("name: %s\n", user.Name)

	// Output: name: Alice
}

func ExamplePost() {
	type CreateReq struct {
		Name string `json:"name"`
	}
	type User struct {
		Name string `json:"name"`
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"name":"Bob"}`)
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	user, resp, err := httpx.Post[User](ctx, srv.Client(), srv.URL, CreateReq{Name: "Bob"})
	if resp != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if err != nil {
		fmt.Println(err)
		return
	}
	// A non-2xx response has nil err and a zero User; check the status.
	if resp.StatusCode != http.StatusOK {
		fmt.Println("unexpected status:", resp.Status)
		return
	}
	fmt.Printf("created: %s\n", user.Name)

	// Output: created: Bob
}

func ExampleDo() {
	type User struct {
		Name string `json:"name"`
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"name":"Charlie"}`)
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	if err != nil {
		fmt.Println(err)
		return
	}
	user, resp, err := httpx.Do[User](srv.Client(), req)
	if resp != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if err != nil {
		fmt.Println(err)
		return
	}
	if resp.StatusCode != http.StatusOK {
		fmt.Println("unexpected status:", resp.Status)
		return
	}
	fmt.Printf("name: %s\n", user.Name)

	// Output: name: Charlie
}

func ExampleNewAuthTransport() {
	echo := func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "auth=%q", r.Header.Get("Authorization"))
	}
	api := httptest.NewServer(http.HandlerFunc(echo))
	defer api.Close()
	other := httptest.NewServer(http.HandlerFunc(echo))
	defer other.Close()

	// The token is bound to the api server's origin only.
	transport, err := httpx.NewAuthTransport(
		api.Client().Transport,
		httpx.AuthBinding{URL: api.URL, Provider: httpx.NewBearerTokenProvider("my-secret-token")},
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, u := range []string{api.URL, other.URL} {
		var req *http.Request
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			fmt.Println(err)
			return
		}
		var resp *http.Response
		resp, err = client.Do(req)
		if err != nil {
			fmt.Println(err)
			return
		}
		body, readErr := httpx.ReadAtMost(resp.Body, 1<<20)
		closeErr := resp.Body.Close()
		if readErr != nil {
			fmt.Println(readErr)
			return
		}
		if closeErr != nil {
			fmt.Println(closeErr)
			return
		}
		if resp.StatusCode != http.StatusOK {
			fmt.Println("unexpected status:", resp.Status)
			return
		}
		fmt.Println(string(body))
	}

	// Output:
	// auth="Bearer my-secret-token"
	// auth=""
}

func ExampleCountingHook() {
	hook := &httpx.CountingHook{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "ok")
	}))
	defer srv.Close()

	client, err := httpx.NewClient(httpx.WithMetrics(hook), httpx.WithTimeout(5*time.Second))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for range 3 {
		var req *http.Request
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
		if err != nil {
			fmt.Println(err)
			return
		}
		var resp *http.Response
		resp, err = client.Do(req)
		if err != nil {
			fmt.Println(err)
			return
		}
		_, readErr := httpx.ReadAtMost(resp.Body, 1<<20)
		closeErr := resp.Body.Close()
		if readErr != nil {
			fmt.Println(readErr)
			return
		}
		if closeErr != nil {
			fmt.Println(closeErr)
			return
		}
		if resp.StatusCode != http.StatusOK {
			fmt.Println("unexpected status:", resp.Status)
			return
		}
	}

	fmt.Printf("requests: %d\n", hook.Requests.Load())

	// Output: requests: 3
}

func ExampleTransportStack() {
	client, err := httpx.NewClient(
		httpx.WithCompression(),
		httpx.WithRetry(httpx.WithMaxAttempts(3)),
		httpx.WithCircuitBreaker(),
		httpx.WithTimeout(5*time.Second),
	)
	if err != nil {
		fmt.Println(err)
		return
	}

	defer client.CloseIdleConnections()
	stack := httpx.TransportStack(client)
	fmt.Printf("stack depth: %d\n", len(stack))

	// Output: stack depth: 4
}

func ExampleEncodeRequest() {
	type Payload struct {
		Name string `json:"name"`
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://example.com/api", nil)
	if err != nil {
		fmt.Println(err)
		return
	}
	err = httpx.EncodeRequest(req, httpx.JSON, Payload{Name: "Alice"})
	if err != nil {
		fmt.Println(err)
		return
	}
	// This example inspects the encoded request without sending it.
	defer req.Body.Close()

	fmt.Println(req.Header.Get("Content-Type"))

	// Output: application/json
}

func ExampleChain_Append() {
	base := httpx.DefaultChain()
	withAuth := base.Append(
		httpx.WithAuthT("https://api.example.com", httpx.NewBearerTokenProvider("token")),
	)

	client, err := withAuth.Client(nil, 30*time.Second)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer client.CloseIdleConnections()
	fmt.Println("appended auth to default chain")
	// Output: appended auth to default chain
}

// NewStandard returns a client for ordinary API calls: compression, retries
// of requests that are safe to replay, and a 30-second ceiling.
func ExampleNewStandard() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "ok")
	}))
	defer srv.Close()

	client, err := httpx.NewStandard()
	if err != nil {
		fmt.Println(err)
		return
	}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	if err != nil {
		fmt.Println(err)
		return
	}
	resp, err := client.Do(req)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	fmt.Println("HTTP", resp.StatusCode, "within", client.Timeout)
	// Output: HTTP 200 within 30s
}

// DecodeProblem reads RFC 9457 problem details from a response whatever its
// status; the HTTP status stays the caller's to judge.
func ExampleDecodeProblem() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprint(w, `{"type":"https://example.com/problems/missing","title":"Not found","status":404,"detail":"no item 7"}`)
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	if err != nil {
		fmt.Println(err)
		return
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	problem, err := httpx.DecodeProblem(resp, httpx.WithMaxResponseBytes(64<<10))
	if errors.Is(err, httpx.ErrNotProblem) {
		fmt.Println("HTTP", resp.StatusCode, "without problem details")
		return
	}
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Printf("HTTP %d: %s (%s)\n", resp.StatusCode, problem.Title, problem.Detail)
	// Output: HTTP 404: Not found (no item 7)
}

// DrainAndClose reads what is left of a body, up to a budget, so that the
// connection can be reused, and closes the body once.
func ExampleDrainAndClose() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "status line, then an unread tail")
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	if err != nil {
		fmt.Println(err)
		return
	}
	resp, err := srv.Client().Do(req) //nolint:bodyclose // DrainAndClose closes it
	if err != nil {
		fmt.Println(err)
		return
	}
	head := make([]byte, len("status line"))
	_, err = io.ReadFull(resp.Body, head)
	if err != nil {
		fmt.Println(err)
		return
	}
	result := httpx.DrainAndClose(ctx, resp.Body, 64<<10)
	err = errors.Join(result.DrainErr, result.CloseErr)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Printf("read %q, drained %d bytes, reached EOF: %t\n", head, result.BytesDrained, result.EOF)
	// Output: read "status line", drained 21 bytes, reached EOF: true
}

// A GET still unanswered after the delay is hedged with a second attempt;
// the first response wins and the other attempt is cancelled.
func ExampleNewHedgingTransport() {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := requests.Add(1)
		if n == 1 {
			<-r.Context().Done() // The first attempt stalls until it is cancelled.
			return
		}
		_, _ = fmt.Fprint(w, "hedge")
	}))
	defer srv.Close()

	transport, err := httpx.NewHedgingTransport(http.DefaultTransport, 10*time.Millisecond)
	if err != nil {
		fmt.Println(err)
		return
	}
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	if err != nil {
		fmt.Println(err)
		return
	}
	resp, err := client.Do(req)
	if err != nil {
		fmt.Println(err)
		return
	}
	body, readErr := httpx.ReadAtMost(resp.Body, 1<<20)
	err = errors.Join(readErr, resp.Body.Close())
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Printf("%s won after %d requests\n", body, requests.Load())
	// Output: hedge won after 2 requests
}

// After the threshold of consecutive failures the origin's breaker opens and
// refuses requests without sending them.
func ExampleNewCircuitTransport() {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	transport, err := httpx.NewCircuitTransport(http.DefaultTransport,
		httpx.WithFailureThreshold(2),
		httpx.WithOpenTimeout(time.Minute),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for range 3 {
		var req *http.Request
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
		if err != nil {
			fmt.Println(err)
			return
		}
		var resp *http.Response
		resp, err = client.Do(req)
		if errors.Is(err, httpx.ErrCircuitOpen) {
			fmt.Println("refused: the circuit is open")
			continue
		}
		if err != nil {
			fmt.Println(err)
			return
		}
		err = resp.Body.Close()
		if err != nil {
			fmt.Println(err)
			return
		}
		fmt.Println("HTTP", resp.StatusCode)
	}
	fmt.Println("origin requests:", requests.Load())
	// Output:
	// HTTP 503
	// HTTP 503
	// refused: the circuit is open
	// origin requests: 2
}

// The limiter holds a slot for each request until its response body is
// closed; with every slot held, a request waits up to the acquire timeout.
func ExampleNewLimiterTransport() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "ok")
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	get := func(client *http.Client) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		return resp, err
	}

	limiter, err := httpx.NewLimiterTransport(http.DefaultTransport, 1,
		httpx.WithAcquireTimeout(10*time.Millisecond),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	client := &http.Client{Transport: limiter, Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	held, err := get(client)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("in flight while the body is open:", limiter.InFlight(), "of", limiter.Capacity())
	second, err := get(client)
	if err == nil {
		closeErr := second.Body.Close()
		fmt.Println("second request was not limited:", second.StatusCode, closeErr)
		return
	}
	fmt.Println("second request timed out:", errors.Is(err, httpx.ErrLimiterTimeout))
	err = held.Body.Close()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("in flight after Close:", limiter.InFlight())
	// Output:
	// in flight while the body is open: 1 of 1
	// second request timed out: true
	// in flight after Close: 0
}

// Over its origin's budget a request fails at once with ErrRateLimited;
// WithWait makes it wait for a token instead.
func ExampleNewRateLimitTransport() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "ok")
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	status := func(client *http.Client) (int, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
		if err != nil {
			return 0, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, err
		}
		err = resp.Body.Close()
		return resp.StatusCode, err
	}

	// One request a minute per origin, with a burst of one.
	limited, err := httpx.NewRateLimitTransport(http.DefaultTransport, 1.0/60, 1)
	if err != nil {
		fmt.Println(err)
		return
	}
	client := &http.Client{Transport: limited, Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	first, err := status(client)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("first: HTTP", first)
	_, err = status(client)
	fmt.Println("second refused:", errors.Is(err, httpx.ErrRateLimited))
	// Output:
	// first: HTTP 200
	// second refused: true
}

// A MemoryCache bounds the cache by entries and bytes; the cache transport
// uses one with defaults when given a nil store.
func ExampleNewMemoryCache() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "max-age=60")
		_, _ = fmt.Fprint(w, "cached")
	}))
	defer srv.Close()

	store, err := httpx.NewMemoryCache(httpx.WithMaxEntries(1000), httpx.WithMaxBytes(32<<20))
	if err != nil {
		fmt.Println(err)
		return
	}
	cache, err := httpx.NewCacheTransport(http.DefaultTransport, store)
	if err != nil {
		fmt.Println(err)
		return
	}
	client := &http.Client{Transport: cache, Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	if err != nil {
		fmt.Println(err)
		return
	}
	resp, err := client.Do(req)
	if err != nil {
		fmt.Println(err)
		return
	}
	_, readErr := httpx.ReadAtMost(resp.Body, 1<<20)
	err = errors.Join(readErr, resp.Body.Close(), cache.Close())
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("entries:", store.Len(), "holding bytes:", store.Bytes() > 0)
	// Output: entries: 1 holding bytes: true
}

// LatencyHook keeps running aggregates and a bounded window of recent
// samples; its zero value keeps DefaultLatencyWindow samples.
func ExampleLatencyHook() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "ok")
	}))
	defer srv.Close()

	hook := &httpx.LatencyHook{}
	client, err := httpx.NewClient(httpx.WithMetrics(hook), httpx.WithTimeout(5*time.Second))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for range 3 {
		var req *http.Request
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
		if err != nil {
			fmt.Println(err)
			return
		}
		var resp *http.Response
		resp, err = client.Do(req)
		if err != nil {
			fmt.Println(err)
			return
		}
		err = resp.Body.Close()
		if err != nil {
			fmt.Println(err)
			return
		}
	}
	fmt.Println("recorded:", hook.Count(), "recent:", len(hook.Recent()), "max >= min:", hook.Max() >= hook.Min())
	// Output: recorded: 3 recent: 3 max >= min: true
}

// CheckQueryRedirect replays a QUERY and its body across a redirect only
// within the same origin; a redirect elsewhere returns the 3xx response.
func ExampleCheckQueryRedirect() {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "another origin received the query")
	}))
	defer other.Close()
	mux := http.NewServeMux()
	mux.HandleFunc("/moved", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/items", http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("/elsewhere", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("/items", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_, _ = fmt.Fprintf(w, "%s %s", r.Method, body)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	client := &http.Client{CheckRedirect: httpx.CheckQueryRedirect, Timeout: 5 * time.Second}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, path := range []string{"/moved", "/elsewhere"} {
		query := strings.NewReader(`{"status":"active"}`)
		req, err := http.NewRequestWithContext(ctx, httpx.MethodQuery, srv.URL+path, query)
		if err != nil {
			fmt.Println(err)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			fmt.Println(err)
			return
		}
		body, readErr := httpx.ReadAtMost(resp.Body, 1<<20)
		err = errors.Join(readErr, resp.Body.Close())
		if err != nil {
			fmt.Println(err)
			return
		}
		fmt.Printf("%s: HTTP %d %q\n", path, resp.StatusCode, body)
	}
	// Output:
	// /moved: HTTP 200 "QUERY {\"status\":\"active\"}"
	// /elsewhere: HTTP 307 ""
}
