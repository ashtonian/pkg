package cache

import (
	"container/list"
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
)

// Cache storage failures.
var (
	// ErrCapacity is a store's Set error for an entry larger than the
	// store can hold. A store returns it only when it holds nothing under
	// the key afterwards, an older entry included, so Transport reports
	// the write and goes on caching: other failures pause the key's stripe.
	ErrCapacity = errors.New("httpx: cache entry exceeds capacity")
	// ErrDisabled is what a lookup reports while its key's stripe pauses after
	// a write or delete that may or may not have happened (see
	// [WithFailurePause]).
	ErrDisabled = errors.New("httpx: cache stripe paused after storage mutation failure")
)

// Operation identifies storage work without including keys or URLs.
type Operation string

const (
	OpRead   Operation = "read"
	OpWrite  Operation = "write"
	OpDelete Operation = "delete"
)

// Error reports best-effort maintenance failures. Its text excludes the
// backend's message, which may contain credentials or private cache keys.
// Unwrap permits errors.Is/As; do not log the unwrapped error without redaction.
type Error struct {
	Operation Operation
	err       error
}

func (e *Error) Error() string {
	msg := "httpx: cache " + string(e.Operation) + " failed"
	return msg
}

func (e *Error) Unwrap() error { return e.err }

// WithOnError observes storage failures synchronously. fn must be quick,
// concurrency-safe and must not call the cache again. No key, URL or body is
// exposed. Use bounded labels such as Operation and errors.Is classifications.
func WithOnError(fn func(context.Context, *Error)) Option {
	cacheOption := func(t *Transport) { t.onError = fn }
	return cacheOption
}

func (t *Transport) observeError(ctx context.Context, op Operation, err error) {
	if t.onError != nil {
		t.onError(ctx, &Error{Operation: op, err: err})
	}
}

func (s *cacheStripe) lock(ctx context.Context) error {
	err := ctx.Err()
	if err != nil {
		return err
	}
	select {
	case s.gate <- struct{}{}:
		err = ctx.Err()
		if err != nil {
			s.unlock()
			return err
		}
		return nil
	case <-ctx.Done():
		err = ctx.Err()
		return err
	}
}

func (s *cacheStripe) unlock() { <-s.gate }

// Store is the storage behind Transport.
//
// A key and a value are opaque to it. Get returns every field of the Response
// that Set was given under exactly that key: the times, and in VaryHeaders the
// names that have no values. Not every value is an HTTP response: the index of a
// resource's Vary variants has StatusCode 0, a nil Header, no ResponseTime and a
// Body of its own format. So a store does not validate, normalize or filter
// values. One that refuses an index keeps taking its key's stripe out of use, and
// one that drops a field makes the transport read its entries as misses, or serve
// the wrong one.
//
// Implementations must be
// safe for concurrent use and must treat stored values as immutable. ttl > 0
// bounds how long an entry may be returned; ttl <= 0 means no expiry.
// Calls must honor ctx and preserve atomic values. A miss is (nil, false, nil);
// a nil Set/Delete error confirms the operation completed. Stores must not
// retain per-request contexts. Shared stores own cross-process invalidation.
//
// Package [github.com/ashtonian/pkg/httpx/cache/cachetest] checks an
// implementation against this contract from the implementation's own tests.
type Store interface {
	Get(ctx context.Context, key string) (*Response, bool, error)
	Set(ctx context.Context, key string, value *Response, ttl time.Duration) error
	Delete(ctx context.Context, key string) error
}

// Response is a response held by Transport. Freshness is derived
// from Header (Cache-Control, Expires, Date, Age) and the request and
// response times (RFC 9111 §4.2).
type Response struct {
	StatusCode   int
	Header       http.Header
	Body         []byte
	RequestTime  time.Time   // when the request that produced it was sent
	ResponseTime time.Time   // when it was received
	VaryHeaders  http.Header // request header values named by the response's Vary
}

// Memory defaults.
const (
	DefaultMemoryMaxEntries       = 1024
	DefaultMemoryMaxBytes   int64 = 64 << 20
)

// Memory is a bounded in-memory Store: it keeps at most maxEntries
// responses and maxBytes of stored bodies and headers, evicting the least
// recently used entry first, and drops entries whose TTL has passed.
type Memory struct {
	maxEntries int
	maxBytes   int64

	mu      sync.Mutex
	bytes   int64
	order   *list.List // front = most recently used
	items   map[string]*list.Element
	queries map[string]map[string]struct{}
}

type memoryCacheEntry struct {
	key     string
	target  string
	value   *Response
	size    int64
	expires time.Time // zero: no expiry
}

// MemoryOption configures a Memory.
type MemoryOption func(*Memory)

// WithMaxEntries caps the number of stored responses.
func WithMaxEntries(n int) MemoryOption {
	memoryCacheOption := func(c *Memory) { c.maxEntries = n }
	return memoryCacheOption
}

// WithMaxBytes caps the total size of stored bodies and headers. A single
// response larger than the cap is not stored.
func WithMaxBytes(n int64) MemoryOption {
	memoryCacheOption := func(c *Memory) { c.maxBytes = n }
	return memoryCacheOption
}

// NewMemory creates a bounded in-memory cache. Defaults:
// DefaultMemoryMaxEntries entries, DefaultMemoryMaxBytes bytes.
func NewMemory(opts ...MemoryOption) (*Memory, error) {
	c := &Memory{
		maxEntries: DefaultMemoryMaxEntries,
		maxBytes:   DefaultMemoryMaxBytes,
		order:      list.New(),
		items:      make(map[string]*list.Element),
		queries:    make(map[string]map[string]struct{}),
	}
	for _, opt := range opts {
		opt(c)
	}
	var errs []error
	if c.maxEntries < 1 {
		errs = append(errs, cfgerr.Invalid("memory cache: WithMaxEntries must be >= 1, got %d", c.maxEntries))
	}
	if c.maxBytes < 1 {
		errs = append(errs, cfgerr.Invalid("memory cache: WithMaxBytes must be >= 1, got %d", c.maxBytes))
	}
	err := errors.Join(errs...)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// Get returns the stored response for key, if it has not expired.
func (c *Memory) Get(ctx context.Context, key string) (*Response, bool, error) {
	err := ctx.Err()
	if err != nil {
		return nil, false, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	err = ctx.Err()
	if err != nil {
		return nil, false, err
	}
	el, ok := c.items[key]
	if !ok {
		return nil, false, nil
	}
	e := el.Value.(*memoryCacheEntry)
	matched := !e.expires.IsZero() && time.Now().After(e.expires)
	if matched {
		c.remove(el)
		return nil, false, nil
	}
	c.order.MoveToFront(el)
	return e.value, true, nil
}

// Set stores value under key for ttl; ttl <= 0 means no expiry (the entry
// still leaves on eviction). Stored values must not be modified afterwards.
func (c *Memory) Set(ctx context.Context, key string, value *Response, ttl time.Duration) error {
	err := c.set(ctx, "", key, value, ttl)
	return err
}

// SetQuery stores a query result and indexes it for [Memory.Delete].
func (c *Memory) SetQuery(ctx context.Context, target, key string, value *Response, ttl time.Duration) error {
	if target == "" || target == key {
		err := cfgerr.Invalid("memory cache: query requires a distinct nonempty target")
		return err
	}
	err := c.set(ctx, target, key, value, ttl)
	return err
}

func (c *Memory) set(ctx context.Context, target, key string, value *Response, ttl time.Duration) error {
	err := ctx.Err()
	if err != nil {
		return err
	}
	size := responseSize(key, value) + int64(len(target))
	c.mu.Lock()
	defer c.mu.Unlock()
	err = ctx.Err()
	if err != nil {
		return err
	}
	el, ok := c.items[key]
	if ok {
		c.remove(el)
	}
	if size > c.maxBytes {
		return ErrCapacity
	}
	if target != "" {
		if c.queries[target] == nil {
			c.queries[target] = make(map[string]struct{})
		}
		c.queries[target][key] = struct{}{}
	}
	e := &memoryCacheEntry{key: key, target: target, value: value, size: size}
	if ttl > 0 {
		e.expires = time.Now().Add(ttl)
	}
	c.items[key] = c.order.PushFront(e)
	c.bytes += size
	for c.order.Len() > c.maxEntries || c.bytes > c.maxBytes {
		c.remove(c.order.Back())
	}
	return nil
}

// Delete removes the target and all QUERY results indexed under it.
func (c *Memory) Delete(ctx context.Context, target string) error {
	err := c.delete(ctx, target, true)
	return err
}

// DeleteEntry removes one representation without invalidating sibling queries.
func (c *Memory) DeleteEntry(ctx context.Context, key string) error {
	err := c.delete(ctx, key, false)
	return err
}

func (c *Memory) delete(ctx context.Context, key string, includeQueries bool) error {
	err := ctx.Err()
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	err = ctx.Err()
	if err != nil {
		return err
	}
	el, ok := c.items[key]
	if ok {
		c.remove(el)
	}
	if includeQueries {
		for query := range c.queries[key] {
			c.remove(c.items[query])
		}
	}
	return nil
}

// Len returns the number of stored responses.
func (c *Memory) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	order := c.order.Len()
	return order
}

// Bytes returns the accounted size of stored responses.
func (c *Memory) Bytes() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bytes
}

func (c *Memory) remove(el *list.Element) {
	e := c.order.Remove(el).(*memoryCacheEntry)
	delete(c.items, e.key)
	if e.target != "" {
		group := c.queries[e.target]
		delete(group, e.key)
		if len(group) == 0 {
			delete(c.queries, e.target)
		}
	}
	c.bytes -= e.size
}

// responseSize approximates the memory a stored response retains: key,
// body and header bytes.
func responseSize(key string, r *Response) int64 {
	n := int64(len(key) + len(r.Body))
	for _, h := range []map[string][]string{r.Header, r.VaryHeaders} {
		for k, vs := range h {
			n += int64(len(k))
			for _, v := range vs {
				n += int64(len(v))
			}
		}
	}
	return n
}
