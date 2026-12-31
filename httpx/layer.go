package httpx

import (
	"fmt"
	"net/http"

	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
)

// Position is a place in the stack [NewClient] builds, for a transport of the
// caller's own ([WithLayer]). Each names the built-in layer directly outside
// it, and is the same place whether the client enables that layer or not.
type Position int

// The positions, from the network to the caller.
const (
	// InsideCompression is directly around the base transport. A layer there
	// sees every network attempt as it is sent, and the response body still
	// encoded: the place to sign a request.
	InsideCompression Position = iota + 1
	// InsideBreaker is around compression. A layer there sees every admitted
	// attempt and the decoded body, and the circuit breaker and the retry judge
	// what it returns: the place to turn a 200 that reports a failure into one.
	InsideBreaker
	// InsideRetry is around the rate and concurrency limits and the breaker. A
	// layer there sees every attempt before it is admitted, and they count it by
	// the origin the layer sends it to: the place to pick another host. The
	// request already has the credentials of the origin it was made for, so
	// remove them for a host that must not see them.
	InsideRetry
	// InsideCache is around retry and hedging. A layer there sees one request
	// for each miss or revalidation, and none for a cache hit.
	InsideCache
	// InsideAuth is around the cache. A layer there sees every request with its
	// credentials, a cache hit included, and what it changes reaches the cache.
	InsideAuth
	// InsideMetrics is around both auth layers. A layer there sees every request
	// before it has credentials.
	InsideMetrics
	// Outermost is around every built-in layer, logging included.
	Outermost
)

// String returns the name of the constant.
func (p Position) String() string {
	switch p {
	case InsideCompression:
		return "InsideCompression"
	case InsideBreaker:
		return "InsideBreaker"
	case InsideRetry:
		return "InsideRetry"
	case InsideCache:
		return "InsideCache"
	case InsideAuth:
		return "InsideAuth"
	case InsideMetrics:
		return "InsideMetrics"
	case Outermost:
		return "Outermost"
	}
	name := fmt.Sprintf("Position(%d)", int(p))
	return name
}

// callerLayer is a transport WithLayer adds.
type callerLayer struct {
	position Position
	wrap     func(http.RoundTripper) (http.RoundTripper, error)
}

// WithLayer adds a transport of the caller's at position. wrap is called once,
// while the client is built, with the transport the new one sends through. Of
// several layers at one position, the first given is the innermost. An error of
// wrap fails the build and is returned as it is, wrapped.
//
// The client calls the layer as net/http calls a RoundTripper, from many
// goroutines. Give it an Unwrap() http.RoundTripper method and a
// CloseIdleConnections() method that forwards, so that [TransportStack] and
// http.Client.CloseIdleConnections reach what is beneath it. What it holds is
// the caller's to release: a [Lifecycle] still closes only the cache and base
// transport the build made, and closes them wherever the layer sits.
func WithLayer(position Position, wrap func(http.RoundTripper) (http.RoundTripper, error)) Option {
	option := func(cfg *clientConfig) {
		cfg.layers = append(cfg.layers, callerLayer{position: position, wrap: wrap})
	}
	return option
}

// validateLayers reports a layer that has no place in the stack or no
// constructor.
func (cfg *clientConfig) validateLayers() error {
	for _, l := range cfg.layers {
		if l.position < InsideCompression || l.position > Outermost {
			err := cfgerr.Invalid("WithLayer: %s is not a position", l.position)
			return err
		}
		if l.wrap == nil {
			err := cfgerr.Invalid("WithLayer: the constructor at %s is nil", l.position)
			return err
		}
	}
	return nil
}

// layersAt is the caller's layers at position, as one layer of the stack.
func (cfg *clientConfig) layersAt(position Position) clientLayer {
	wrap := func(stack http.RoundTripper) (http.RoundTripper, error) {
		for _, l := range cfg.layers {
			if l.position != position {
				continue
			}
			next, err := l.wrap(stack)
			if err != nil {
				return nil, err
			}
			if cfgerr.IsNil(next) {
				err = cfgerr.Invalid("the constructor returned a nil transport")
				return nil, err
			}
			stack = next
		}
		return stack, nil
	}
	name := "layer at " + position.String()
	layer := clientLayer{name: name, enabled: true, wrap: wrap}
	return layer
}
