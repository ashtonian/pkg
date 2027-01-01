// Package transport builds the base [http.Transport] an httpx client sends
// through.
//
// [New] returns one with connection pool and timeout defaults for production,
// which its options change.
//
// [WithEgressPolicy] installs an [EgressPolicy] on the dialer, which checks
// every resolved IP before connecting, and disables proxies but the one
// [WithEgressProxy] names. The prefixes a policy trusts are operator
// configuration. A refused destination fails with
// [ErrDestinationRefused], which no httpx layer retries or counts as a circuit
// failure, whatever classifier it is given.
package transport

import (
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
)

// Option configures a base transport.
type Option func(*config)

type config struct {
	*http.Transport
	dialer    *net.Dialer
	egress    *EgressPolicy
	egressSet bool
	// egressProxy is where the policy's connections go when it is set.
	egressProxy    *url.URL
	egressProxySet bool
	configErr      error
}

// New creates a tuned *http.Transport with production defaults.
//
// Default configuration:
//   - MaxIdleConns: 100
//   - MaxIdleConnsPerHost: 10
//   - IdleConnTimeout: 90s
//   - TLSHandshakeTimeout: 10s
//   - ResponseHeaderTimeout: 30s (no per-request bound otherwise — a server
//     that accepts the connection but never sends headers would hang the call)
//   - Proxy: http.ProxyFromEnvironment, which reads HTTP_PROXY, HTTPS_PROXY and
//     NO_PROXY, unless WithEgressPolicy is given
//   - ForceAttemptHTTP2: true
//   - DisableCompression: false: like net/http's default transport, it asks
//     for gzip and decodes it when a request names no Accept-Encoding. A
//     [github.com/ashtonian/pkg/httpx/compress.Transport] above it chooses Accept-Encoding for every
//     request, so this negotiation applies only to clients without one.
//
// Negative counts, durations or buffer sizes and a nil dialer are rejected
// with an error wrapping [github.com/ashtonian/pkg/httpx.ErrInvalidConfig].
func New(opts ...Option) (*http.Transport, error) {
	cfg := defaultConfig()
	for _, opt := range opts {
		opt(cfg)
	}
	if cfg.dialer == nil {
		err := cfgerr.Invalid("base transport: WithDialer requires a non-nil dialer")
		return nil, err
	}
	if cfg.egressSet && cfg.egress == nil {
		err := cfgerr.Invalid("base transport: WithEgressPolicy requires a non-nil policy")
		return nil, err
	}
	if cfg.configErr != nil {
		return nil, cfg.configErr
	}
	// net/http writes the protocols it offers into the config it is given.
	cfg.TLSClientConfig = cfg.TLSClientConfig.Clone()
	if cfg.egress != nil && (cfg.DialContext != nil || cfg.DialTLSContext != nil || cfg.DialTLS != nil) {
		err := cfgerr.Invalid("base transport: egress policy requires WithDialer, not custom transport dial functions")
		return nil, err
	}
	if cfg.egressProxySet && cfg.egress == nil {
		err := cfgerr.Invalid("base transport: WithEgressProxy requires WithEgressPolicy")
		return nil, err
	}
	if cfg.egress != nil {
		err := cfg.guard()
		if err != nil {
			return nil, err
		}
	}
	if cfg.DialContext == nil {
		dialer := *cfg.dialer
		cfg.DialContext = dialer.DialContext
	}
	err := validate(cfg.Transport)
	if err != nil {
		return nil, err
	}
	return cfg.Transport, nil
}

// guard makes the egress policy decide every connection.
func (cfg *config) guard() error {
	err := cfg.egress.validate()
	if err != nil {
		return err
	}
	cfg.Proxy = nil
	if cfg.egressProxySet {
		tunnels, err := newTunnelDialer(cfg)
		if err != nil {
			return err
		}
		cfg.DialContext = tunnels.DialContext
		return nil
	}
	dialer := *cfg.dialer
	cfg.egress.guard(&dialer)
	cfg.DialContext = dialer.DialContext
	return nil
}

// HasEgressPolicy reports whether opts install an egress policy. A builder
// given its own transport asks, since it would drop the policy unseen.
func HasEgressPolicy(opts ...Option) bool {
	cfg := defaultConfig()
	for _, opt := range opts {
		opt(cfg)
	}
	return cfg.egressSet
}

func defaultConfig() *config {
	config := &config{dialer: &net.Dialer{Timeout: defaultDialTimeout, KeepAlive: 30 * time.Second}, Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   10,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ForceAttemptHTTP2:     true,
	}}
	return config
}

func validate(t *http.Transport) error {
	var errs []error
	if t.DialContext == nil {
		errs = append(errs, cfgerr.Invalid("base transport: WithDialer requires a non-nil dialer"))
	}
	for _, c := range []struct {
		name string
		n    int
	}{
		{"WithMaxIdleConns", t.MaxIdleConns},
		{"WithMaxIdleConnsPerHost", t.MaxIdleConnsPerHost},
		{"WithMaxConnsPerHost", t.MaxConnsPerHost},
		{"WithWriteBufferSize", t.WriteBufferSize},
		{"WithReadBufferSize", t.ReadBufferSize},
	} {
		if c.n < 0 {
			errs = append(errs, cfgerr.Invalid("base transport: %s must be >= 0, got %d", c.name, c.n))
		}
	}
	for _, c := range []struct {
		name string
		d    time.Duration
	}{
		{"WithIdleConnTimeout", t.IdleConnTimeout},
		{"WithTLSHandshakeTimeout", t.TLSHandshakeTimeout},
		{"WithResponseHeaderTimeout", t.ResponseHeaderTimeout},
		{"WithExpectContinueTimeout", t.ExpectContinueTimeout},
	} {
		if c.d < 0 {
			errs = append(errs, cfgerr.Invalid("base transport: %s must be >= 0, got %s", c.name, c.d))
		}
	}
	err := errors.Join(errs...)
	return err
}

// WithMaxIdleConns sets the maximum number of idle connections across all hosts.
func WithMaxIdleConns(n int) Option {
	baseOption := func(t *config) {
		t.MaxIdleConns = n
	}
	return baseOption
}

// WithMaxIdleConnsPerHost sets the maximum number of idle connections per host.
func WithMaxIdleConnsPerHost(n int) Option {
	baseOption := func(t *config) {
		t.MaxIdleConnsPerHost = n
	}
	return baseOption
}

// WithIdleConnTimeout sets how long idle connections remain open.
func WithIdleConnTimeout(d time.Duration) Option {
	baseOption := func(t *config) {
		t.IdleConnTimeout = d
	}
	return baseOption
}

// WithTLSHandshakeTimeout sets the TLS handshake timeout.
func WithTLSHandshakeTimeout(d time.Duration) Option {
	baseOption := func(t *config) {
		t.TLSHandshakeTimeout = d
	}
	return baseOption
}

// WithHTTP2 enables HTTP/2 (this is the default).
func WithHTTP2() Option {
	baseOption := func(t *config) {
		t.ForceAttemptHTTP2 = true
	}
	return baseOption
}

// WithDisableHTTP2 disables HTTP/2, forcing HTTP/1.1.
func WithDisableHTTP2() Option {
	baseOption := func(t *config) {
		t.ForceAttemptHTTP2 = false
	}
	return baseOption
}

// WithDialer sets a custom dialer for establishing connections.
func WithDialer(d *net.Dialer) Option {
	baseOption := func(t *config) {
		t.dialer = d
		t.DialContext = nil
	}
	return baseOption
}

// WithTLSConfig sets a custom TLS configuration. [New] copies it, so clients
// given the same one stay independent and it can be used elsewhere.
func WithTLSConfig(cfg *tls.Config) Option {
	baseOption := func(t *config) {
		t.TLSClientConfig = cfg
	}
	return baseOption
}

// WithDisableKeepAlives disables HTTP keep-alives.
// This forces a new connection for each request.
func WithDisableKeepAlives() Option {
	baseOption := func(t *config) {
		t.DisableKeepAlives = true
	}
	return baseOption
}

// WithMaxConnsPerHost limits the total number of connections per host.
// This includes dialing, active, and idle connections.
func WithMaxConnsPerHost(n int) Option {
	baseOption := func(t *config) {
		t.MaxConnsPerHost = n
	}
	return baseOption
}

// WithResponseHeaderTimeout sets the timeout for reading response headers.
func WithResponseHeaderTimeout(d time.Duration) Option {
	baseOption := func(t *config) {
		t.ResponseHeaderTimeout = d
	}
	return baseOption
}

// WithExpectContinueTimeout sets how long the transport waits for a server's
// first response after sending request headers when the request had an
// "Expect: 100-continue" header (default: 1s).
func WithExpectContinueTimeout(d time.Duration) Option {
	baseOption := func(t *config) {
		t.ExpectContinueTimeout = d
	}
	return baseOption
}

// WithWriteBufferSize sets the write buffer size for connections.
func WithWriteBufferSize(size int) Option {
	baseOption := func(t *config) {
		t.WriteBufferSize = size
	}
	return baseOption
}

// WithReadBufferSize sets the read buffer size for connections.
func WithReadBufferSize(size int) Option {
	baseOption := func(t *config) {
		t.ReadBufferSize = size
	}
	return baseOption
}

// WithTransportSettings configures standard transport fields not covered by a
// named option. fn runs during construction. WithEgressPolicy disables the
// proxy it sets and rejects custom DialContext/DialTLS/DialTLSContext functions; use WithDialer
// to compose a resolver or control hook with policy enforcement.
func WithTransportSettings(fn func(*http.Transport)) Option {
	baseOption := func(cfg *config) {
		if fn == nil {
			cfg.configErr = cfgerr.Invalid("base transport: settings callback is nil")
			return
		}
		fn(cfg.Transport)
	}
	return baseOption
}
