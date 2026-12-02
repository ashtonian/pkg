package core

import (
	"bytes"
	"net/netip"
)

// maxNetworkKey is the length of an IPv6 value's NetworkKey: the family,
// the network address, the prefix length and the address.
const maxNetworkKey = 1 + 16 + 1 + 16

// The family bytes of a NetworkKey, IPv4 first, as PostgreSQL orders the
// families.
const (
	networkFamily4 byte = 4
	networkFamily6 byte = 6
)

// NetworkKey is the order key of an inet or cidr value written as text,
// in any spelling ParseInet reads: bytes that order bytewise as PostgreSQL
// orders inet and cidr values, and are equal exactly where the values are.
// They are the address family (IPv4 before IPv6; an IPv4-mapped IPv6
// address is IPv6, as PostgreSQL holds it), the network address (the
// address with the bits past the prefix length cleared), the prefix
// length, then the address. Keys of one family have one length, so no key
// is a prefix of another.
//
// It is the one order of network values: CompareCanonical and the memory
// provider order them by it, SQLite orders a network key column through it
// (parse_network_key, which quarrysql registers), and PostgreSQL's own inet
// and cidr order (network_cmp) is the same order, which quarry's corpus
// holds every provider to. CockroachDB's is not, and quarry refuses a
// network key there.
func NetworkKey(text string) ([]byte, error) {
	inet, err := ParseInet(text)
	if err != nil {
		return nil, err
	}
	key := appendNetworkKey(make([]byte, 0, maxNetworkKey), inet.Prefix())
	return key, nil
}

// appendNetworkKey appends p's NetworkKey to dst.
func appendNetworkKey(dst []byte, p netip.Prefix) []byte {
	family := networkFamily6
	addr := p.Addr()
	if addr.Is4() {
		family = networkFamily4
	}
	dst = append(dst, family)
	dst = appendAddr(dst, p.Masked().Addr())
	dst = append(dst, byte(p.Bits()))
	dst = appendAddr(dst, addr)
	return dst
}

// appendAddr appends a's bytes to dst: 4 for an IPv4 address, 16 for an
// IPv6 one.
func appendAddr(dst []byte, a netip.Addr) []byte {
	if a.Is4() {
		four := a.As4()
		dst = append(dst, four[:]...)
		return dst
	}
	sixteen := a.As16()
	dst = append(dst, sixteen[:]...)
	return dst
}

// compareNetworkTexts orders a and b, canonical texts of inet or cidr
// values, by their NetworkKeys. ok is false when either is no network
// value.
func compareNetworkTexts(a, b string) (c int, ok bool) {
	x, err := ParseInet(a)
	if err != nil {
		return 0, false
	}
	y, err := ParseInet(b)
	if err != nil {
		return 0, false
	}
	var xKey, yKey [maxNetworkKey]byte
	xk := appendNetworkKey(xKey[:0], x.Prefix())
	yk := appendNetworkKey(yKey[:0], y.Prefix())
	c = bytes.Compare(xk, yk)
	return c, true
}

// IsNetworkType reports a type whose values order by their NetworkKey:
// inet and cidr.
func IsNetworkType(t FieldType) bool {
	network := t == FieldTypeInet || t == FieldTypeCIDR
	return network
}
