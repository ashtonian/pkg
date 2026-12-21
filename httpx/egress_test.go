//go:build unit

package httpx

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"testing"
)

func TestEgressAddressClasses(t *testing.T) {
	p := NewEgressPolicy()
	for _, raw := range []string{"0.0.0.0", "0.10.20.30", "127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.169.254", "100.64.0.1", "100.127.255.255", "224.0.0.1", "255.255.255.255", "::", "::1", "fc00::1", "fe80::1%eth0", "fec0::1", "ff02::1"} {
		addr := netip.MustParseAddr(raw)
		if p.Permits(addr) {
			t.Errorf("permitted %s", addr)
		}
		unexpected := addr.Is4() && p.Permits(netip.AddrFrom16(addr.As16()))
		if unexpected {
			t.Errorf("permitted mapped %s", addr)
		}
	}
	for _, raw := range []string{"8.8.8.8", "100.128.0.1", "172.32.0.1", "2001:4860:4860::8888"} {
		parseAddr := netip.MustParseAddr(raw)
		if !p.Permits(parseAddr) {
			t.Errorf("refused public %s", raw)
		}
	}
	trusted := NewEgressPolicy(netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("::ffff:192.168.1.0/120"))
	unexpected := !trusted.Permits(netip.MustParseAddr("::ffff:10.1.2.3")) || !trusted.Permits(netip.MustParseAddr("192.168.1.1")) || trusted.Permits(netip.MustParseAddr("192.168.2.1"))
	if unexpected {
		t.Fatal("trusted prefix normalization")
	}
	if p.Permits(netip.Addr{}) {
		t.Fatal("invalid address allowed")
	}
	for _, raw := range []string{"https://127.0.0.1/private?secret=token", "https://[::ffff:10.0.0.1]", "file:///private", "https://[invalid]", "https://user:secret@example.test"} {
		err := p.CheckURL(raw)
		if !errors.Is(err, ErrDestinationRefused) {
			t.Errorf("CheckURL accepted %q", raw)
		}
	}
	err := p.CheckURL("https://public.example/items")
	if err != nil {
		t.Fatal(err)
	}
}

func TestEgressPolicyComposesWithDialer(t *testing.T) {
	for _, policyFirst := range []bool{false, true} {
		calls := 0
		controlled := errors.New("allowed address reached caller control")
		d := &net.Dialer{ControlContext: func(context.Context, string, string, syscall.RawConn) error { calls++; return controlled }}
		opts := []BaseOption{WithDialer(d), WithEgressPolicy(NewEgressPolicy())}
		if policyFirst {
			opts[0], opts[1] = opts[1], opts[0]
		}
		base, err := NewBaseTransport(opts...)
		if err != nil {
			t.Fatal(err)
		}
		if base.Proxy != nil {
			t.Fatal("proxy enabled")
		}
		_, err = base.DialContext(t.Context(), "tcp", "127.0.0.1:1")
		if !errors.Is(err, ErrDestinationRefused) || calls != 0 {
			t.Fatalf("refusal=%v calls=%d", err, calls)
		}
		_, err = base.DialContext(t.Context(), "tcp", "8.8.8.8:443")
		if !errors.Is(err, controlled) || calls != 1 {
			t.Fatalf("caller control lost: %v calls=%d", err, calls)
		}
		if d.ControlContext == nil {
			t.Fatal("mutated caller dialer")
		}
	}
	_, err := NewBaseTransport(WithEgressPolicy(nil))
	if !errors.Is(err, ErrInvalidConfig) {
		t.Fatal(err)
	}
	_, err = NewClient(WithTransport(http.DefaultTransport), WithBaseTransport(WithEgressPolicy(NewEgressPolicy())))
	if !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("ignored egress: %v", err)
	}
}

func TestEgressRefusalNeverRetriesOrTripsCircuit(t *testing.T) {
	calls := 0
	base := stubRoundTripper(func(*http.Request) (*http.Response, error) { calls++; return nil, ErrDestinationRefused })
	breaker := must(NewCircuitTransport(base, WithFailureThreshold(1), WithIsFailure(func(*http.Response, error) bool { return true })))
	retry := must(NewRetryTransport(breaker, WithRetryIf(func(*http.Response, error) bool { return true })))
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.example/items", nil)
	_, err := retry.RoundTrip(req)
	unexpected := !errors.Is(err, ErrDestinationRefused) || calls != 1 || breaker.State(OriginOf(req.URL)) != StateClosed
	if unexpected {
		t.Fatalf("error=%v calls=%d state=%v", err, calls, breaker.State(OriginOf(req.URL)))
	}
}

func TestEgressRejectsAlternateDialPaths(t *testing.T) {
	for _, set := range []func(*http.Transport){
		func(tr *http.Transport) {
			tr.DialContext = func(context.Context, string, string) (net.Conn, error) { return nil, nil }
		},
		func(tr *http.Transport) {
			tr.DialTLSContext = func(context.Context, string, string) (net.Conn, error) { return nil, nil }
		},
		func(tr *http.Transport) {
			//lint:ignore SA1019 Verify that the legacy TLS dial hook cannot bypass egress policy.
			tr.DialTLS = func(string, string) (net.Conn, error) { return nil, nil }
		},
	} {
		_, err := NewBaseTransport(WithTransportSettings(set), WithEgressPolicy(NewEgressPolicy()))
		if !errors.Is(err, ErrInvalidConfig) {
			t.Fatalf("custom dial bypass accepted: %v", err)
		}
	}
	called := false
	base, err := NewBaseTransport(WithTransportSettings(func(tr *http.Transport) {
		tr.DialContext = func(context.Context, string, string) (net.Conn, error) { called = true; return nil, context.Canceled }
	}))
	if err != nil {
		t.Fatal(err)
	}
	_, err = base.DialContext(t.Context(), "tcp", "example.test:80")
	if !called || !errors.Is(err, context.Canceled) {
		t.Fatal(called, err)
	}
}

// egressAddressCase is an address and whether the default policy permits it.
type egressAddressCase struct {
	addr    string
	permits bool
}

// egressAddressCases returns addresses for each block the IANA IPv4 and IPv6
// Special-Purpose Address Registries mark as not globally reachable, inside
// it and just outside it, the reachable blocks nested inside refused ones,
// and the IPv6 forms that carry an IPv4 address.
func egressAddressCases() []egressAddressCase {
	cases := []egressAddressCase{
		// IPv4: "this network", private use, shared address space, loopback,
		// link local, IETF protocol assignments, documentation, benchmarking,
		// multicast, reserved and limited broadcast.
		{"0.0.0.0", false}, {"0.255.255.255", false}, {"1.0.0.0", true},
		{"9.255.255.255", true}, {"10.0.0.0", false}, {"10.255.255.255", false}, {"11.0.0.0", true},
		{"100.63.255.255", true}, {"100.64.0.0", false}, {"100.127.255.255", false}, {"100.128.0.0", true},
		{"126.255.255.255", true}, {"127.0.0.1", false}, {"127.255.255.255", false}, {"128.0.0.0", true},
		{"169.253.255.255", true}, {"169.254.0.0", false}, {"169.254.169.254", false}, {"169.254.255.255", false}, {"169.255.0.0", true},
		{"172.15.255.255", true}, {"172.16.0.0", false}, {"172.31.255.255", false}, {"172.32.0.0", true},
		{"191.255.255.255", true}, {"192.0.0.0", false}, {"192.0.0.7", false}, {"192.0.0.8", false},
		{"192.0.0.9", true}, {"192.0.0.10", true}, {"192.0.0.11", false},
		{"192.0.0.170", false}, {"192.0.0.171", false}, {"192.0.0.255", false}, {"192.0.1.0", true},
		{"192.0.1.255", true}, {"192.0.2.0", false}, {"192.0.2.255", false}, {"192.0.3.0", true},
		{"192.88.99.1", true}, {"192.88.99.2", false}, {"192.88.99.3", true},
		{"192.167.255.255", true}, {"192.168.0.0", false}, {"192.168.255.255", false}, {"192.169.0.0", true},
		{"198.17.255.255", true}, {"198.18.0.0", false}, {"198.19.255.255", false}, {"198.20.0.0", true},
		{"198.51.99.255", true}, {"198.51.100.0", false}, {"198.51.100.255", false}, {"198.51.101.0", true},
		{"203.0.112.255", true}, {"203.0.113.0", false}, {"203.0.113.255", false}, {"203.0.114.0", true},
		{"223.255.255.255", true}, {"224.0.0.0", false}, {"239.255.255.255", false},
		{"240.0.0.0", false}, {"255.255.255.254", false}, {"255.255.255.255", false},
		{"8.8.8.8", true}, {"1.1.1.1", true},

		// IPv6 outside 2000::/3: unspecified, loopback, IPv4-compatible,
		// discard-only, dummy, unique local, link local, site local, multicast
		// and reserved space.
		{"::", false}, {"::1", false}, {"::a9fe:a9fe", false}, {"::808:808", false},
		{"100::1", false}, {"100:0:0:1::1", false},
		{"fc00::1", false}, {"fdff:ffff:ffff:ffff:ffff:ffff:ffff:ffff", false},
		{"fe80::1", false}, {"fe80::1%eth0", false}, {"febf:ffff:ffff:ffff:ffff:ffff:ffff:ffff", false},
		{"fec0::1", false}, {"ff02::1", false}, {"4000::", false}, {"5f00::1", false},
		{"1fff:ffff:ffff:ffff:ffff:ffff:ffff:ffff", false}, {"2000::", true},

		// NAT64: the well-known prefix carries a recoverable IPv4 address; the
		// local-use prefix may not.
		{"64:ff9b::a9fe:a9fe", false}, {"64:ff9b::a00:5", false}, {"64:ff9b::808:808", true},
		{"64:ff9b::1:0:0:0", false}, {"64:ff9b:1::a00:5", false}, {"64:ff9b:1::808:808", false},

		// 2001::/23: Teredo, benchmarking and the deprecated ORCHID block are
		// refused; the anycast, AMT, AS112, ORCHIDv2 and DET blocks are reachable.
		{"2000:ffff:ffff:ffff:ffff:ffff:ffff:ffff", true}, {"2001::1", false},
		{"2001:0:4136:e378:8000:63bf:3fff:fdd2", false},
		{"2001:1::1", true}, {"2001:1::2", true}, {"2001:1::3", true}, {"2001:1::4", false},
		{"2001:2::1", false}, {"2001:3::1", true}, {"2001:3:ffff:ffff:ffff:ffff:ffff:ffff", true},
		{"2001:4:112::1", true}, {"2001:4:113::1", false}, {"2001:10::1", false},
		{"2001:20::1", true}, {"2001:2f:ffff:ffff:ffff:ffff:ffff:ffff", true},
		{"2001:30::1", true}, {"2001:3f:ffff:ffff:ffff:ffff:ffff:ffff", true}, {"2001:40::1", false},
		{"2001:1ff:ffff:ffff:ffff:ffff:ffff:ffff", false}, {"2001:200::1", true},

		// Documentation.
		{"2001:db7:ffff:ffff:ffff:ffff:ffff:ffff", true}, {"2001:db8::1", false},
		{"2001:db8:ffff:ffff:ffff:ffff:ffff:ffff", false}, {"2001:db9::", true},
		{"3ffe:ffff:ffff:ffff:ffff:ffff:ffff:ffff", true}, {"3fff::1", false},
		{"3fff:fff:ffff:ffff:ffff:ffff:ffff:ffff", false}, {"3fff:1000::", true},

		// 6to4 carries the IPv4 address of the site's border router.
		{"2001:ffff:ffff:ffff:ffff:ffff:ffff:ffff", true}, {"2002:a9fe:a9fe::1", false},
		{"2002:a00:5::1", false}, {"2002:808:808::1", true}, {"2003::1", true},

		// Public IPv6, including the AS112 direct delegation block.
		{"2001:4860:4860::8888", true}, {"2606:4700:4700::1111", true}, {"2620:4f:8000::1", true},
	}
	return cases
}

func TestEgressSpecialPurposeAddresses(t *testing.T) {
	policy := NewEgressPolicy()
	for _, tt := range egressAddressCases() {
		t.Run(tt.addr, func(t *testing.T) {
			addr := netip.MustParseAddr(tt.addr)
			got := policy.Permits(addr)
			if got != tt.permits {
				t.Fatalf("Permits(%s) = %t, want %t", addr, got, tt.permits)
			}
		})
	}
}

// An IPv6 address that carries an IPv4 address in a recoverable position
// gets that IPv4 address's verdict.
func TestEgressEmbeddedIPv4TakesItsVerdict(t *testing.T) {
	policy := NewEgressPolicy()
	for _, tt := range egressAddressCases() {
		v4 := netip.MustParseAddr(tt.addr)
		if !v4.Is4() {
			continue
		}
		octets := v4.As4()
		nat64 := netip.MustParseAddr("64:ff9b::").As16()
		copy(nat64[12:], octets[:])
		sixToFour := netip.MustParseAddr("2002::1").As16()
		copy(sixToFour[2:6], octets[:])
		for _, embedded := range []netip.Addr{netip.AddrFrom16(v4.As16()), netip.AddrFrom16(nat64), netip.AddrFrom16(sixToFour)} {
			t.Run(embedded.String(), func(t *testing.T) {
				got := policy.Permits(embedded)
				if got != tt.permits {
					t.Fatalf("Permits(%s) = %t, want %t as %s", embedded, got, tt.permits, v4)
				}
			})
		}
	}
}

// A trusted prefix permits what it contains, including the refused IPv6
// forms, and an embedded IPv4 address it contains.
func TestEgressTrustedPrefixesOverrideRefusals(t *testing.T) {
	tests := []struct {
		trusted string
		addr    string
		permits bool
	}{
		{"10.0.0.0/8", "10.0.0.5", true},
		{"10.0.0.0/8", "::ffff:10.0.0.5", true},
		{"10.0.0.0/8", "64:ff9b::a00:5", true},
		{"10.0.0.0/8", "2002:a00:5::1", true},
		{"10.0.0.0/8", "64:ff9b:1::a00:5", false},
		{"10.0.0.0/8", "::a00:5", false},
		{"10.0.0.0/8", "192.168.0.1", false},
		{"::ffff:192.168.1.0/120", "192.168.1.1", true},
		{"::ffff:192.168.1.0/120", "192.168.2.1", false},
		{"64:ff9b:1::/48", "64:ff9b:1::a00:5", true},
		{"2001::/32", "2001:0:4136:e378:8000:63bf:3fff:fdd2", true},
		{"::/96", "::a9fe:a9fe", true},
		{"2001:db8::/32", "2001:db8::1", true},
		{"2001:db8::/32", "3fff::1", false},
		{"fd00::/8", "fd12::1", true},
		{"fe80::/10", "fe80::1%eth0", true},
	}
	for _, tt := range tests {
		t.Run(tt.trusted+" "+tt.addr, func(t *testing.T) {
			policy := NewEgressPolicy(netip.MustParsePrefix(tt.trusted))
			addr := netip.MustParseAddr(tt.addr)
			got := policy.Permits(addr)
			if got != tt.permits {
				t.Fatalf("Permits(%s) = %t, want %t", addr, got, tt.permits)
			}
		})
	}
}

// The dial guard and CheckURL refuse an address the policy refuses, however
// it is spelled.
func TestEgressRefusesEmbeddedFormsAtEveryCheck(t *testing.T) {
	policy := NewEgressPolicy()
	for _, raw := range []string{"https://[64:ff9b::a9fe:a9fe]/", "https://[2002:a9fe:a9fe::1]/", "https://[::a9fe:a9fe]/", "https://[2001:db8::1]/"} {
		err := policy.CheckURL(raw)
		if !errors.Is(err, ErrDestinationRefused) {
			t.Errorf("CheckURL(%q) = %v", raw, err)
		}
	}
	base, err := NewBaseTransport(WithEgressPolicy(policy))
	if err != nil {
		t.Fatal(err)
	}
	_, err = base.DialContext(t.Context(), "tcp", "[64:ff9b::a9fe:a9fe]:80")
	if !errors.Is(err, ErrDestinationRefused) {
		t.Fatalf("dialed NAT64 metadata address: %v", err)
	}
}
