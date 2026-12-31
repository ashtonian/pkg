//go:build integration

package transport

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// connectProxy opens the tunnels it is asked for and records the requests.
type connectProxy struct {
	mu       sync.Mutex
	requests []string // method and target
	auth     string
	refuse   string // the destination it answers 502 for
}

func (p *connectProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.requests = append(p.requests, r.Method+" "+r.RequestURI)
	p.auth = r.Header.Get("Proxy-Authorization")
	p.mu.Unlock()
	if r.Method != http.MethodConnect || r.RequestURI == p.refuse {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	upstream, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(r.Context(), "tcp", r.RequestURI)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer func() { _ = upstream.Close() }()
	client, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer func() { _ = client.Close() }()
	_, err = io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n")
	if err != nil {
		return
	}
	var copies sync.WaitGroup
	copies.Go(func() {
		_, _ = io.Copy(upstream, buffered)
		_ = upstream.Close()
	})
	_, _ = io.Copy(client, upstream)
	_ = client.Close()
	copies.Wait()
}

func (p *connectProxy) seen() ([]string, string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	requests := append([]string(nil), p.requests...)
	return requests, p.auth
}

func proxyURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func proxiedClient(t *testing.T, opts ...Option) *http.Client {
	t.Helper()
	base, err := New(opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(base.CloseIdleConnections)
	client := &http.Client{Transport: base, Timeout: 10 * time.Second}
	return client
}

// answer is what a test reads of a response.
type answer struct {
	host  string // the Host the destination was sent
	proto int
}

func get(t *testing.T, client *http.Client, target string) (answer, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return answer{}, err
	}
	err = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	got := answer{host: resp.Header.Get("Seen-Host"), proto: resp.ProtoMajor}
	return got, nil
}

func portOf(t *testing.T, server *httptest.Server) string {
	t.Helper()
	_, port, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return port
}

func TestEgressProxyTunnelsToPermittedAddresses(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Header().Set("Seen-Host", r.Host) })
	plain := httptest.NewServer(handler)
	defer plain.Close()
	secure := httptest.NewUnstartedServer(handler)
	secure.EnableHTTP2 = true
	secure.StartTLS()
	defer secure.Close()
	roots := x509.NewCertPool()
	roots.AddCert(secure.Certificate())

	for _, tt := range []struct {
		name  string
		start func(http.Handler) *httptest.Server
	}{{"http proxy", httptest.NewServer}, {"https proxy", httptest.NewTLSServer}} {
		t.Run(tt.name, func(t *testing.T) {
			proxy := &connectProxy{}
			server := tt.start(proxy)
			defer server.Close()
			at := proxyURL(t, server.URL)
			at.User = url.UserPassword("agent", "hunter2")
			client := proxiedClient(t,
				WithEgressProxy(at),
				WithEgressPolicy(NewEgressPolicy(netip.MustParsePrefix("127.0.0.1/32"))),
				WithDialer(&net.Dialer{Timeout: 5 * time.Second, Resolver: dnsAnswers(t, [4]byte{10, 0, 0, 7}, [4]byte{127, 0, 0, 1})}),
				WithTLSConfig(&tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}),
			)
			host := "example.com:" + portOf(t, plain)
			got, err := get(t, client, "http://"+host)
			if err != nil {
				t.Fatal(err)
			}
			if got.host != host {
				t.Fatalf("the destination saw host %q", got.host)
			}
			got, err = get(t, client, "https://example.com:"+portOf(t, secure))
			if err != nil {
				t.Fatal(err)
			}
			if got.proto != 2 {
				t.Fatalf("HTTP/%d, though the destination offers HTTP/2", got.proto)
			}
			requests, auth := proxy.seen()
			want := "CONNECT 127.0.0.1:" + portOf(t, plain) + ",CONNECT 127.0.0.1:" + portOf(t, secure)
			saw := strings.Join(requests, ",")
			if saw != want {
				t.Fatalf("the proxy saw %q", requests)
			}
			if auth != "Basic YWdlbnQ6aHVudGVyMg==" {
				t.Fatalf("the proxy saw credentials %q", auth)
			}
		})
	}
}

func TestEgressProxyHearsNothingOfARefusedDestination(t *testing.T) {
	proxy := &connectProxy{}
	server := httptest.NewServer(proxy)
	defer server.Close()
	t.Setenv("HTTP_PROXY", server.URL)
	refused := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("refused destination reached") }))
	defer refused.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.2:"+portOf(t, refused), http.StatusFound)
	}))
	defer redirect.Close()
	client := proxiedClient(t,
		WithEgressPolicy(NewEgressPolicy(netip.MustParsePrefix("127.0.0.1/32"))),
		WithEgressProxy(proxyURL(t, server.URL)),
		WithDialer(&net.Dialer{Timeout: 5 * time.Second, Resolver: dnsAnswers(t, [4]byte{169, 254, 169, 254})}),
	)
	for name, target := range map[string]string{
		"an address":               "http://127.0.0.2:" + portOf(t, refused),
		"a name that resolves one": "http://rebound.invalid:" + portOf(t, refused),
		"an https name":            "https://rebound.invalid:" + portOf(t, refused),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := get(t, client, target)
			if !errors.Is(err, ErrDestinationRefused) {
				t.Fatalf("got %v", err)
			}
			requests, _ := proxy.seen()
			if len(requests) != 0 {
				t.Fatalf("the proxy saw %q", requests)
			}
		})
	}
	_, err := get(t, client, redirect.URL)
	if !errors.Is(err, ErrDestinationRefused) {
		t.Fatalf("redirect: %v", err)
	}
	requests, _ := proxy.seen()
	saw, want := strings.Join(requests, ","), "CONNECT 127.0.0.1:"+portOf(t, redirect)
	if saw != want {
		t.Fatalf("the proxy saw %q", saw)
	}
}

func TestEgressProxyTriesTheNextAddress(t *testing.T) {
	destination := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer destination.Close()
	proxy := &connectProxy{refuse: "127.0.0.2:" + portOf(t, destination)}
	server := httptest.NewServer(proxy)
	defer server.Close()
	at := proxyURL(t, server.URL)
	at.User = url.UserPassword("agent", "hunter2")
	client := func(addresses ...[4]byte) *http.Client {
		client := proxiedClient(t,
			WithEgressPolicy(NewEgressPolicy(netip.MustParsePrefix("127.0.0.0/8"))),
			WithEgressProxy(at),
			WithDialer(&net.Dialer{Timeout: 5 * time.Second, Resolver: dnsAnswers(t, addresses...)}),
		)
		return client
	}
	target := "http://two.invalid:" + portOf(t, destination)
	_, err := get(t, client([4]byte{127, 0, 0, 2}, [4]byte{127, 0, 0, 1}), target)
	if err != nil {
		t.Fatal(err)
	}
	_, err = get(t, client([4]byte{127, 0, 0, 2}), target)
	if err == nil {
		t.Fatal("the proxy reached no address")
	}
	message := err.Error()
	told := strings.Contains(message, "the proxy answered 502 Bad Gateway")
	leaked := strings.Contains(message, "hunter2")
	if !told || leaked || errors.Is(err, ErrDestinationRefused) {
		t.Fatalf("got %v", err)
	}
}

// rawProxy answers each connection with serve and closes it with the test.
func rawProxy(t *testing.T, serve func(net.Conn)) *url.URL {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var serving sync.WaitGroup
	serving.Go(func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			serve(conn)
		}
	})
	t.Cleanup(func() {
		_ = listener.Close()
		serving.Wait()
	})
	at := &url.URL{Scheme: "http", Host: listener.Addr().String()}
	return at
}

func TestEgressProxyThatNeverAnswers(t *testing.T) {
	silent := rawProxy(t, func(net.Conn) {})
	loopback := WithEgressPolicy(NewEgressPolicy(netip.MustParsePrefix("127.0.0.1/32")))
	base, err := New(loopback, WithEgressProxy(silent), WithDialer(&net.Dialer{Timeout: 50 * time.Millisecond}))
	if err != nil {
		t.Fatal(err)
	}
	_, err = base.DialContext(t.Context(), "tcp", "127.0.0.1:80")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the dialer's timeout: %v", err)
	}
	base, err = New(loopback, WithEgressProxy(silent))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(50*time.Millisecond, cancel)
	_, err = base.DialContext(ctx, "tcp", "127.0.0.1:80")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("the caller's context: %v", err)
	}
}

// A destination may speak first, and its bytes can arrive with the proxy's
// answer.
func TestEgressProxyKeepsWhatTheDestinationSentFirst(t *testing.T) {
	eager := rawProxy(t, func(conn net.Conn) {
		_, err := http.ReadRequest(bufio.NewReader(conn))
		if err != nil {
			t.Errorf("CONNECT: %v", err)
			return
		}
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\nearly")
		_, _ = io.WriteString(conn, " and late")
	})
	base, err := New(WithEgressPolicy(NewEgressPolicy(netip.MustParsePrefix("127.0.0.1/32"))), WithEgressProxy(eager))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := base.DialContext(t.Context(), "tcp", "127.0.0.1:80")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	got := make([]byte, len("early and late"))
	_, err = io.ReadFull(conn, got)
	if err != nil || string(got) != "early and late" {
		t.Fatalf("%q, %v", got, err)
	}
}
