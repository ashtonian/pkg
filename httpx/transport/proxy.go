package transport

import (
	"bufio"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
)

const (
	// defaultDialTimeout bounds a connection, through a proxy the tunnel's
	// opening included.
	defaultDialTimeout = 30 * time.Second
	// minAddressTimeout is the least one address of a name is given while others
	// wait for their turn, as net.Dialer has it.
	minAddressTimeout = 2 * time.Second
	// maxConnectAnswer bounds the headers of a proxy's answer.
	maxConnectAnswer = 64 << 10
)

// WithEgressProxy sends every connection of a transport with an egress policy
// through the HTTP proxy at proxy, an http or https URL whose user information,
// if any, is sent to it as Basic credentials. It requires WithEgressPolicy;
// WithTransportSettings sets the proxy of a transport without one.
//
// The transport resolves each destination itself and asks the proxy for a
// tunnel (CONNECT) to an address the policy permits, never to the name, which
// the proxy would resolve again. That holds for http destinations too, so the
// proxy must allow CONNECT to their ports. TLS runs through the tunnel to the
// destination.
//
// The proxy is the operator's: the policy does not judge its address, and its
// URL never comes from request input. WithDialer's dialer connects to it, with
// its control hook, and resolves the destinations; its timeout, or 30 seconds,
// bounds a connection from the lookup to the open tunnel. WithTLSConfig applies
// to an https proxy as to the destinations, but for the server's name.
func WithEgressProxy(proxy *url.URL) Option {
	baseOption := func(cfg *config) {
		cfg.egressProxy, cfg.egressProxySet = proxy, true
	}
	return baseOption
}

// tunnelDialer connects to the addresses a policy permits through a proxy.
type tunnelDialer struct {
	policy   *EgressPolicy
	dialer   *net.Dialer
	resolver *net.Resolver
	proxy    string      // host:port
	tls      *tls.Config // nil for an http proxy
	header   http.Header
	timeout  time.Duration
}

func newTunnelDialer(cfg *config) (*tunnelDialer, error) {
	proxy := cfg.egressProxy
	// The URL can hold a password, so no error quotes it.
	usable := proxy != nil && proxy.Hostname() != "" && (proxy.Scheme == "http" || proxy.Scheme == "https")
	if !usable {
		err := cfgerr.Invalid("base transport: WithEgressProxy requires an http or https URL with a host")
		return nil, err
	}
	if cfg.GetProxyConnectHeader != nil || cfg.OnProxyConnectResponse != nil {
		err := cfgerr.Invalid("base transport: WithEgressProxy calls neither GetProxyConnectHeader nor OnProxyConnectResponse")
		return nil, err
	}
	dialer := *cfg.dialer
	d := &tunnelDialer{
		policy: cfg.egress, dialer: &dialer, resolver: cmp.Or(dialer.Resolver, net.DefaultResolver),
		header: http.Header{}, timeout: cmp.Or(dialer.Timeout, defaultDialTimeout),
	}
	port := "80"
	if proxy.Scheme == "https" {
		port = "443"
		d.tls = &tls.Config{MinVersion: tls.VersionTLS12}
		if cfg.TLSClientConfig != nil {
			d.tls = cfg.TLSClientConfig.Clone()
		}
		d.tls.ServerName = proxy.Hostname()
		d.tls.NextProtos = nil // CONNECT over HTTP/1.1
	}
	d.proxy = net.JoinHostPort(proxy.Hostname(), cmp.Or(proxy.Port(), port))
	if cfg.ProxyConnectHeader != nil {
		d.header = cfg.ProxyConnectHeader.Clone()
	}
	if proxy.User != nil {
		password, _ := proxy.User.Password()
		credentials := base64.StdEncoding.EncodeToString([]byte(proxy.User.Username() + ":" + password))
		d.header.Set("Proxy-Authorization", "Basic "+credentials)
	}
	return d, nil
}

// DialContext returns a tunnel to the first address of address's host that the
// policy permits and the proxy reaches.
func (d *tunnelDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, d.timeout)
	defer cancel()
	destinations, err := d.permitted(ctx, address)
	if err != nil {
		return nil, err
	}
	var errs []error
	for i, destination := range destinations {
		tunnel, openErr := d.open(ctx, network, destination, len(destinations)-i)
		if openErr == nil {
			return tunnel, nil
		}
		errs = append(errs, fmt.Errorf("tunnel to %s through the proxy: %w", destination, openErr))
		ended := ctx.Err() != nil
		if ended {
			break
		}
	}
	err = errors.Join(errs...)
	return nil, err
}

// permitted resolves the host of address and returns the addresses the policy
// permits, with its port.
func (d *tunnelDialer) permitted(ctx context.Context, address string) ([]string, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	addrs, err := d.resolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	var destinations []string
	for _, addr := range addrs {
		if d.policy.Permits(addr) {
			literal := addr.Unmap().WithZone("").String()
			destinations = append(destinations, net.JoinHostPort(literal, port))
		}
	}
	if len(destinations) == 0 {
		err = fmt.Errorf("%w: %s", ErrDestinationRefused, address)
		return nil, err
	}
	return destinations, nil
}

// open connects to the proxy and has it open a tunnel to destination, in an
// even share of the time left for the waiting addresses, this one included.
func (d *tunnelDialer) open(ctx context.Context, network, destination string, waiting int) (_ net.Conn, err error) {
	deadline, _ := ctx.Deadline()
	share := max(time.Until(deadline)/time.Duration(waiting), minAddressTimeout)
	ctx, cancel := context.WithTimeout(ctx, share)
	defer cancel()
	conn, err := d.dialer.DialContext(ctx, network, d.proxy)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = conn.Close() // the tunnel's error says more
		}
	}()
	if d.tls != nil {
		secured := tls.Client(conn, d.tls)
		err = secured.HandshakeContext(ctx)
		if err != nil {
			return nil, err
		}
		conn = secured
	}
	// The connection's own calls take no context: its end makes them return.
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	early, err := d.connect(conn, destination)
	if !stop() {
		err = context.Cause(ctx)
	}
	if err != nil {
		return nil, err
	}
	received := early.Buffered()
	if received == 0 {
		return conn, nil
	}
	tunnel := &earlyConn{Conn: conn, early: early}
	return tunnel, nil
}

// connect asks the proxy on conn for a tunnel to destination. The reader it
// returns holds what the destination sent before it was sent anything.
func (d *tunnelDialer) connect(conn net.Conn, destination string) (*bufio.Reader, error) {
	req := &http.Request{
		Method: http.MethodConnect, URL: &url.URL{Opaque: destination}, Host: destination, Header: d.header.Clone(),
	}
	err := req.Write(conn)
	if err != nil {
		return nil, err
	}
	answer := &io.LimitedReader{R: conn, N: maxConnectAnswer}
	reader := bufio.NewReader(answer)
	resp, err := http.ReadResponse(reader, req) //nolint:bodyclose // the tunnel follows the headers: conn, which the caller closes, is all there is to release
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		err = fmt.Errorf("the proxy answered %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
		return nil, err
	}
	return reader, nil
}

// earlyConn reads what arrived with the proxy's answer before the rest.
type earlyConn struct {
	net.Conn
	early *bufio.Reader
}

func (c *earlyConn) Read(p []byte) (int, error) {
	waiting := c.early.Buffered()
	if waiting > 0 {
		n, err := c.early.Read(p)
		return n, err
	}
	n, err := c.Conn.Read(p)
	return n, err
}
