package transport

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"syscall"

	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
)

// ErrDestinationRefused identifies a local egress-policy refusal. It is never
// retried or counted as a circuit failure, even with custom classifiers.
var ErrDestinationRefused = errors.New("httpx: destination refused by egress policy")

// EgressPolicy refuses destinations that are not globally reachable, except
// explicitly trusted networks. Construct it once and share it; policies are
// immutable.
type EgressPolicy struct {
	allow  []netip.Prefix
	refuse []netip.Prefix
}

// NewEgressPolicy trusts allow in addition to public addresses. Trust entries
// belong to operator configuration, never to untrusted request input. Invalid
// prefixes grant nothing. IPv4-mapped IPv6 prefixes are normalized to IPv4.
func NewEgressPolicy(allow ...netip.Prefix) *EgressPolicy {
	p := &EgressPolicy{allow: unmapPrefixes(allow)}
	return p
}

// Refuse returns a policy that also refuses prefixes, whatever p trusts: the
// operator's own public networks, say, or a reachable block that only leads to
// a relay. An IPv6 address that carries an IPv4 address in one of them, as
// Permits reads it, is refused too. New reports an invalid prefix, which
// refuses nothing. IPv4-mapped IPv6 prefixes are normalized to IPv4.
func (p *EgressPolicy) Refuse(prefixes ...netip.Prefix) *EgressPolicy {
	stricter := &EgressPolicy{allow: p.allow, refuse: slices.Concat(p.refuse, unmapPrefixes(prefixes))}
	return stricter
}

// unmapPrefixes copies prefixes with each IPv4-mapped IPv6 one as IPv4.
func unmapPrefixes(prefixes []netip.Prefix) []netip.Prefix {
	unmapped := slices.Clone(prefixes)
	for i, prefix := range unmapped {
		mapped := prefix.Addr().Is4In6() && prefix.Bits() >= 96
		if mapped {
			unmapped[i] = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96).Masked()
		}
	}
	return unmapped
}

func (p *EgressPolicy) validate() error {
	for i, prefix := range p.refuse {
		if !prefix.IsValid() {
			err := cfgerr.Invalid("base transport: prefix %d the egress policy refuses is invalid", i)
			return err
		}
	}
	return nil
}

// Permits reports whether addr may be dialed. A prefix given to Refuse refuses
// every address it contains, and a trusted one permits the rest of its own. Any
// other address must be globally reachable: outside
// every block the IANA IPv4 and IPv6 Special-Purpose Address Registries mark
// as not globally reachable (loopback, private use, shared address space,
// link local, documentation, benchmarking, reserved and others), not
// multicast or broadcast, and for IPv6 inside 2000::/3, the block global
// unicast addresses are assigned from. It must not be 168.63.129.16 either: the
// registries call it reachable, but on an Azure virtual machine it is Azure's
// own platform services.
//
// An IPv6 address that carries an IPv4 address where it can be recovered is
// judged as that IPv4 address, trusted prefixes included: IPv4-mapped
// (::ffff:0:0/96), the NAT64 well-known prefix (64:ff9b::/96) and 6to4
// (2002::/16). Forms whose IPv4 address is deprecated, obfuscated or behind
// an unknown prefix are refused unless trusted: IPv4-compatible (::/96),
// NAT64 local use (64:ff9b:1::/48) and Teredo (2001::/32). A NAT64 gateway
// on a network-specific prefix (RFC 6052 §2.2) looks like global unicast;
// such a gateway or its DNS64 must refuse non-global IPv4 destinations.
func (p *EgressPolicy) Permits(addr netip.Addr) bool {
	if p == nil || !addr.IsValid() {
		return false
	}
	addr = addr.Unmap().WithZone("")
	rule := addressRuleFor(addr)
	embedded := rule.embeddedIPv4(addr)
	if containedIn(p.refuse, addr) || containedIn(p.refuse, embedded) {
		return false
	}
	if containedIn(p.allow, addr) {
		return true
	}
	if slices.Contains(platformAddresses, addr) {
		return false
	}
	if embedded.IsValid() {
		permits := p.Permits(embedded)
		return permits
	}
	permits := rule.verdict == permitAddress
	return permits
}

// containedIn reports whether one of prefixes contains addr.
func containedIn(prefixes []netip.Prefix, addr netip.Addr) bool {
	contained := slices.ContainsFunc(prefixes, func(prefix netip.Prefix) bool {
		contains := prefix.Contains(addr)
		return contains
	})
	return contained
}

// platformAddresses are the addresses in public blocks that a cloud answers on
// inside its own network. No registry lists them, so addressRules cannot.
var platformAddresses = []netip.Addr{ //nolint:gochecknoglobals // immutable table
	// Azure's DNS, DHCP, health probes and VM agent endpoint:
	// https://learn.microsoft.com/azure/virtual-network/what-is-ip-address-168-63-129-16
	netip.MustParseAddr("168.63.129.16"),
}

// addressVerdict is what an addressRule decides for the addresses it covers.
type addressVerdict uint8

const (
	refuseAddress addressVerdict = iota
	permitAddress
	// judgeNAT64 judges the IPv4 address in the last 32 bits (RFC 6052 §2.2).
	judgeNAT64
	// judge6to4 judges the IPv4 address in bits 16-47 (RFC 3056 §2).
	judge6to4
)

type addressRule struct {
	prefix  netip.Prefix
	verdict addressVerdict
}

// addressRules transcribes the IANA IPv4 and IPv6 Special-Purpose Address Space
// registries, as RFC 6890 and RFC 8190 define them and the snapshots in
// testdata hold them, which a test compares it with: every block whose Globally Reachable value is False or N/A, and the
// reachable blocks nested inside those. A terminated entry takes the verdict
// of the block around it. The address-space rules complete it: IPv4 is
// reachable outside these blocks except multicast (RFC 5771); IPv6 only
// inside 2000::/3 (RFC 4291 §2.4, IANA IPv6 Address Space), which refuses
// the deprecated IPv4-compatible ::/96 (RFC 4291 §2.5.5.1), site local
// fec0::/10 (RFC 3879), multicast ff00::/8 and reserved space. The most
// specific rule containing an address decides it.
var addressRules = mostSpecificFirst([]addressRule{ //nolint:gochecknoglobals // immutable registry table, sorted once at package initialization
	{netip.MustParsePrefix("0.0.0.0/0"), permitAddress},
	{netip.MustParsePrefix("0.0.0.0/8"), refuseAddress},          // "This network", RFC 791 §3.2
	{netip.MustParsePrefix("0.0.0.0/32"), refuseAddress},         // "This host on this network", RFC 1122 §3.2.1.3
	{netip.MustParsePrefix("10.0.0.0/8"), refuseAddress},         // Private-Use, RFC 1918
	{netip.MustParsePrefix("100.64.0.0/10"), refuseAddress},      // Shared Address Space, RFC 6598
	{netip.MustParsePrefix("127.0.0.0/8"), refuseAddress},        // Loopback, RFC 1122 §3.2.1.3
	{netip.MustParsePrefix("169.254.0.0/16"), refuseAddress},     // Link Local, RFC 3927
	{netip.MustParsePrefix("172.16.0.0/12"), refuseAddress},      // Private-Use, RFC 1918
	{netip.MustParsePrefix("192.0.0.0/24"), refuseAddress},       // IETF Protocol Assignments, RFC 6890 §2.1
	{netip.MustParsePrefix("192.0.0.0/29"), refuseAddress},       // IPv4 Service Continuity Prefix, RFC 7335
	{netip.MustParsePrefix("192.0.0.8/32"), refuseAddress},       // IPv4 dummy address, RFC 7600
	{netip.MustParsePrefix("192.0.0.9/32"), permitAddress},       // Port Control Protocol Anycast, RFC 7723
	{netip.MustParsePrefix("192.0.0.10/32"), permitAddress},      // TURN Anycast, RFC 8155
	{netip.MustParsePrefix("192.0.0.170/32"), refuseAddress},     // NAT64/DNS64 Discovery, RFC 8880, RFC 7050 §2.2
	{netip.MustParsePrefix("192.0.0.171/32"), refuseAddress},     // NAT64/DNS64 Discovery, RFC 8880, RFC 7050 §2.2
	{netip.MustParsePrefix("192.0.2.0/24"), refuseAddress},       // Documentation (TEST-NET-1), RFC 5737
	{netip.MustParsePrefix("192.88.99.2/32"), refuseAddress},     // 6a44-relay anycast address, RFC 6751
	{netip.MustParsePrefix("192.168.0.0/16"), refuseAddress},     // Private-Use, RFC 1918
	{netip.MustParsePrefix("198.18.0.0/15"), refuseAddress},      // Benchmarking, RFC 2544
	{netip.MustParsePrefix("198.51.100.0/24"), refuseAddress},    // Documentation (TEST-NET-2), RFC 5737
	{netip.MustParsePrefix("203.0.113.0/24"), refuseAddress},     // Documentation (TEST-NET-3), RFC 5737
	{netip.MustParsePrefix("224.0.0.0/4"), refuseAddress},        // Multicast, RFC 5771
	{netip.MustParsePrefix("240.0.0.0/4"), refuseAddress},        // Reserved, RFC 1112 §4
	{netip.MustParsePrefix("255.255.255.255/32"), refuseAddress}, // Limited Broadcast, RFC 8190, RFC 919 §7

	{netip.MustParsePrefix("::/0"), refuseAddress},
	{netip.MustParsePrefix("2000::/3"), permitAddress},        // Global Unicast, RFC 4291 §2.4
	{netip.MustParsePrefix("::1/128"), refuseAddress},         // Loopback Address, RFC 4291
	{netip.MustParsePrefix("::/128"), refuseAddress},          // Unspecified Address, RFC 4291
	{netip.MustParsePrefix("::ffff:0:0/96"), refuseAddress},   // IPv4-mapped Address, RFC 4291; Permits unmaps it first
	{netip.MustParsePrefix("64:ff9b::/96"), judgeNAT64},       // IPv4-IPv6 Translation, RFC 6052
	{netip.MustParsePrefix("64:ff9b:1::/48"), refuseAddress},  // IPv4-IPv6 Translation (local use), RFC 8215
	{netip.MustParsePrefix("100::/64"), refuseAddress},        // Discard-Only Address Block, RFC 6666
	{netip.MustParsePrefix("100:0:0:1::/64"), refuseAddress},  // Dummy IPv6 Prefix, RFC 9780
	{netip.MustParsePrefix("2001::/23"), refuseAddress},       // IETF Protocol Assignments, RFC 2928
	{netip.MustParsePrefix("2001::/32"), refuseAddress},       // TEREDO, RFC 4380, RFC 8190
	{netip.MustParsePrefix("2001:1::1/128"), permitAddress},   // Port Control Protocol Anycast, RFC 7723
	{netip.MustParsePrefix("2001:1::2/128"), permitAddress},   // TURN Anycast, RFC 8155
	{netip.MustParsePrefix("2001:1::3/128"), permitAddress},   // DNS-SD Service Registration Protocol Anycast, RFC 9665
	{netip.MustParsePrefix("2001:2::/48"), refuseAddress},     // Benchmarking, RFC 5180
	{netip.MustParsePrefix("2001:3::/32"), permitAddress},     // AMT, RFC 7450
	{netip.MustParsePrefix("2001:4:112::/48"), permitAddress}, // AS112-v6, RFC 7535
	{netip.MustParsePrefix("2001:20::/28"), permitAddress},    // ORCHIDv2, RFC 7343
	{netip.MustParsePrefix("2001:30::/28"), permitAddress},    // Drone Remote ID Protocol Entity Tags, RFC 9374
	{netip.MustParsePrefix("2001:db8::/32"), refuseAddress},   // Documentation, RFC 3849
	{netip.MustParsePrefix("2002::/16"), judge6to4},           // 6to4, RFC 3056
	{netip.MustParsePrefix("3fff::/20"), refuseAddress},       // Documentation, RFC 9637
	{netip.MustParsePrefix("5f00::/16"), refuseAddress},       // Segment Routing (SRv6) SIDs, RFC 9602
	{netip.MustParsePrefix("fc00::/7"), refuseAddress},        // Unique-Local, RFC 4193, RFC 8190
	{netip.MustParsePrefix("fe80::/10"), refuseAddress},       // Link-Local Unicast, RFC 4291
})

// mostSpecificFirst orders rules by descending prefix length, so the first
// rule containing an address is the most specific one. Registry blocks nest
// or are disjoint, so that rule is unique.
func mostSpecificFirst(rules []addressRule) []addressRule {
	slices.SortStableFunc(rules, func(a, b addressRule) int {
		order := cmp.Compare(b.prefix.Bits(), a.prefix.Bits())
		return order
	})
	return rules
}

// addressRuleFor returns the most specific rule containing addr. Both address
// families have a /0 rule, so a valid address always has one.
func addressRuleFor(addr netip.Addr) addressRule {
	for _, rule := range addressRules {
		if rule.prefix.Contains(addr) {
			return rule
		}
	}
	unmatched := addressRule{verdict: refuseAddress}
	return unmatched
}

// embeddedIPv4 returns the IPv4 address addr is judged as, or the zero Addr for
// one judged as itself.
func (r addressRule) embeddedIPv4(addr netip.Addr) netip.Addr {
	switch r.verdict {
	case judgeNAT64:
		embedded := nat64IPv4(addr)
		return embedded
	case judge6to4:
		embedded := sixToFourIPv4(addr)
		return embedded
	}
	return netip.Addr{}
}

// nat64IPv4 returns the IPv4 address a 64:ff9b::/96 address carries.
func nat64IPv4(addr netip.Addr) netip.Addr {
	octets := addr.As16()
	embedded := netip.AddrFrom4([4]byte(octets[12:16]))
	return embedded
}

// sixToFourIPv4 returns the IPv4 address of the 6to4 border router a
// 2002::/16 address routes through.
func sixToFourIPv4(addr netip.Addr) netip.Addr {
	octets := addr.As16()
	embedded := netip.AddrFrom4([4]byte(octets[2:6]))
	return embedded
}

// CheckURL validates an absolute HTTP(S) URL and refuses blocked literal IPs.
// Hostnames are resolved and checked at dial time by WithEgressPolicy.
// Errors contain no URL path, credentials or query.
func (p *EgressPolicy) CheckURL(raw string) error {
	u, err := url.Parse(raw)
	failed := err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || p == nil
	if failed {
		err = fmt.Errorf("%w: invalid HTTP destination", ErrDestinationRefused)
		return err
	}
	addr, parseErr := netip.ParseAddr(u.Hostname())
	if parseErr == nil && !p.Permits(addr) {
		err = fmt.Errorf("%w: %s", ErrDestinationRefused, addr)
		return err
	}
	if parseErr != nil && strings.HasPrefix(u.Host, "[") {
		err = fmt.Errorf("%w: invalid IP literal", ErrDestinationRefused)
		return err
	}
	return nil
}

// WithEgressPolicy checks resolved addresses immediately before connecting and
// disables proxies, the environment's among them, but the one WithEgressProxy
// names. Permits says which addresses pass; Azure's platform address,
// 168.63.129.16, does not. WithDialer retains its resolver, limits and control
// hook; option order cannot replace the policy. The returned transport must not have
// its dial or proxy fields changed after construction.
func WithEgressPolicy(p *EgressPolicy) Option {
	baseOption := func(cfg *config) {
		cfg.egress, cfg.egressSet = p, true
	}
	return baseOption
}

func (p *EgressPolicy) guard(d *net.Dialer) {
	control, controlContext := d.Control, d.ControlContext
	d.Control = nil
	d.ControlContext = func(ctx context.Context, network, address string, conn syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		addr, parseErr := netip.ParseAddr(host)
		if err != nil || parseErr != nil || !p.Permits(addr) {
			err = fmt.Errorf("%w: %s", ErrDestinationRefused, address)
			return err
		}
		if controlContext != nil {
			err = controlContext(ctx, network, address, conn)
			return err
		}
		if control != nil {
			err = control(network, address, conn)
			return err
		}
		return nil
	}
}
