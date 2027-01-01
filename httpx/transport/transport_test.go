//go:build unit

package transport

import (
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
)

func TestNewBaseTransport(t *testing.T) {
	transport := httpxtest.Must(New())

	if transport == nil {
		t.Fatal("expected non-nil transport")
	}

	// Check defaults
	if transport.MaxIdleConns != 100 {
		t.Errorf("expected MaxIdleConns 100, got %d", transport.MaxIdleConns)
	}
	if transport.MaxIdleConnsPerHost != 10 {
		t.Errorf("expected MaxIdleConnsPerHost 10, got %d", transport.MaxIdleConnsPerHost)
	}
	if transport.IdleConnTimeout != 90*time.Second {
		t.Errorf("expected IdleConnTimeout 90s, got %v", transport.IdleConnTimeout)
	}
	if transport.TLSHandshakeTimeout != 10*time.Second {
		t.Errorf("expected TLSHandshakeTimeout 10s, got %v", transport.TLSHandshakeTimeout)
	}
	if !transport.ForceAttemptHTTP2 {
		t.Error("expected ForceAttemptHTTP2 to be true")
	}
	if transport.DisableCompression {
		t.Error("expected net/http's transparent gzip to stay enabled")
	}
}

func TestWithMaxIdleConns(t *testing.T) {
	transport := httpxtest.Must(New(WithMaxIdleConns(200)))
	if transport.MaxIdleConns != 200 {
		t.Errorf("expected MaxIdleConns 200, got %d", transport.MaxIdleConns)
	}
}

func TestWithMaxIdleConnsPerHost(t *testing.T) {
	transport := httpxtest.Must(New(WithMaxIdleConnsPerHost(20)))
	if transport.MaxIdleConnsPerHost != 20 {
		t.Errorf("expected MaxIdleConnsPerHost 20, got %d", transport.MaxIdleConnsPerHost)
	}
}

func TestWithIdleConnTimeout(t *testing.T) {
	transport := httpxtest.Must(New(WithIdleConnTimeout(60 * time.Second)))
	if transport.IdleConnTimeout != 60*time.Second {
		t.Errorf("expected IdleConnTimeout 60s, got %v", transport.IdleConnTimeout)
	}
}

func TestWithTLSHandshakeTimeout(t *testing.T) {
	transport := httpxtest.Must(New(WithTLSHandshakeTimeout(5 * time.Second)))
	if transport.TLSHandshakeTimeout != 5*time.Second {
		t.Errorf("expected TLSHandshakeTimeout 5s, got %v", transport.TLSHandshakeTimeout)
	}
}

func TestWithHTTP2(t *testing.T) {
	transport := httpxtest.Must(New(WithDisableHTTP2(), WithHTTP2()))
	if !transport.ForceAttemptHTTP2 {
		t.Error("expected the later WithHTTP2 to set ForceAttemptHTTP2")
	}
}

func TestWithDisableHTTP2(t *testing.T) {
	transport := httpxtest.Must(New(WithDisableHTTP2()))
	if transport.ForceAttemptHTTP2 {
		t.Error("expected ForceAttemptHTTP2 to be false")
	}
}

func TestWithDialer(t *testing.T) {
	dialer := &net.Dialer{
		Timeout: 5 * time.Second,
	}
	transport := httpxtest.Must(New(WithDialer(dialer)))
	if transport.DialContext == nil {
		t.Error("expected DialContext to be set")
	}
}

func TestWithTLSConfig(t *testing.T) {
	tlsConfig := &tls.Config{
		MinVersion: tls.VersionTLS12,
	}
	transport := httpxtest.Must(New(WithTLSConfig(tlsConfig)))
	if transport.TLSClientConfig == nil || transport.TLSClientConfig.MinVersion != tls.VersionTLS12 {
		t.Errorf("TLSClientConfig = %+v, want the one given", transport.TLSClientConfig)
	}
}

func TestTransportsOfOneTLSConfigAreIndependent(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())

	for _, tt := range []struct {
		name string
		with func(*tls.Config) Option
	}{
		{"WithTLSConfig", WithTLSConfig},
		{"WithTransportSettings", func(shared *tls.Config) Option {
			option := WithTransportSettings(func(settings *http.Transport) { settings.TLSClientConfig = shared })
			return option
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			shared := &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
			protocol := func(opts ...Option) string {
				opts = append(opts, tt.with(shared))
				transport := httpxtest.Must(New(opts...))
				defer transport.CloseIdleConnections()
				resp, err := transport.RoundTrip(httpxtest.NewGet(t, server.URL))
				if err != nil {
					t.Fatalf("RoundTrip: %v", err)
				}
				_ = resp.Body.Close()
				return resp.Proto
			}
			first := protocol()
			second := protocol(WithDisableHTTP2())
			if first != "HTTP/2.0" || second != "HTTP/1.1" {
				t.Errorf("spoke %s, then %s without HTTP/2; want HTTP/2.0, then HTTP/1.1", first, second)
			}
			if shared.NextProtos != nil {
				t.Errorf("the caller's config gained NextProtos %v", shared.NextProtos)
			}
		})
	}
}

func TestWithDisableKeepAlives(t *testing.T) {
	transport := httpxtest.Must(New(WithDisableKeepAlives()))
	if !transport.DisableKeepAlives {
		t.Error("expected DisableKeepAlives to be true")
	}
}

func TestWithMaxConnsPerHost(t *testing.T) {
	transport := httpxtest.Must(New(WithMaxConnsPerHost(5)))
	if transport.MaxConnsPerHost != 5 {
		t.Errorf("expected MaxConnsPerHost 5, got %d", transport.MaxConnsPerHost)
	}
}

func TestWithResponseHeaderTimeout(t *testing.T) {
	transport := httpxtest.Must(New(WithResponseHeaderTimeout(30 * time.Second)))
	if transport.ResponseHeaderTimeout != 30*time.Second {
		t.Errorf("expected ResponseHeaderTimeout 30s, got %v", transport.ResponseHeaderTimeout)
	}
}

func TestWithExpectContinueTimeout(t *testing.T) {
	transport := httpxtest.Must(New(WithExpectContinueTimeout(5 * time.Second)))
	if transport.ExpectContinueTimeout != 5*time.Second {
		t.Errorf("expected ExpectContinueTimeout 5s, got %v", transport.ExpectContinueTimeout)
	}
}

func TestWithWriteBufferSize(t *testing.T) {
	transport := httpxtest.Must(New(WithWriteBufferSize(8192)))
	if transport.WriteBufferSize != 8192 {
		t.Errorf("expected WriteBufferSize 8192, got %d", transport.WriteBufferSize)
	}
}

func TestWithReadBufferSize(t *testing.T) {
	transport := httpxtest.Must(New(WithReadBufferSize(8192)))
	if transport.ReadBufferSize != 8192 {
		t.Errorf("expected ReadBufferSize 8192, got %d", transport.ReadBufferSize)
	}
}

func TestMultipleBaseOptions(t *testing.T) {
	transport := httpxtest.Must(New(
		WithMaxIdleConns(200),
		WithMaxIdleConnsPerHost(50),
		WithIdleConnTimeout(120*time.Second),
		WithDisableHTTP2(),
	))

	if transport.MaxIdleConns != 200 {
		t.Errorf("expected MaxIdleConns 200, got %d", transport.MaxIdleConns)
	}
	if transport.MaxIdleConnsPerHost != 50 {
		t.Errorf("expected MaxIdleConnsPerHost 50, got %d", transport.MaxIdleConnsPerHost)
	}
	if transport.IdleConnTimeout != 120*time.Second {
		t.Errorf("expected IdleConnTimeout 120s, got %v", transport.IdleConnTimeout)
	}
	if transport.ForceAttemptHTTP2 {
		t.Error("expected ForceAttemptHTTP2 to be false")
	}
}
