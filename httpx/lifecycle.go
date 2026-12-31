package httpx

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"

	"github.com/ashtonian/pkg/httpx/cache"
	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
	"github.com/ashtonian/pkg/httpx/internal/httpbody"
	"github.com/ashtonian/pkg/httpx/internal/shutdown"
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
	mu      sync.Mutex
	builds  []*buildOwner
	stopped chan struct{} // nil until the first Close; closed once every build has stopped
	err     error         // set before stopped is closed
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

// Close stops every registered build. It cancels the background revalidations
// of every build's cache, then takes the builds newest first: it waits for the
// build's revalidations and closes the idle connections of the base transport
// it constructed.
// Close is idempotent and safe for concurrent use: every call returns once
// the work has stopped. Builds given l afterwards fail.
//
// It waits for as long as a store or a transport of the caller's takes to
// notice that it was cancelled; [Lifecycle.Shutdown] bounds that.
func (l *Lifecycle) Close() error {
	err := l.Shutdown(context.Background())
	return err
}

// Shutdown is Close that waits no longer than ctx: when ctx ends first it
// returns an error wrapping ctx's. The work is cancelled all the same, and what
// is left to release is released once it stops. A later Close or Shutdown waits
// for that again.
func (l *Lifecycle) Shutdown(ctx context.Context) error {
	stopped := l.stop(ctx)
	err := shutdown.Wait(ctx, stopped, "the clients")
	if err != nil {
		return err
	}
	return l.err
}

// stop starts stopping the builds, once, and returns the channel that is closed
// when they have.
func (l *Lifecycle) stop(ctx context.Context) <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopped != nil {
		return l.stopped
	}
	stopped := make(chan struct{})
	l.stopped = stopped
	builds := l.builds
	l.builds = nil
	// Cancel every build before waiting for any: one that does not stop must
	// not keep the others refreshing. An ended context cancels without waiting.
	ended, end := context.WithCancel(ctx)
	end()
	for _, build := range slices.Backward(builds) {
		if build.cache != nil {
			_ = build.cache.Shutdown(ended) // build.stop waits for it and reports
		}
	}
	unbounded := context.WithoutCancel(ctx)
	go func() {
		defer close(stopped)
		var errs []error
		for _, build := range slices.Backward(builds) {
			errs = append(errs, build.stop(unbounded))
		}
		l.err = errors.Join(errs...)
	}()
	return stopped
}

// register hands a completed build to l.
func (l *Lifecycle) register(b *buildOwner) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopped != nil {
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
func (o *buildOwner) stop(ctx context.Context) error {
	var err error
	if o.cache != nil {
		err = o.cache.Shutdown(ctx)
	}
	if o.base != nil {
		o.base.CloseIdleConnections()
	}
	return err
}

// stopOnError releases what a failed build constructed.
func (o *buildOwner) stopOnError(err *error) {
	if *err != nil {
		_ = o.stop(context.Background()) // the build's own error is the one to report
	}
}
