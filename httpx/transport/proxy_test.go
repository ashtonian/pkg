//go:build unit

package transport

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"testing"

	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
)

func TestWithEgressProxyRefusesWhatItCannotUse(t *testing.T) {
	proxy := &url.URL{Scheme: "http", Host: "proxy.example:3128"}
	policy := WithEgressPolicy(NewEgressPolicy())
	for name, opts := range map[string][]Option{
		"no policy":         {WithEgressProxy(proxy)},
		"no URL":            {policy, WithEgressProxy(nil)},
		"no host":           {policy, WithEgressProxy(&url.URL{Scheme: "http"})},
		"another scheme":    {policy, WithEgressProxy(&url.URL{Scheme: "socks5", Host: "proxy.example", User: url.UserPassword("agent", "hunter2")})},
		"a header callback": {policy, WithEgressProxy(proxy), WithTransportSettings(func(tr *http.Transport) { tr.GetProxyConnectHeader = connectHeader })},
		"a custom dial":     {policy, WithEgressProxy(proxy), WithTransportSettings(func(tr *http.Transport) { tr.DialContext = (&net.Dialer{}).DialContext })},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := New(opts...)
			if !errors.Is(err, cfgerr.ErrInvalid) {
				t.Fatalf("got %v", err)
			}
			message := err.Error()
			if strings.Contains(message, "hunter2") {
				t.Fatalf("the error holds the proxy's password: %v", err)
			}
		})
	}
}

func connectHeader(context.Context, *url.URL, string) (http.Header, error) { return nil, nil }

func TestEgressPolicyRefuse(t *testing.T) {
	trusting := NewEgressPolicy(netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("64:ff9b::/96"))
	policy := trusting.Refuse(netip.MustParsePrefix("10.9.0.0/16"), netip.MustParsePrefix("::ffff:192.0.0.9/128")).
		Refuse(netip.MustParsePrefix("9.9.9.0/24"), netip.MustParsePrefix("2620:fe::/48"))
	for addr, permits := range map[string]bool{
		"10.8.0.1":         true,
		"10.9.0.1":         false,
		"9.9.9.9":          false,
		"9.9.8.9":          true,
		"::ffff:9.9.9.9":   false,
		"64:ff9b::909:909": false,
		"64:ff9b::808:808": true,
		"2002:909:909::1":  false,
		"2002:808:808::1":  true,
		"192.0.0.9":        false,
		"192.0.0.10":       true,
		"2620:fe::fe":      false,
		"2620:fd::fe":      true,
		"127.0.0.1":        false,
	} {
		t.Run(addr, func(t *testing.T) {
			got := policy.Permits(netip.MustParseAddr(addr))
			if got != permits {
				t.Fatalf("Permits(%s) = %t", addr, got)
			}
		})
	}
	stillTrusted := trusting.Permits(netip.MustParseAddr("10.9.0.1"))
	if !stillTrusted {
		t.Fatal("Refuse changed the policy it was called on")
	}
	_, err := New(WithEgressPolicy(NewEgressPolicy().Refuse(netip.Prefix{})))
	if !errors.Is(err, cfgerr.ErrInvalid) {
		t.Fatalf("a prefix that refuses nothing was accepted: %v", err)
	}
}
