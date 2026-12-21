// Package main demonstrates a Gin server with proper HTTP caching headers,
// compression, auth, multiple resource types, and error responses that
// exercise the full httpx transport stack.
package main

import (
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"maps"
	"mime"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/ashtonian/pkg/httpx/examples/gin/internal/logging"
)

// ---------------------------------------------------------------------------
// Domain types
// ---------------------------------------------------------------------------

// User represents a user resource.
type User struct {
	ID        int       `json:"id"`
	Name      string    `json:"name"`
	Email     string    `json:"email"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Device represents an IoT device — a second resource type to demonstrate
// that httpx.Get[User] and httpx.Get[Device] work from the same client.
type Device struct {
	ID       int       `json:"id"`
	Serial   string    `json:"serial"`
	Name     string    `json:"name"`
	Status   string    `json:"status"`
	LastSeen time.Time `json:"last_seen"`
}

// APIError is the structured error body returned on 4xx/5xx.
type APIError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ---------------------------------------------------------------------------
// Stores
// ---------------------------------------------------------------------------

type UserStore struct {
	mu      sync.RWMutex
	users   map[int]*User
	version map[int]int
	nextID  int
}

func NewUserStore() *UserStore {
	now := time.Now()
	store := &UserStore{
		users: map[int]*User{
			1: {ID: 1, Name: "Alice", Email: "alice@example.com", CreatedAt: now, UpdatedAt: now},
			2: {ID: 2, Name: "Bob", Email: "bob@example.com", CreatedAt: now, UpdatedAt: now},
			3: {ID: 3, Name: "Charlie", Email: "charlie@example.com", CreatedAt: now, UpdatedAt: now},
		},
		version: map[int]int{1: 1, 2: 1, 3: 1},
		nextID:  4,
	}
	return store
}

func (s *UserStore) Get(id int) (*User, int, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	u, ok := s.users[id]
	if !ok {
		return nil, 0, false
	}
	snapshot := *u
	return &snapshot, s.version[id], true
}

func (s *UserStore) List() ([]*User, string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	users := make([]*User, 0, len(s.users))
	h := sha256.New()
	for _, id := range slices.Sorted(maps.Keys(s.users)) {
		snapshot := *s.users[id]
		users = append(users, &snapshot)
		// A hash.Hash write cannot fail. Delimit the IDs and versions.
		_, _ = fmt.Fprintf(h, "%d:%d;", id, s.version[id])
	}
	etag := hex.EncodeToString(h.Sum(nil))
	return users, etag
}

func (s *UserStore) Create(name, email string) *User {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	u := &User{ID: s.nextID, Name: name, Email: email, CreatedAt: now, UpdatedAt: now}
	s.users[s.nextID] = u
	s.version[s.nextID] = 1
	s.nextID++
	snapshot := *u
	return &snapshot
}

func (s *UserStore) Update(id int, name, email string) (*User, int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[id]
	if !ok {
		return nil, 0, false
	}
	u.Name = name
	u.Email = email
	u.UpdatedAt = time.Now()
	s.version[id]++
	snapshot := *u
	return &snapshot, s.version[id], true
}

func (s *UserStore) Delete(id int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.users[id]
	if !ok {
		return false
	}
	delete(s.users, id)
	delete(s.version, id)
	return true
}

type DeviceStore struct {
	mu      sync.RWMutex
	devices map[int]*Device
	version map[int]int
}

func NewDeviceStore() *DeviceStore {
	now := time.Now()
	store := &DeviceStore{
		devices: map[int]*Device{
			1: {ID: 1, Serial: "SN-001", Name: "Temp Sensor A", Status: "active", LastSeen: now},
			2: {ID: 2, Serial: "SN-002", Name: "Humidity Probe", Status: "active", LastSeen: now},
			3: {ID: 3, Serial: "SN-003", Name: "Gateway North", Status: "offline", LastSeen: now.Add(-24 * time.Hour)},
		},
		version: map[int]int{1: 1, 2: 1, 3: 1},
	}
	return store
}

func (s *DeviceStore) Get(id int) (*Device, int, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	d, ok := s.devices[id]
	if !ok {
		return nil, 0, false
	}
	snapshot := *d
	return &snapshot, s.version[id], true
}

func (s *DeviceStore) List() ([]*Device, string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	devices := make([]*Device, 0, len(s.devices))
	h := sha256.New()
	for _, id := range slices.Sorted(maps.Keys(s.devices)) {
		snapshot := *s.devices[id]
		devices = append(devices, &snapshot)
		// A hash.Hash write cannot fail. Delimit the IDs and versions.
		_, _ = fmt.Fprintf(h, "%d:%d;", id, s.version[id])
	}
	etag := hex.EncodeToString(h.Sum(nil))
	return devices, etag
}

// ---------------------------------------------------------------------------
// Middleware
// ---------------------------------------------------------------------------

// This local demo token is not a production credential.
const demoToken = "local-httpx-demo"

// authMiddleware checks the Authorization: Bearer header.
func authMiddleware(token string) gin.HandlerFunc {
	middleware := func(c *gin.Context) {
		auth := c.GetHeader("Authorization")
		presented, bearer := strings.CutPrefix(auth, "Bearer ")
		matches := subtle.ConstantTimeCompare([]byte(presented), []byte(token)) == 1
		if !bearer || !matches {
			c.AbortWithStatusJSON(http.StatusUnauthorized, APIError{
				Code: "UNAUTHORIZED", Message: "invalid or missing bearer token",
			})
			return
		}
		c.Next()
	}
	return middleware
}

// requestLogger mints a request ID, returns it in X-Request-ID, and writes one
// entry per request when it finishes. Health checks log at Trace. Bodies are
// never logged: these carry email addresses.
func requestLogger(logger *slog.Logger) gin.HandlerFunc {
	middleware := func(c *gin.Context) {
		start := time.Now()
		id := rand.Text()
		ctx := logging.WithRequestID(c.Request.Context(), id)
		c.Request = c.Request.WithContext(ctx)
		c.Header("X-Request-ID", id)

		c.Next()

		route := c.FullPath()
		level := slog.LevelInfo
		if route == "/health" {
			level = logging.LevelTrace
		}
		if !logger.Enabled(ctx, level) {
			return
		}
		attrs := []slog.Attr{
			slog.String("method", c.Request.Method),
			slog.String("route", route),
			slog.Int("status", c.Writer.Status()),
			slog.Duration("duration", time.Since(start)),
		}
		if logger.Enabled(ctx, slog.LevelDebug) {
			queryNames := slices.Sorted(maps.Keys(c.Request.URL.Query()))
			attrs = append(attrs,
				slog.Int64("request_bytes", c.Request.ContentLength),
				slog.Int("response_bytes", c.Writer.Size()),
				slog.String("client_address", c.ClientIP()),
				slog.Any("query_parameters", queryNames),
			)
		}
		logger.LogAttrs(ctx, level, "request", attrs...)
	}
	return middleware
}

// recoverPanics answers a panicking handler with 500 and logs the panic
// through logger instead of gin's text writer.
func recoverPanics(logger *slog.Logger) gin.HandlerFunc {
	handle := func(c *gin.Context, recovered any) {
		logger.ErrorContext(c.Request.Context(), "handler panic",
			slog.Any("panic", recovered),
			slog.String("stack", string(debug.Stack())),
		)
		c.AbortWithStatusJSON(http.StatusInternalServerError, APIError{
			Code: "INTERNAL", Message: "internal server error",
		})
	}
	recovery := gin.CustomRecoveryWithWriter(nil, handle)
	return recovery
}

// gzipMiddleware covers these buffered JSON routes. It starts a gzip stream
// only when a body is written, so 204 and 304 stay bodyless.
func gzipMiddleware(logger *slog.Logger) gin.HandlerFunc {
	middleware := func(c *gin.Context) {
		c.Writer.Header().Add("Vary", "Accept-Encoding")
		if c.Request.Method == http.MethodHead || !acceptsGzip(c.Request.Header) {
			c.Next()
			return
		}
		w := &gzipWriter{ResponseWriter: c.Writer}
		c.Writer = w
		c.Next()
		if w.writer == nil {
			return
		}
		err := w.writer.Close()
		if err != nil {
			// The response is already committed; log the write failure.
			logger.WarnContext(c.Request.Context(), "finishing gzip response", slog.Any("error", err))
		}
	}
	return middleware
}

func acceptsGzip(header http.Header) bool {
	wildcard := false
	for _, field := range header.Values("Accept-Encoding") {
		for coding := range strings.SplitSeq(field, ",") {
			trimmed := strings.TrimSpace(coding)
			name, params, err := mime.ParseMediaType(trimmed)
			if err != nil {
				continue
			}
			q := 1.0
			raw, ok := params["q"]
			if ok {
				q, err = strconv.ParseFloat(raw, 64)
				if err != nil || !(q >= 0 && q <= 1) {
					q = 0
				}
			}
			switch name {
			case "gzip":
				accepted := q > 0
				return accepted
			case "*":
				wildcard = q > 0
			}
		}
	}
	return wildcard
}

type gzipWriter struct {
	gin.ResponseWriter
	writer *gzip.Writer
}

func (g *gzipWriter) Write(data []byte) (int, error) {
	status := g.Status()
	bodiless := status < 200 || status == http.StatusNoContent || status == http.StatusNotModified
	if bodiless {
		n, err := g.ResponseWriter.Write(data)
		return n, err
	}
	if g.writer == nil {
		g.Header().Set("Content-Encoding", "gzip")
		g.Header().Del("Content-Length")
		g.ResponseWriter.WriteHeaderNow()
		g.writer = gzip.NewWriter(g.ResponseWriter)
	}
	n, err := g.writer.Write(data)
	return n, err
}

func (g *gzipWriter) WriteString(data string) (int, error) {
	n, err := g.Write([]byte(data))
	return n, err
}

// ifNoneMatch reports whether the request's If-None-Match names etag. RFC 9110
// section 13.1.2 compares entity tags weakly, so W/"a" and "a" match, and "*"
// matches any current representation. The header may list several tags across
// several fields.
func ifNoneMatch(header http.Header, etag string) bool {
	want := strings.TrimPrefix(etag, "W/")
	for _, field := range header.Values("If-None-Match") {
		rest := field
		for {
			rest = strings.TrimLeft(rest, " \t,")
			if rest == "" {
				break
			}
			if rest[0] == '*' {
				return true
			}
			rest = strings.TrimPrefix(rest, "W/")
			if !strings.HasPrefix(rest, `"`) {
				// Malformed: read no further in this field.
				break
			}
			closing := strings.IndexByte(rest[1:], '"')
			if closing < 0 {
				break
			}
			tag := rest[:closing+2]
			if tag == want {
				return true
			}
			rest = rest[closing+2:]
		}
	}
	return false
}

func generateETag(prefix string, id, version int) string {
	// A weak validator identifies the same data across gzip and identity encodings.
	etag := fmt.Sprintf(`W/"%s-%d-%d"`, prefix, id, version)
	return etag
}

// ---------------------------------------------------------------------------
// Routes
// ---------------------------------------------------------------------------

func newRouter(token string, logger *slog.Logger) *gin.Engine {
	users := NewUserStore()
	devices := NewDeviceStore()

	r := gin.New()
	r.Use(requestLogger(logger), recoverPanics(logger))

	// Public liveness check for process supervisors: no auth, no caching.
	r.GET("/health", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})

	// All API routes require auth and support gzip.
	api := r.Group("/api", authMiddleware(token), gzipMiddleware(logger))
	{
		// ---------------------------------------------------------------
		// Users
		// ---------------------------------------------------------------

		api.GET("/users", func(c *gin.Context) {
			list, etag := users.List()
			etag = `W/"` + etag + `"`
			c.Header("ETag", etag)
			c.Header("Cache-Control", "private, max-age=10, stale-while-revalidate=30")
			if ifNoneMatch(c.Request.Header, etag) {
				c.Status(http.StatusNotModified)
				return
			}
			c.JSON(http.StatusOK, list)
		})

		api.GET("/users/:id", func(c *gin.Context) {
			id, err := strconv.Atoi(c.Param("id"))
			if err != nil {
				c.JSON(http.StatusBadRequest, APIError{Code: "BAD_REQUEST", Message: "invalid id"})
				return
			}
			user, version, ok := users.Get(id)
			if !ok {
				c.JSON(http.StatusNotFound, APIError{Code: "NOT_FOUND", Message: "user not found"})
				return
			}
			etag := generateETag("user", id, version)
			c.Header("ETag", etag)
			c.Header("Cache-Control", "private, max-age=60, stale-if-error=3600")
			c.Header("Last-Modified", user.UpdatedAt.UTC().Format(http.TimeFormat))
			if ifNoneMatch(c.Request.Header, etag) {
				c.Status(http.StatusNotModified)
				return
			}
			c.JSON(http.StatusOK, user)
		})

		api.POST("/users", func(c *gin.Context) {
			var input struct {
				Name  string `json:"name" binding:"required"`
				Email string `json:"email" binding:"required"`
			}
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
			bindErr := c.ShouldBindJSON(&input)
			if bindErr != nil {
				c.JSON(http.StatusBadRequest, APIError{Code: "VALIDATION", Message: bindErr.Error()})
				return
			}
			user := users.Create(input.Name, input.Email)
			c.Header("Cache-Control", "no-store")
			c.JSON(http.StatusCreated, user)
		})

		api.PUT("/users/:id", func(c *gin.Context) {
			id, err := strconv.Atoi(c.Param("id"))
			if err != nil {
				c.JSON(http.StatusBadRequest, APIError{Code: "BAD_REQUEST", Message: "invalid id"})
				return
			}
			var input struct {
				Name  string `json:"name" binding:"required"`
				Email string `json:"email" binding:"required"`
			}
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
			bindErr := c.ShouldBindJSON(&input)
			if bindErr != nil {
				c.JSON(http.StatusBadRequest, APIError{Code: "VALIDATION", Message: bindErr.Error()})
				return
			}
			user, _, ok := users.Update(id, input.Name, input.Email)
			if !ok {
				c.JSON(http.StatusNotFound, APIError{Code: "NOT_FOUND", Message: "user not found"})
				return
			}
			c.Header("Cache-Control", "no-store")
			c.JSON(http.StatusOK, user)
		})

		api.DELETE("/users/:id", func(c *gin.Context) {
			id, err := strconv.Atoi(c.Param("id"))
			if err != nil {
				c.JSON(http.StatusBadRequest, APIError{Code: "BAD_REQUEST", Message: "invalid id"})
				return
			}
			if !users.Delete(id) {
				c.JSON(http.StatusNotFound, APIError{Code: "NOT_FOUND", Message: "user not found"})
				return
			}
			c.Header("Cache-Control", "no-store")
			c.Status(http.StatusNoContent) // 204 — no body
		})

		// ---------------------------------------------------------------
		// Devices (second resource type)
		// ---------------------------------------------------------------

		api.GET("/devices", func(c *gin.Context) {
			list, etag := devices.List()
			etag = `W/"` + etag + `"`
			c.Header("ETag", etag)
			c.Header("Cache-Control", "private, max-age=30")
			if ifNoneMatch(c.Request.Header, etag) {
				c.Status(http.StatusNotModified)
				return
			}
			c.JSON(http.StatusOK, list)
		})

		api.GET("/devices/:id", func(c *gin.Context) {
			id, err := strconv.Atoi(c.Param("id"))
			if err != nil {
				c.JSON(http.StatusBadRequest, APIError{Code: "BAD_REQUEST", Message: "invalid id"})
				return
			}
			device, version, ok := devices.Get(id)
			if !ok {
				c.JSON(http.StatusNotFound, APIError{Code: "NOT_FOUND", Message: "device not found"})
				return
			}
			etag := generateETag("device", id, version)
			c.Header("ETag", etag)
			c.Header("Cache-Control", "private, max-age=30")
			if ifNoneMatch(c.Request.Header, etag) {
				c.Status(http.StatusNotModified)
				return
			}
			c.JSON(http.StatusOK, device)
		})

		// ---------------------------------------------------------------
		// Flaky endpoint (for retry testing)
		// ---------------------------------------------------------------

		var failCount int
		var failMu sync.Mutex
		api.GET("/flaky", func(c *gin.Context) {
			failMu.Lock()
			failCount++
			count := failCount
			failMu.Unlock()

			if count%3 == 0 {
				c.JSON(http.StatusServiceUnavailable, APIError{
					Code: "UNAVAILABLE", Message: "service temporarily unavailable",
				})
				return
			}
			c.JSON(http.StatusOK, gin.H{"attempt": count})
		})
	}

	return r
}

type serverConfig struct {
	addr            string
	timeout         time.Duration
	idleTimeout     time.Duration
	shutdownTimeout time.Duration
	logLevel        string
	token           string
}

func main() {
	var cfg serverConfig
	flag.StringVar(&cfg.addr, "addr", "127.0.0.1:8080", "listen address (keep this demo on loopback)")
	flag.DurationVar(&cfg.timeout, "timeout", 30*time.Second, "request read and write timeout")
	flag.DurationVar(&cfg.idleTimeout, "idle-timeout", time.Minute, "idle connection timeout")
	flag.DurationVar(&cfg.shutdownTimeout, "shutdown-timeout", 5*time.Second, "graceful shutdown timeout")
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
		logger.Error("running example server", slog.Any("error", err))
		os.Exit(1)
	}
}

// run serves until SIGINT or SIGTERM, then drains in-flight requests for at
// most the shutdown timeout.
func run(logger *slog.Logger, level *slog.LevelVar, cfg serverConfig) error {
	if cfg.timeout <= 0 || cfg.idleTimeout <= 0 || cfg.shutdownTimeout <= 0 {
		err := errors.New("timeouts must be positive")
		return err
	}
	parsedLevel, err := logging.ParseLevel(cfg.logLevel)
	if err != nil {
		return err
	}
	level.Set(parsedLevel)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err = logging.Starting(ctx, logger, "httpx-example-server", parsedLevel,
		slog.String("addr", cfg.addr),
		slog.Duration("timeout", cfg.timeout),
		slog.Duration("idle_timeout", cfg.idleTimeout),
		slog.Duration("shutdown_timeout", cfg.shutdownTimeout),
		slog.Bool("token_from_environment", cfg.token != demoToken),
	)
	if err != nil {
		err = fmt.Errorf("writing startup entry: %w", err)
		return err
	}

	gin.SetMode(gin.ReleaseMode)
	srv := &http.Server{
		Addr:              cfg.addr,
		Handler:           newRouter(cfg.token, logger),
		ReadHeaderTimeout: min(cfg.timeout, 5*time.Second),
		ReadTimeout:       cfg.timeout,
		WriteTimeout:      cfg.timeout,
		IdleTimeout:       cfg.idleTimeout,
		MaxHeaderBytes:    1 << 20,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}
	done := make(chan error, 1)
	go func() { done <- srv.ListenAndServe() }()

	select {
	case err = <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		err = fmt.Errorf("serving %s: %w", cfg.addr, err)
		return err
	case <-ctx.Done():
	}

	logger.Info("shutting down", slog.Duration("shutdown_timeout", cfg.shutdownTimeout))
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.shutdownTimeout)
	defer cancel()
	err = srv.Shutdown(shutdownCtx)
	if err != nil {
		err = fmt.Errorf("shutting down: %w", err)
		return err
	}
	err = <-done
	if !errors.Is(err, http.ErrServerClosed) {
		err = fmt.Errorf("serving %s: %w", cfg.addr, err)
		return err
	}
	return nil
}
