package httpx

import (
	"errors"
	"net/http"
	"slices"
	"sync"

	"github.com/ashtonian/pkg/httpx/cache"
	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
	"github.com/ashtonian/pkg/httpx/internal/httpbody"
)

// Lifecycle releases what [NewClient], [NewStandard] and [MustNewStandard]
// construct when given [WithLifecycle].
//
// A build registers only what it constructs: the cache.Transport its cache
// layer builds, and the base *http.Transport it builds when the caller supplies
// none. It never registers what the caller supplied or what it can merely reach
// through Unwrap: a WithTransport base, a cache.Store, a auth.TokenSource, an
// auth.Provider or a hook. A transport the caller builds with a constructor,
// [cache.New] included, is the caller's to close.
//
// The zero value is ready to use, and one Lifecycle may own several clients.
// Close it once their callers have stopped; the clients still answer later
// requests, but their caches no longer refresh in the background.
type Lifecycle struct {
	mu     sync.Mutex
	closed bool
	builds []*buildOwner

	once sync.Once
	err  error
}

// WithLifecycle registers what NewClient or NewStandard constructs with l; see
// [Lifecycle]. A nil or closed Lifecycle fails the build with an error wrapping
// ErrInvalidConfig.
func WithLifecycle(l *Lifecycle) Option {
	option := func(cfg *clientConfig) {
		cfg.lifecycle = l
		cfg.lifecycleSet = true
	}
	return option
}

// Close stops every registered build, newest first: it closes the build's
// cache, which cancels its background revalidations and waits for them, then
// closes the idle connections of the base transport it constructed.
// Close is idempotent and safe for concurrent use: every call returns once
// the work has stopped. Builds given l afterwards fail.
func (l *Lifecycle) Close() error {
	l.once.Do(func() {
		l.mu.Lock()
		l.closed = true
		builds := l.builds
		l.builds = nil
		l.mu.Unlock()

		var errs []error
		for _, build := range slices.Backward(builds) {
			errs = append(errs, build.stop())
		}
		l.err = errors.Join(errs...)
	})
	return l.err
}

// register hands a completed build to l.
func (l *Lifecycle) register(b *buildOwner) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		err := cfgerr.Invalid("lifecycle is closed")
		return err
	}
	l.builds = append(l.builds, b)
	return nil
}

// buildOwner is what one build constructed and owns.
type buildOwner struct {
	cache *cache.Transport               // nil when the build has no cache layer
	base  httpbody.IdleConnectionsCloser // nil when the caller supplied the base
}

// ownBase records the base transport the build constructed.
func (o *buildOwner) ownBase(rt http.RoundTripper) {
	c, ok := rt.(httpbody.IdleConnectionsCloser)
	if ok {
		o.base = c
	}
}

// finish registers the build with l, when there is one.
func (o *buildOwner) finish(l *Lifecycle) error {
	if l == nil {
		return nil
	}
	err := l.register(o)
	return err
}

// stop closes the cache, then the idle connections of the owned base: the
// base does not stop while the cache above it may still use it.
func (o *buildOwner) stop() error {
	var err error
	if o.cache != nil {
		err = o.cache.Close()
	}
	if o.base != nil {
		o.base.CloseIdleConnections()
	}
	return err
}

// stopOnError releases what a failed build constructed.
func (o *buildOwner) stopOnError(err *error) {
	if *err != nil {
		_ = o.stop() // the build's own error is the one to report
	}
}
