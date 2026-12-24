package httpx_test

// Each Go block in docs/ is a run of whole lines from one of these examples,
// which make docs-check checks. The guide's code sits in a closure so that it
// reads as it does in an application, returning its error.

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ashtonian/pkg/httpx"
)

// A 401 refreshes the token through the callback and replays the request
// once with the new token.
func ExampleNewTokenSource() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization := r.Header.Get("Authorization")
		if authorization != "Bearer fresh-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = fmt.Fprint(w, "authorized")
	}))
	defer server.Close()
	originURL := server.URL
	initialToken := "stale-token"
	var expiresAt time.Time // Unknown: refresh only when the server rejects the token.
	// refresh stands for the application's own acquisition and persistence.
	refresh := func(ctx context.Context) (string, time.Time, error) {
		return "fresh-token", time.Time{}, nil
	}

	run := func(ctx context.Context) (err error) {
		source, err := httpx.NewTokenSource(initialToken, expiresAt, refresh,
			httpx.WithRefreshMargin(30*time.Second),
			httpx.WithRefreshTimeout(10*time.Second),
		)
		if err != nil {
			return err
		}
		client, err := httpx.NewClient(httpx.WithTokenAuth(originURL, source))
		if err != nil {
			err = errors.Join(err, source.Close())
			return err
		}
		// Defers run in reverse: the source closes before the connections.
		defer client.CloseIdleConnections()
		defer func() { err = errors.Join(err, source.Close()) }()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, originURL, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		body, readErr := httpx.ReadAtMost(resp.Body, 1<<20)
		err = errors.Join(readErr, resp.Body.Close())
		if err != nil {
			return err
		}
		fmt.Printf("HTTP %d: %s\n", resp.StatusCode, body)
		return nil
	}
	err := run(context.Background())
	if err != nil {
		fmt.Println(err)
	}
	// Output: HTTP 200: authorized
}

// The second GET of a fresh response is answered from the cache.
func ExampleNewCacheTransport() {
	var originRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originRequests.Add(1)
		w.Header().Set("Cache-Control", "max-age=60")
		_, _ = fmt.Fprint(w, "cached response")
	}))
	defer server.Close()
	endpoint := server.URL

	run := func(ctx context.Context) (err error) {
		cache, err := httpx.NewCacheTransport(http.DefaultTransport, nil)
		if err != nil {
			return err
		}
		client := &http.Client{Transport: cache, Timeout: 10 * time.Second}
		defer client.CloseIdleConnections()
		defer func() { err = errors.Join(err, cache.Close()) }()

		for range 2 {
			var req *http.Request
			req, err = http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
			if err != nil {
				return err
			}
			var resp *http.Response
			resp, err = client.Do(req)
			if err != nil {
				return err
			}
			body, readErr := httpx.ReadAtMost(resp.Body, 1<<20)
			err = errors.Join(readErr, resp.Body.Close())
			if err != nil {
				return err
			}
			fmt.Printf("%s: %s\n", body, resp.Header.Get("Cache-Status"))
		}
		return nil
	}
	err := run(context.Background())
	if err != nil {
		fmt.Println(err)
	}
	fmt.Println("origin requests:", originRequests.Load())
	// Output:
	// cached response: httpx; fwd=miss; stored
	// cached response: httpx; hit
	// origin requests: 1
}

// QUERY responses are cached by request body and partitioned by the
// configured identity headers: another tenant's identical query misses.
func ExampleWithQueryCache() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "max-age=60")
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `[{"tenant":%q}]`, r.Header.Get("X-Tenant"))
	}))
	defer server.Close()
	base := http.DefaultTransport
	endpoint := server.URL

	run := func(ctx context.Context) (err error) {
		cache, err := httpx.NewCacheTransport(base, nil,
			httpx.WithQueryCache(64<<10),
			httpx.WithCacheIdentityHeaders("X-Tenant", "X-Policy"),
		)
		if err != nil {
			return err
		}
		client := &http.Client{Transport: cache, Timeout: 10 * time.Second}
		defer client.CloseIdleConnections()
		defer func() { err = errors.Join(err, cache.Close()) }()

		for _, tenant := range []string{"a", "a", "b"} {
			body := strings.NewReader(`{"status":"active"}`)
			var req *http.Request
			req, err = http.NewRequestWithContext(ctx, httpx.MethodQuery, endpoint, body)
			if err != nil {
				return err
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Tenant", tenant)
			var resp *http.Response
			resp, err = client.Do(req)
			if err != nil {
				return err
			}
			err = resp.Body.Close()
			if err != nil {
				return err
			}
			fmt.Printf("tenant %s: %s\n", tenant, resp.Header.Get("Cache-Status"))
		}
		return nil
	}
	err := run(context.Background())
	if err != nil {
		fmt.Println(err)
	}
	// Output:
	// tenant a: httpx; fwd=miss; stored
	// tenant a: httpx; hit
	// tenant b: httpx; fwd=miss; stored
}

// A builder that constructs a cache hands it to a Lifecycle, whose Close
// stops the cache's background revalidations at shutdown.
func ExampleLifecycle() {
	type Item struct {
		Name string `json:"name"`
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "max-age=1, stale-while-revalidate=60")
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"name":"cached for a second, then refreshed in the background"}`)
	}))
	defer server.Close()
	endpoint := server.URL

	run := func(ctx context.Context) (err error) {
		var background httpx.Lifecycle
		client, err := httpx.NewStandard(
			httpx.WithCache(nil, httpx.WithStaleWhileRevalidate(time.Minute)),
			httpx.WithLifecycle(&background),
		)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, background.Close()) }()

		item, _, err := httpx.Get[Item](ctx, client, endpoint)
		if err != nil {
			return err
		}
		fmt.Println(item.Name)
		return nil
	}
	err := run(context.Background())
	if err != nil {
		fmt.Println(err)
	}
	// Output: cached for a second, then refreshed in the background
}

// The transport advertises its encodings and decodes the response lazily;
// the caller reads plain bytes and Uncompressed reports the decoding.
func ExampleNewCompressionTransport() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		accepted := r.Header.Get("Accept-Encoding")
		if !strings.Contains(accepted, "gzip") {
			http.Error(w, "gzip not offered", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		compressed := gzip.NewWriter(w)
		_, err := io.WriteString(compressed, "hello, gzip")
		if err != nil {
			return
		}
		err = compressed.Close()
		if err != nil {
			return
		}
	}))
	defer server.Close()
	endpoint := server.URL

	run := func(ctx context.Context) error {
		transport, err := httpx.NewCompressionTransport(http.DefaultTransport,
			httpx.WithEncodings("gzip", "deflate"),
		)
		if err != nil {
			return err
		}
		client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
		defer client.CloseIdleConnections()
		// Read the decoded bytes from the response returned by client.Do(req).

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		body, readErr := httpx.ReadAtMost(resp.Body, 1<<20)
		err = errors.Join(readErr, resp.Body.Close())
		if err != nil {
			return err
		}
		fmt.Printf("%s (decoded: %t)\n", body, resp.Uncompressed)
		return nil
	}
	err := run(context.Background())
	if err != nil {
		fmt.Println(err)
	}
	// Output: hello, gzip (decoded: true)
}

// Transient failures are retried with exponential backoff.
func ExampleNewRetryTransport() {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = fmt.Fprint(w, "ok")
	}))
	defer server.Close()
	endpoint := server.URL

	run := func(ctx context.Context) error {
		transport, err := httpx.NewRetryTransport(http.DefaultTransport,
			httpx.WithMaxAttempts(3),
			httpx.WithBackoff(100*time.Millisecond, 2*time.Second, 2),
		)
		if err != nil {
			return err
		}
		client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
		defer client.CloseIdleConnections()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		body, readErr := httpx.ReadAtMost(resp.Body, 1<<20)
		err = errors.Join(readErr, resp.Body.Close())
		if err != nil {
			return err
		}
		fmt.Printf("HTTP %d: %s\n", resp.StatusCode, body)
		return nil
	}
	err := run(context.Background())
	if err != nil {
		fmt.Println(err)
	}
	fmt.Println("attempts:", attempts.Load())
	// Output:
	// HTTP 200: ok
	// attempts: 3
}

// An endpoint that is slow to answer needs a longer attempt timeout as well as
// a longer client timeout, which has to hold every attempt.
func ExampleWithAttemptTimeout() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "ok")
	}))
	defer server.Close()
	endpoint := server.URL

	run := func(ctx context.Context) error {
		client, err := httpx.NewStandard(
			httpx.WithTimeout(90*time.Second),
			httpx.WithRetry(httpx.WithAttemptTimeout(25*time.Second)),
		)
		if err != nil {
			return err
		}
		defer client.CloseIdleConnections()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if errors.Is(err, httpx.ErrAttemptTimeout) {
			fmt.Println("three attempts went unanswered for 25s each")
		}
		if err != nil {
			return err
		}
		body, readErr := httpx.ReadAtMost(resp.Body, 1<<20)
		err = errors.Join(readErr, resp.Body.Close())
		if err != nil {
			return err
		}
		fmt.Printf("HTTP %d: %s\n", resp.StatusCode, body)
		return nil
	}
	err := run(context.Background())
	if err != nil {
		fmt.Println(err)
	}
	// Output: HTTP 200: ok
}

// A retry budget caps what retries and hedges add to the requests a client
// sends. The first attempt fails here, and the budget allows its retry.
func ExampleNewRetryBudget() {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = fmt.Fprint(w, "ok")
	}))
	defer server.Close()
	endpoint := server.URL

	run := func(ctx context.Context) error {
		budget, err := httpx.NewRetryBudget(0.2, 10)
		if err != nil {
			return err
		}
		client, err := httpx.NewClient(
			httpx.WithRetry(),
			httpx.WithHedging(200*time.Millisecond),
			httpx.WithBudget(budget),
		)
		if err != nil {
			return err
		}
		defer client.CloseIdleConnections()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		body, readErr := httpx.ReadAtMost(resp.Body, 1<<20)
		err = errors.Join(readErr, resp.Body.Close())
		if err != nil {
			return err
		}
		fmt.Printf("HTTP %d: %s\n", resp.StatusCode, body)
		return nil
	}
	err := run(context.Background())
	if err != nil {
		fmt.Println(err)
	}
	// Output: HTTP 200: ok
}

// Wrapping an existing client's transport keeps the client's timeout,
// redirect policy and cookie jar.
func ExampleNewRetryTransport_existingClient() {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = fmt.Fprint(w, "ok")
	}))
	defer server.Close()
	existing := &http.Client{Timeout: 5 * time.Second}
	endpoint := server.URL

	run := func(ctx context.Context) error {
		base := existing.Transport
		if base == nil {
			base = http.DefaultTransport
		}
		retrying, err := httpx.NewRetryTransport(base,
			httpx.WithMaxAttempts(3),
			httpx.WithBackoff(100*time.Millisecond, 2*time.Second, 2),
		)
		if err != nil {
			return err
		}
		client := *existing
		client.Transport = retrying
		// client.Do(req) keeps existing.Timeout, CheckRedirect and Jar.

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		err = resp.Body.Close()
		if err != nil {
			return err
		}
		fmt.Printf("HTTP %d within the %s timeout\n", resp.StatusCode, client.Timeout)
		return nil
	}
	err := run(context.Background())
	if err != nil {
		fmt.Println(err)
	}
	fmt.Println("attempts:", attempts.Load())
	// Output:
	// HTTP 200 within the 5s timeout
	// attempts: 2
}

// Each constructor wraps the transport before it, so the order is the
// caller's: the cache is outermost here, and a hit skips retry and
// compression. NewClient puts the stack on a client.
func ExampleNewClient_customOrder() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "max-age=60")
		_, _ = fmt.Fprint(w, "through the layers")
	}))
	defer server.Close()
	endpoint := server.URL

	run := func(ctx context.Context) (err error) {
		compressed, err := httpx.NewCompressionTransport(http.DefaultTransport)
		if err != nil {
			return err
		}
		retrying, err := httpx.NewRetryTransport(compressed, httpx.WithMaxAttempts(3))
		if err != nil {
			return err
		}
		cache, err := httpx.NewCacheTransport(retrying, nil)
		if err != nil {
			return err
		}
		// The cache is this code's to close: a Lifecycle owns only what
		// NewClient builds.
		defer func() { err = errors.Join(err, cache.Close()) }()
		client, err := httpx.NewClient(
			httpx.WithTransport(cache),
			httpx.WithTimeout(10*time.Second),
		)
		if err != nil {
			return err
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		body, readErr := httpx.ReadAtMost(resp.Body, 1<<20)
		err = errors.Join(readErr, resp.Body.Close())
		if err != nil {
			return err
		}
		fmt.Printf("%s: %s\n", body, resp.Header.Get("Cache-Status"))
		return nil
	}
	err := run(context.Background())
	if err != nil {
		fmt.Println(err)
	}
	// Output: through the layers: httpx; fwd=miss; stored
}

// The policy checks the resolved address at dial time and refuses a
// loopback destination.
func ExampleNewEgressPolicy() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()
	endpoint := server.URL

	run := func(ctx context.Context) error {
		policy := httpx.NewEgressPolicy()
		base, err := httpx.NewBaseTransport(httpx.WithEgressPolicy(policy))
		if err != nil {
			return err
		}
		client := &http.Client{Transport: base, Timeout: 10 * time.Second}
		defer client.CloseIdleConnections()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		err = resp.Body.Close()
		return err
	}
	err := run(context.Background())
	fmt.Println(errors.Is(err, httpx.ErrDestinationRefused))
	// Output: true
}

// A plain client.Do checks the status, then bounds what it buffers.
func ExampleReadAtMost() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "a bounded body")
	}))
	defer server.Close()
	client := server.Client()
	endpoint := server.URL

	run := func(ctx context.Context) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			err = fmt.Errorf("GET %s: HTTP %d", endpoint, resp.StatusCode)
			return err
		}
		body, err := httpx.ReadAtMost(resp.Body, 1<<20)
		if err != nil {
			return err
		}
		fmt.Printf("%s\n", body)
		return nil
	}
	err := run(context.Background())
	if err != nil {
		fmt.Println(err)
	}
	// Output: a bounded body
}

// Query sends its body as JSON with the QUERY method and decodes the reply.
func ExampleQuery() {
	type Item struct {
		ID int `json:"id"`
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var filter map[string]string
		err := json.NewDecoder(r.Body).Decode(&filter)
		if r.Method != httpx.MethodQuery || err != nil || filter["status"] != "active" {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `[{"id":1},{"id":2}]`)
	}))
	defer server.Close()
	client := server.Client()
	endpoint := server.URL

	run := func(ctx context.Context) error {
		items, _, err := httpx.Query[[]Item](ctx, client, endpoint, map[string]string{"status": "active"})
		if err != nil {
			err = fmt.Errorf("querying active items: %w", err)
			return err
		}
		fmt.Println(len(items), "active items")
		return nil
	}
	err := run(context.Background())
	if err != nil {
		fmt.Println(err)
	}
	// Output: 2 active items
}

// NewBody sends a representation that is not JSON with its media type, and
// a retry replays it.
func ExampleNewBody() {
	type ImportResult struct {
		Rows int `json:"rows"`
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contentType := r.Header.Get("Content-Type")
		if contentType != "text/csv" {
			http.Error(w, "want text/csv", http.StatusUnsupportedMediaType)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		rows := strings.Count(string(body), "\n") - 1 // Less the header row.
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"rows":%d}`, rows)
	}))
	defer server.Close()
	client := server.Client()
	importURL := server.URL

	run := func(ctx context.Context) error {
		upload := httpx.NewBody("text/csv", strings.NewReader("id,name\n1,Alice\n"))
		result, _, err := httpx.Put[ImportResult](ctx, client, importURL, upload)
		if err != nil {
			err = fmt.Errorf("importing rows: %w", err)
			return err
		}
		fmt.Println(result.Rows, "row imported")
		return nil
	}
	err := run(context.Background())
	if err != nil {
		fmt.Println(err)
	}
	// Output: 1 row imported
}

// NewFormBody sends URL-encoded form values, and a retry replays them.
func ExampleNewFormBody() {
	type Token struct {
		AccessToken string `json:"access_token"`
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		grant := r.PostFormValue("grant_type")
		if grant != "client_credentials" {
			http.Error(w, "unsupported grant", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"access_token":"for %s"}`, r.PostFormValue("scope"))
	}))
	defer server.Close()
	client := server.Client()
	tokenURL := server.URL

	run := func(ctx context.Context) error {
		form := httpx.NewFormBody(url.Values{
			"grant_type": {"client_credentials"},
			"scope":      {"orders:read"},
		})
		token, _, err := httpx.Post[Token](ctx, client, tokenURL, form)
		if err != nil {
			err = fmt.Errorf("requesting a token: %w", err)
			return err
		}
		fmt.Println(token.AccessToken)
		return nil
	}
	err := run(context.Background())
	if err != nil {
		fmt.Println(err)
	}
	// Output: for orders:read
}

// A response in a media type outside the selection fails with ErrNoCodec.
func ExampleWithResponseCodecs() {
	type Item struct {
		Name string `json:"name" xml:"Name"`
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = fmt.Fprint(w, "<Item><Name>xml</Name></Item>")
	}))
	defer server.Close()
	client := server.Client()
	endpoint := server.URL

	run := func(ctx context.Context) error {
		jsonOnly := httpx.WithResponseCodecs(httpx.JSON)
		item, _, err := httpx.Get[Item](ctx, client, endpoint, jsonOnly)
		if err != nil {
			return err
		}
		fmt.Println(item.Name)
		return nil
	}
	err := run(context.Background())
	fmt.Println(errors.Is(err, httpx.ErrNoCodec))
	// Output: true
}

// A status outside 2xx is a *StatusError. WithAcceptedStatus names the ones
// the caller handles itself.
func ExampleWithAcceptedStatus() {
	type Item struct {
		Name string `json:"name"`
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/items/2" {
			http.Error(w, "database down", http.StatusInternalServerError)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	client := server.Client()

	find := func(ctx context.Context, endpoint string) error {
		item, resp, err := httpx.Get[Item](ctx, client, endpoint,
			httpx.WithAcceptedStatus(http.StatusNotFound))
		statusErr, isStatus := errors.AsType[*httpx.StatusError](err)
		if isStatus && statusErr.StatusCode >= http.StatusInternalServerError {
			err = fmt.Errorf("item service is down: %w", err)
			return err
		}
		if err != nil {
			return err
		}
		if resp.StatusCode == http.StatusNotFound {
			fmt.Println("no such item")
			return nil
		}
		fmt.Println(item.Name)
		return nil
	}
	for _, path := range []string{"/items/1", "/items/2"} {
		err := find(context.Background(), server.URL+path)
		if err != nil {
			fmt.Println(err)
		}
	}
	// Output:
	// no such item
	// item service is down: httpx: GET: HTTP 500 Internal Server Error
}

// WithProblemErrors decodes an RFC 9457 problem response into the *Problem
// its *StatusError wraps, whose extension members decode on request.
func ExampleWithProblemErrors() {
	type Item struct {
		Name string `json:"name"`
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusConflict)
		_, _ = fmt.Fprint(w, `{"title":"Item is locked","status":409,"code":"locked"}`)
	}))
	defer server.Close()
	client := server.Client()
	endpoint := server.URL

	run := func(ctx context.Context) error {
		item, _, err := httpx.Get[Item](ctx, client, endpoint,
			httpx.WithProblemErrors(), httpx.WithMaxResponseBytes(1<<20))
		problem, isProblem := errors.AsType[*httpx.Problem](err)
		if isProblem {
			var code string
			decodeErr := problem.Extension("code", &code)
			if decodeErr != nil {
				return decodeErr
			}
			err = fmt.Errorf("getting item: %s (code %s): %w", problem.Title, code, err)
			return err
		}
		if err != nil {
			return err
		}
		fmt.Println(item.Name)
		return nil
	}
	err := run(context.Background())
	fmt.Println(err)
	// Output: getting item: Item is locked (code locked): httpx: GET: HTTP 409 Conflict
}

// A retry transport sends a POST once unless the request declares it safe to
// replay.
func ExampleWithReplaySafe() {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n%2 == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = fmt.Fprint(w, "results")
	}))
	defer server.Close()
	searchURL := server.URL

	search := func(ctx context.Context, client *http.Client, body io.Reader) error {
		req, err := http.NewRequestWithContext(httpx.WithReplaySafe(ctx), http.MethodPost, searchURL, body)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		err = resp.Body.Close()
		if err != nil {
			return err
		}
		fmt.Println("replay-safe POST: HTTP", resp.StatusCode)
		return nil
	}
	transport, err := httpx.NewRetryTransport(http.DefaultTransport,
		httpx.WithBackoff(time.Millisecond, 10*time.Millisecond, 2))
	if err != nil {
		fmt.Println(err)
		return
	}
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()
	err = search(context.Background(), client, strings.NewReader(`{"q":"widgets"}`))
	if err != nil {
		fmt.Println(err)
	}

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, searchURL, strings.NewReader(`{"q":"widgets"}`))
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
	defer func() { _ = resp.Body.Close() }()
	fmt.Println("plain POST: HTTP", resp.StatusCode)
	fmt.Println("attempts:", attempts.Load())
	// Output:
	// replay-safe POST: HTTP 200
	// plain POST: HTTP 503
	// attempts: 3
}

// pathHook logs the path of each request as the logging transport reports it.
type pathHook struct{}

func (pathHook) LogRequest(req *http.Request) {
	fmt.Println("logged", req.URL.Path)
}

func (pathHook) LogResponse(*http.Request, *http.Response, time.Duration, error) {}

// The slog hook writes one entry for each response to the logger it is given.
func ExampleNewSlogLoggingHook() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "ok")
	}))
	defer server.Close()
	endpoint := server.URL
	// An application passes its own logger. This one leaves out what differs
	// from run to run, so the entry can be shown.
	repeatable := func(_ []string, attr slog.Attr) slog.Attr {
		switch attr.Key {
		case slog.TimeKey, "url", "duration":
			return slog.Attr{}
		}
		return attr
	}
	handler := slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{ReplaceAttr: repeatable})
	logger := slog.New(handler)

	run := func(ctx context.Context) error {
		client, err := httpx.NewClient(
			httpx.WithLogging(httpx.NewSlogLoggingHook(logger)),
		)
		if err != nil {
			return err
		}
		defer client.CloseIdleConnections()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		err = resp.Body.Close()
		return err
	}
	err := run(context.Background())
	if err != nil {
		fmt.Println(err)
	}
	// Output: level=INFO msg="outbound http response" method=GET status=200
}

// The redactor rewrites the URL the hook sees; the request keeps its path.
func ExampleWithURLRedactor() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Println("served", r.URL.Path)
	}))
	defer server.Close()
	base := http.DefaultTransport
	hook := pathHook{}
	endpoint := server.URL + "/users/42/keys"

	run := func(ctx context.Context) error {
		transport, err := httpx.NewLoggingTransport(base, hook,
			httpx.WithURLRedactor(func(u url.URL) (url.URL, error) {
				u.Path = "/private-endpoint"
				return u, nil
			}),
		)
		if err != nil {
			return err
		}
		client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
		defer client.CloseIdleConnections()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		err = resp.Body.Close()
		return err
	}
	err := run(context.Background())
	if err != nil {
		fmt.Println(err)
	}
	// Output:
	// logged /private-endpoint
	// served /users/42/keys
}
