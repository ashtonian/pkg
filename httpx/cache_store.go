package httpx

import (
	"context"
	"errors"
)

// Cache storage failures.
var (
	// ErrCacheCapacity is a store's Set error for an entry larger than the
	// store can hold. A store returns it only when it holds nothing under
	// the key afterwards, an older entry included, so CacheTransport reports
	// the write and goes on caching: other failures disable the key's stripe.
	ErrCacheCapacity = errors.New("httpx: cache entry exceeds capacity")
	ErrCacheDisabled = errors.New("httpx: cache stripe disabled after storage mutation failure")
)

// CacheOperation identifies storage work without including keys or URLs.
type CacheOperation string

const (
	CacheRead   CacheOperation = "read"
	CacheWrite  CacheOperation = "write"
	CacheDelete CacheOperation = "delete"
)

// CacheError reports best-effort maintenance failures. Its text excludes the
// backend's message, which may contain credentials or private cache keys.
// Unwrap permits errors.Is/As; do not log the unwrapped error without redaction.
type CacheError struct {
	Operation CacheOperation
	err       error
}

func (e *CacheError) Error() string {
	msg := "httpx: cache " + string(e.Operation) + " failed"
	return msg
}
func (e *CacheError) Unwrap() error { return e.err }

// WithOnCacheError observes storage failures synchronously. fn must be quick,
// concurrency-safe and must not call the cache again. No key, URL or body is
// exposed. Use bounded labels such as Operation and errors.Is classifications.
func WithOnCacheError(fn func(context.Context, *CacheError)) CacheOption {
	cacheOption := func(t *CacheTransport) { t.onError = fn }
	return cacheOption
}

func (t *CacheTransport) observeError(ctx context.Context, op CacheOperation, err error) {
	if t.onError != nil {
		t.onError(ctx, &CacheError{Operation: op, err: err})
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
