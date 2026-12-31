// Package main demonstrates using httpx to consume a REST API with:
//   - Multiple resource types (User, Device) decoded with Get[T]
//   - Compression (gzip), HTTP caching with conditional revalidation
//   - Auth (bearer token), retry, circuit breaker, rate limiting
//   - Error response handling on 4xx/5xx
//   - 204 No Content from DELETE
//   - Metrics and logging hooks
//
// Usage, from httpx/examples/gin (the repository workspace excludes this
// module, so GOWORK=off builds it against the httpx version in its go.mod):
//
//	# Terminal 1: Start the server
//	GOWORK=off go run ./server
//
//	# Terminal 2: Run the client; -log-level=debug shows the hooks' entries
//	GOWORK=off go run ./client
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/auth"
	"github.com/ashtonian/pkg/httpx/breaker"
	"github.com/ashtonian/pkg/httpx/cache"
	"github.com/ashtonian/pkg/httpx/metrics"
	"github.com/ashtonian/pkg/httpx/retry"

	"github.com/ashtonian/pkg/httpx/examples/gin/internal/logging"
)

const demoToken = "local-httpx-demo"

// ---------------------------------------------------------------------------
// Domain types — must match the server
// ---------------------------------------------------------------------------

type User struct {
	ID        int       `json:"id"`
	Name      string    `json:"name"`
	Email     string    `json:"email"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type Device struct {
	ID       int       `json:"id"`
	Serial   string    `json:"serial"`
	Name     string    `json:"name"`
	Status   string    `json:"status"`
	LastSeen time.Time `json:"last_seen"`
}

type APIError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ---------------------------------------------------------------------------
// Hooks
// ---------------------------------------------------------------------------

// metricsHook counts with httpx's CountingHook and logs the cache events.
// Embedding it leaves the retry event to CountingHook, so this program
// builds against every httpx release whatever OnRetry's parameters are.
type metricsHook struct {
	metrics.CountingHook
	logger    *slog.Logger
	totalTime atomic.Int64
}

func (h *metricsHook) OnResponse(req *http.Request, resp *http.Response, d time.Duration, err error) {
	h.CountingHook.OnResponse(req, resp, d, err)
	h.totalTime.Add(d.Milliseconds())
}
func (h *metricsHook) OnCacheHit(req *http.Request, fresh bool) {
	h.CountingHook.OnCacheHit(req, fresh)
	tag := "fresh"
	if !fresh {
		tag = "stale"
	}
	h.logger.DebugContext(req.Context(), "cache hit", slog.String("freshness", tag), slog.String("path", req.URL.Path))
}
func (h *metricsHook) OnCacheMiss(req *http.Request) {
	h.CountingHook.OnCacheMiss(req)
	h.logger.DebugContext(req.Context(), "cache miss", slog.String("path", req.URL.Path))
}
func (h *metricsHook) Summary() {
	fmt.Println("\n=== Metrics Summary ===")
	fmt.Printf("  Requests:     %d\n", h.Requests.Load())
	fmt.Printf("  Cache Hits:   %d\n", h.CacheHits.Load())
	fmt.Printf("  Cache Misses: %d\n", h.CacheMisses.Load())
	fmt.Printf("  Retries:      %d\n", h.Retries.Load())
	requests := h.Requests.Load()
	if requests > 0 {
		fmt.Printf("  Avg Latency:  %dms\n", h.totalTime.Load()/requests)
	}
}

// loggingHook receives redacted snapshots from httpx's logging layer.
type loggingHook struct {
	logger *slog.Logger
}

func (h *loggingHook) LogRequest(req *http.Request) {
	h.logger.DebugContext(req.Context(), "sending request", slog.String("method", req.Method), slog.String("path", req.URL.Path))
}

func (h *loggingHook) LogResponse(req *http.Request, resp *http.Response, d time.Duration, err error) {
	if err != nil {
		h.logger.WarnContext(req.Context(), "request", slog.String("path", req.URL.Path), slog.Duration("duration", d), slog.Any("error", err))
		return
	}
	h.logger.InfoContext(req.Context(), "request",
		slog.String("method", req.Method),
		slog.String("path", req.URL.Path),
		slog.Int("status", resp.StatusCode),
		slog.Duration("duration", d),
	)
}

// ---------------------------------------------------------------------------
// Main
// ---------------------------------------------------------------------------

type clientConfig struct {
	baseURL  string
	deadline time.Duration
	logLevel string
	token    string
}

func main() {
	var cfg clientConfig
	flag.StringVar(&cfg.baseURL, "base-url", "http://127.0.0.1:8080", "example server URL")
	flag.DurationVar(&cfg.deadline, "deadline", 2*time.Minute, "deadline for the entire demonstration")
	flag.StringVar(&cfg.logLevel, "log-level", "warn", "log level: trace, debug, info, warn or error")
	flag.Parse()
	cfg.token = os.Getenv("HTTPX_EXAMPLE_TOKEN")
	if cfg.token == "" {
		cfg.token = demoToken
	}

	level := new(slog.LevelVar)
	logger := logging.New(os.Stderr, level)
	err := run(logger, level, cfg)
	if err != nil {
		logger.Error("running example client", slog.Any("error", err))
		os.Exit(1)
	}
}

// run bounds the whole demonstration by the configured deadline.
func run(logger *slog.Logger, level *slog.LevelVar, cfg clientConfig) error {
	if cfg.deadline <= 0 {
		err := errors.New("deadline must be positive")
		return err
	}
	parsedLevel, err := logging.ParseLevel(cfg.logLevel)
	if err != nil {
		return err
	}
	level.Set(parsedLevel)

	ctx, cancel := context.WithTimeout(context.Background(), cfg.deadline)
	defer cancel()
	err = logging.Starting(ctx, logger, "httpx-example-client", parsedLevel,
		slog.String("base_url", cfg.baseURL),
		slog.Duration("deadline", cfg.deadline),
		slog.Bool("token_from_environment", cfg.token != demoToken),
	)
	if err != nil {
		err = fmt.Errorf("writing startup entry: %w", err)
		return err
	}
	baseURL := strings.TrimRight(cfg.baseURL, "/")
	err = demonstrate(ctx, logger, baseURL, cfg.token)
	return err
}

func demonstrate(ctx context.Context, logger *slog.Logger, baseURL, token string) (err error) {
	hook := &metricsHook{logger: logger}

	// Compose the features exercised by this example. Choose limits for your API.
	// All transports compose at the HTTP level; the typed helpers (Get[T],
	// Post[T], etc.) handle encoding/decoding on top.
	var life httpx.Lifecycle
	client, err := httpx.NewClient(
		httpx.WithLifecycle(&life),
		httpx.WithCompression(),
		httpx.WithCache(nil,
			cache.WithStaleIfError(5*time.Minute),
			cache.WithStaleWhileRevalidate(30*time.Second),
			cache.WithHook(hook),
		),
		httpx.WithRetry(
			retry.WithMaxAttempts(3),
			retry.WithBackoff(50*time.Millisecond, 2*time.Second, 2.0),
			retry.WithJitter(0.1),
			retry.WithRetryOn(429, 502, 503, 504),
		),
		httpx.WithConcurrencyLimit(10),
		httpx.WithRateLimit(100, 200),
		httpx.WithCircuitBreaker(
			breaker.WithFailureThreshold(5),
			breaker.WithSuccessThreshold(2),
			breaker.WithOpenTimeout(10*time.Second),
		),
		httpx.WithAuth(baseURL, auth.NewBearer(token)),
		httpx.WithMetrics(hook),
		httpx.WithLogging(&loggingHook{logger: logger}),
		httpx.WithTimeout(30*time.Second),
	)
	if err != nil {
		err = fmt.Errorf("building client: %w", err)
		return err
	}

	defer func() { err = errors.Join(err, life.Close()) }()

	fmt.Println("=== httpx Example Client ===")
	fmt.Println("Make sure the server is running: GOWORK=off go run ./server")
	fmt.Println()

	// 1. Multiple types + caching + compression
	fmt.Println("--- 1. Multiple Resource Types (User & Device) ---")
	err = testMultipleTypes(ctx, client, baseURL)
	if err != nil {
		return err
	}

	// 2. HTTP cache: fresh hits and conditional revalidation
	fmt.Println("\n--- 2. HTTP Cache ---")
	err = testCache(ctx, client, baseURL)
	if err != nil {
		return err
	}

	// 3. CRUD with typed helpers + 204 No Content
	fmt.Println("\n--- 3. CRUD Operations ---")
	err = testCRUD(ctx, client, baseURL)
	if err != nil {
		return err
	}

	// 4. Error response handling (4xx)
	fmt.Println("\n--- 4. Error Response Handling ---")
	err = testErrorHandling(ctx, client, baseURL)
	if err != nil {
		return err
	}

	// 5. Retry with typed helpers
	fmt.Println("\n--- 5. Retry (Flaky Endpoint) ---")
	err = testRetry(ctx, client, baseURL)
	if err != nil {
		return err
	}

	// 6. Concurrent requests through the limiter
	fmt.Println("\n--- 6. Concurrent Requests ---")
	err = testConcurrency(ctx, client, baseURL)
	if err != nil {
		return err
	}

	hook.Summary()
	return nil
}

// checkResponse checks the status before the helper's error: the body of an
// unexpected status says more than the error, which leaves it out. The helper
// has closed resp.Body, which replays what it read.
func checkResponse(resp *http.Response, requestErr error, wantStatus int) error {
	if resp == nil {
		return requestErr
	}
	if resp.StatusCode != wantStatus {
		body, readErr := httpx.ReadAtMost(resp.Body, 16<<10)
		statusErr := fmt.Errorf("unexpected HTTP %d (want %d): %s", resp.StatusCode, wantStatus, body)
		err := errors.Join(statusErr, requestErr, readErr)
		return err
	}
	return requestErr
}

// testMultipleTypes shows two representations through one client. The server
// sends gzip and the compression transport decodes it before the typed helper;
// resp.Uncompressed reports that decoding, since Content-Encoding is removed.
func testMultipleTypes(ctx context.Context, client *http.Client, baseURL string) error {
	users, resp, err := httpx.Get[[]User](ctx, client, baseURL+"/api/users")
	err = checkResponse(resp, err, http.StatusOK)
	if err != nil {
		err = fmt.Errorf("list users: %w", err)
		return err
	}
	fmt.Printf("  Users:   %d users (status %d, gzip decoded: %t)\n", len(users), resp.StatusCode, resp.Uncompressed)

	devices, resp, err := httpx.Get[[]Device](ctx, client, baseURL+"/api/devices")
	err = checkResponse(resp, err, http.StatusOK)
	if err != nil {
		err = fmt.Errorf("list devices: %w", err)
		return err
	}
	fmt.Printf("  Devices: %d devices (status %d)\n", len(devices), resp.StatusCode)

	device, resp, err := httpx.Get[Device](ctx, client, baseURL+"/api/devices/1")
	err = checkResponse(resp, err, http.StatusOK)
	if err != nil {
		err = fmt.Errorf("get device: %w", err)
		return err
	}
	fmt.Printf("  Device 1: serial=%s name=%q status=%s\n", device.Serial, device.Name, device.Status)
	return nil
}

// testCache exercises a fresh cache hit and forces conditional revalidation.
// no-cache means revalidate before using a stored response, not disable storage.
func testCache(ctx context.Context, client *http.Client, baseURL string) error {
	user, resp, err := httpx.Get[User](ctx, client, baseURL+"/api/users/1")
	err = checkResponse(resp, err, http.StatusOK)
	if err != nil {
		err = fmt.Errorf("get user: %w", err)
		return err
	}
	fmt.Printf("  First:  %d, Name=%s\n", resp.StatusCode, user.Name)

	user2, resp, err := httpx.Get[User](ctx, client, baseURL+"/api/users/1")
	err = checkResponse(resp, err, http.StatusOK)
	if err != nil {
		err = fmt.Errorf("get cached user: %w", err)
		return err
	}
	if !strings.Contains(resp.Header.Get("Cache-Status"), "; hit") {
		err = errors.New("repeat request did not hit the cache")
		return err
	}
	fmt.Printf("  Second: %d, Name=%s, Cache-Status=%s\n", resp.StatusCode, user2.Name, resp.Header.Get("Cache-Status"))

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/users/1", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Cache-Control", "no-cache")
	user3, resp, err := httpx.Do[User](client, req)
	err = checkResponse(resp, err, http.StatusOK)
	if err != nil {
		err = fmt.Errorf("revalidate user: %w", err)
		return err
	}
	if !strings.Contains(resp.Header.Get("Cache-Status"), "fwd-status=304") {
		err = errors.New("conditional request did not revalidate")
		return err
	}
	fmt.Printf("  Revalidated: %d, Name=%s, Cache-Status=%s\n", resp.StatusCode, user3.Name, resp.Header.Get("Cache-Status"))
	return nil
}

// testCRUD checks each status before using the decoded value. A failed POST is
// not replayed automatically: retries of writes need server-side deduplication.
func testCRUD(ctx context.Context, client *http.Client, baseURL string) error {
	type Input struct {
		Name  string `json:"name"`
		Email string `json:"email"`
	}
	created, resp, err := httpx.Post[User](ctx, client, baseURL+"/api/users", Input{Name: "Dave", Email: "dave@example.com"})
	err = checkResponse(resp, err, http.StatusCreated)
	if err != nil {
		err = fmt.Errorf("create user: %w", err)
		return err
	}
	fmt.Printf("  Created: id=%d name=%s (status %d)\n", created.ID, created.Name, resp.StatusCode)

	updated, resp, err := httpx.Put[User](ctx, client, fmt.Sprintf("%s/api/users/%d", baseURL, created.ID), Input{Name: "Dave Updated", Email: "dave.updated@example.com"})
	err = checkResponse(resp, err, http.StatusOK)
	if err != nil {
		err = fmt.Errorf("update user: %w", err)
		return err
	}
	fmt.Printf("  Updated: id=%d name=%s (status %d)\n", updated.ID, updated.Name, resp.StatusCode)

	// Delete leaves the response raw; 204 has no body to decode.
	resp, err = httpx.Delete(ctx, client, fmt.Sprintf("%s/api/users/%d", baseURL, created.ID))
	err = checkResponse(resp, err, http.StatusNoContent)
	if err != nil {
		err = fmt.Errorf("delete user: %w", err)
		return err
	}
	fmt.Printf("  Deleted: status %d (204 = success, no body)\n", resp.StatusCode)
	return nil
}

// readAPIError decodes the API's error from a response with the failed status
// wantStatus, which the call accepted.
func readAPIError(resp *http.Response, requestErr error, wantStatus int) (APIError, error) {
	var apiErr APIError
	err := checkResponse(resp, requestErr, wantStatus)
	if err != nil {
		return apiErr, err
	}
	body, err := httpx.ReadAtMost(resp.Body, 16<<10)
	if err != nil {
		return apiErr, err
	}
	err = json.Unmarshal(body, &apiErr)
	if err != nil {
		return apiErr, err
	}
	return apiErr, nil
}

// An accepted status is a result, not an error: zero T and the response, whose
// body holds the API's own error.
func testErrorHandling(ctx context.Context, client *http.Client, baseURL string) error {
	user, resp, err := httpx.Get[User](ctx, client, baseURL+"/api/users/9999",
		httpx.WithAcceptedStatus(http.StatusNotFound))
	apiErr, err := readAPIError(resp, err, http.StatusNotFound)
	if err != nil {
		err = fmt.Errorf("reading missing-user response: %w", err)
		return err
	}
	if apiErr.Code != "NOT_FOUND" || user.ID != 0 {
		err = fmt.Errorf("unexpected missing-user response: %+v", apiErr)
		return err
	}
	fmt.Printf("  Status: %d, User zero? %v\n", resp.StatusCode, user.ID == 0)
	fmt.Printf("  Error: code=%s message=%q\n", apiErr.Code, apiErr.Message)

	noAuthClient, err := httpx.NewClient(httpx.WithTimeout(5 * time.Second))
	if err != nil {
		return err
	}
	defer noAuthClient.CloseIdleConnections()
	_, resp, err = httpx.Get[User](ctx, noAuthClient, baseURL+"/api/users/1",
		httpx.WithAcceptedStatus(http.StatusUnauthorized))
	apiErr, err = readAPIError(resp, err, http.StatusUnauthorized)
	if err != nil {
		err = fmt.Errorf("reading no-auth response: %w", err)
		return err
	}
	if apiErr.Code != "UNAUTHORIZED" {
		err = fmt.Errorf("unexpected no-auth response: %+v", apiErr)
		return err
	}
	fmt.Printf("  No auth: status %d\n", resp.StatusCode)
	return nil
}

// The server fails every third GET; retries recover without replaying a write.
func testRetry(ctx context.Context, client *http.Client, baseURL string) error {
	type FlakyResp struct {
		Attempt int `json:"attempt"`
	}
	for i := 1; i <= 4; i++ {
		result, resp, err := httpx.Get[FlakyResp](ctx, client, baseURL+"/api/flaky")
		err = checkResponse(resp, err, http.StatusOK)
		if err != nil {
			err = fmt.Errorf("flaky request %d: %w", i, err)
			return err
		}
		fmt.Printf("  Request %d: status=%d attempt=%d\n", i, resp.StatusCode, result.Attempt)
	}
	return nil
}

func testConcurrency(ctx context.Context, client *http.Client, baseURL string) error {
	var wg sync.WaitGroup
	start := time.Now()
	results := make(chan error, 20)
	for i := range 20 {
		wg.Go(func() {
			var resp *http.Response
			var err error
			if i%2 == 0 {
				_, resp, err = httpx.Get[User](ctx, client, fmt.Sprintf("%s/api/users/%d", baseURL, (i%3)+1))
			} else {
				_, resp, err = httpx.Get[Device](ctx, client, fmt.Sprintf("%s/api/devices/%d", baseURL, (i%3)+1))
			}
			results <- checkResponse(resp, err, http.StatusOK)
		})
	}
	wg.Wait()
	close(results)
	var requestErrors []error
	for err := range results {
		if err != nil {
			requestErrors = append(requestErrors, err)
		}
	}
	err := errors.Join(requestErrors...)
	if err != nil {
		err = fmt.Errorf("concurrent requests: %w", err)
		return err
	}
	fmt.Printf("  20 concurrent requests completed in %s\n", time.Since(start))
	return nil
}
