package httpx_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/auth"
	"github.com/ashtonian/pkg/httpx/breaker"
	"github.com/ashtonian/pkg/httpx/cache"
	"github.com/ashtonian/pkg/httpx/compress"
	"github.com/ashtonian/pkg/httpx/limit"
	"github.com/ashtonian/pkg/httpx/metrics"
	"github.com/ashtonian/pkg/httpx/retry"
)

// Each Go block in docs/ is a run of whole lines from an example in this
// module, which make docs-check checks. A guide's code sits in a closure so
// that it reads as it does in an application, returning its error.

func ExampleNewClient() {
	client, err := httpx.NewClient(
		httpx.WithCompression(),
		httpx.WithRetry(retry.WithMaxAttempts(3)),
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
			cache.WithStaleIfError(5*time.Minute),
		),
		httpx.WithLifecycle(&background),
		httpx.WithRetry(
			retry.WithMaxAttempts(3),
			retry.WithBackoff(100*time.Millisecond, 5*time.Second, 2.0),
		),
		httpx.WithCircuitBreaker(
			breaker.WithFailureThreshold(5),
			breaker.WithOpenTimeout(30*time.Second),
		),
		httpx.WithConcurrencyLimit(10),
		httpx.WithRateLimit(100, 200),
		httpx.WithAuth("https://api.example.com", auth.NewBearer("my-token")),
		httpx.WithMetrics(&metrics.CountingHook{}),
		httpx.WithTimeout(30*time.Second),
	)
	if err != nil {
		fmt.Println(err)
		return
	}

	fmt.Println("full client created, timeout", client.Timeout)
	// Output: full client created, timeout 30s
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
	user, _, err := httpx.Get[User](ctx, srv.Client(), srv.URL)
	if err != nil {
		fmt.Println(err)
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
	user, _, err := httpx.Post[User](ctx, srv.Client(), srv.URL, CreateReq{Name: "Bob"})
	if err != nil {
		fmt.Println(err)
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
	user, _, err := httpx.Do[User](srv.Client(), req)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Printf("name: %s\n", user.Name)

	// Output: name: Charlie
}

func ExampleTransportStack() {
	client, err := httpx.NewClient(
		httpx.WithCompression(),
		httpx.WithRetry(retry.WithMaxAttempts(3)),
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
			httpx.WithCache(nil, cache.WithStaleWhileRevalidate(time.Minute)),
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

// signing is a transport of the application's own. It signs what is sent, so it
// belongs beneath everything that changes or repeats a request.
type signing struct {
	next http.RoundTripper
}

func (s *signing) RoundTrip(req *http.Request) (*http.Response, error) {
	signed := req.Clone(req.Context())
	signed.Header.Set("Signature", "signed "+req.Header.Get("Accept-Encoding"))
	resp, err := s.next.RoundTrip(signed)
	return resp, err
}

func (s *signing) Unwrap() http.RoundTripper { return s.next }

func (s *signing) CloseIdleConnections() {
	client := http.Client{Transport: s.next}
	client.CloseIdleConnections()
}

// WithLayer puts the application's transport between two that NewClient
// builds: here each attempt is signed, after the compression layer has set
// Accept-Encoding.
func ExampleWithLayer() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, r.Header.Get("Signature"))
	}))
	defer server.Close()

	client, err := httpx.NewClient(
		httpx.WithRetry(),
		httpx.WithCompression(),
		httpx.WithLayer(httpx.InsideCompression, func(next http.RoundTripper) (http.RoundTripper, error) {
			layer := &signing{next: next}
			return layer, nil
		}),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer client.CloseIdleConnections()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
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
	fmt.Printf("%s\n", body)

	// Output: signed gzip, deflate
}

// A policy that returns http.ErrUseLastResponse follows no redirect: the
// caller gets the 3xx response itself.
func ExampleWithCheckRedirect() {
	server := httptest.NewServer(http.RedirectHandler("/login", http.StatusFound))
	defer server.Close()

	client, err := httpx.NewStandard(
		httpx.WithCheckRedirect(func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer client.CloseIdleConnections()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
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
	fmt.Println(resp.StatusCode, resp.Header.Get("Location"))

	// Output: 302 /login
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
		compressed, err := compress.New(http.DefaultTransport)
		if err != nil {
			return err
		}
		retrying, err := retry.New(compressed, retry.WithMaxAttempts(3))
		if err != nil {
			return err
		}
		caching, err := cache.New(retrying, nil)
		if err != nil {
			return err
		}
		// The cache is this code's to close: a Lifecycle owns only what
		// NewClient builds.
		defer func() { err = errors.Join(err, caching.Close()) }()
		client, err := httpx.NewClient(
			httpx.WithTransport(caching),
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

// Check the status of a response the caller streams, which the typed helpers
// would read whole.
func ExampleCheckStatus() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "export expired", http.StatusGone)
	}))
	defer srv.Close()
	client := &http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()

	download := func(ctx context.Context, w io.Writer) (err error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, resp.Body.Close()) }()
		err = httpx.CheckStatus(resp)
		if err != nil {
			return err
		}
		_, err = io.Copy(w, resp.Body)
		return err
	}
	err := download(context.Background(), io.Discard)
	statusErr, isStatus := errors.AsType[*httpx.StatusError](err)
	if isStatus && statusErr.StatusCode == http.StatusGone {
		fmt.Println(statusErr)
	}
	// Output: httpx: GET: HTTP 410 Gone
}

// Bound the shutdown: a store or a transport that ignores cancellation must not
// hold the process.
func ExampleLifecycle_Shutdown() {
	var background httpx.Lifecycle
	client, err := httpx.NewStandard(
		httpx.WithCache(nil, cache.WithStaleWhileRevalidate(time.Minute)),
		httpx.WithLifecycle(&background),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer client.CloseIdleConnections()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err = background.Shutdown(ctx)
	fmt.Println("stopped:", err == nil)
	// Output: stopped: true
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

// With a server pause, a 429 holds back every request to its origin. One whose
// deadline comes before the pause ends fails at once.
func ExampleWithRateLimit() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()

	client, err := httpx.NewClient(
		httpx.WithRetry(),
		httpx.WithRateLimit(5, 5, limit.WithWait(), limit.WithServerPause(30*time.Second)),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for range 2 {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
		if err != nil {
			fmt.Println(err)
			return
		}
		resp, err := client.Do(req)
		if err != nil {
			fmt.Println("refused:", errors.Is(err, limit.ErrRateLimited))
			continue
		}
		fmt.Println("HTTP", resp.StatusCode)
		err = resp.Body.Close()
		if err != nil {
			fmt.Println(err)
			return
		}
	}
	// Output:
	// HTTP 429
	// refused: true
}
