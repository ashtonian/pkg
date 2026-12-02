package core

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"reflect"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
)

// Inet is a SQL INET value: an IPv4 or IPv6 host address with an optional
// network prefix length, which is kept with the address's host bits as
// PostgreSQL keeps them. Its canonical text is the address as net/netip
// writes it (RFC 5952 for IPv6, dotted decimal for IPv4), followed by
// "/bits" only when the prefix is shorter than the address: 192.168.0.5,
// 192.168.0.5/24, 2001:db8::1. JSON, text, SQL parameters and cursors use
// it. An IPv4-mapped IPv6 address stays IPv6, as in PostgreSQL. The zero
// value is invalid; use *Inet for nullable values.
type Inet struct{ prefix netip.Prefix }

// ParseInet reads an address or address/bits as net/netip parses them. A
// zone is refused: PostgreSQL has none.
func ParseInet(value string) (Inet, error) {
	if strings.Contains(value, "/") {
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			err = fmt.Errorf("invalid inet %q: %w", value, err)
			return Inet{}, err
		}
		inet := Inet{prefix}
		return inet, nil
	}
	addr, err := netip.ParseAddr(value)
	if err != nil {
		err = fmt.Errorf("invalid inet %q: %w", value, err)
		return Inet{}, err
	}
	inet, err := InetFromAddr(addr)
	if err != nil {
		err = fmt.Errorf("invalid inet %q: %w", value, err)
		return Inet{}, err
	}
	return inet, nil
}

// InetFromAddr is the host address addr, with no shorter prefix. A
// request's remote address is usually unmapped first (netip.Addr.Unmap)
// where the application means IPv4.
func InetFromAddr(addr netip.Addr) (Inet, error) {
	if !addr.IsValid() {
		err := errors.New("the zero netip.Addr is not an address")
		return Inet{}, err
	}
	zone := addr.Zone()
	if zone != "" {
		err := fmt.Errorf("address %s has a zone, which inet cannot hold", addr)
		return Inet{}, err
	}
	inetFromAddr := Inet{netip.PrefixFrom(addr, addr.BitLen())}
	return inetFromAddr, nil
}

// InetFromPrefix is prefix's address with its prefix length, host bits
// kept.
func InetFromPrefix(prefix netip.Prefix) (Inet, error) {
	if !prefix.IsValid() {
		err := errors.New("the netip.Prefix is not valid")
		return Inet{}, err
	}
	inetFromPrefix := Inet{prefix}
	return inetFromPrefix, nil
}

// Prefix is the address and its prefix length; Bits equals the address's
// length for a host address.
func (i Inet) Prefix() netip.Prefix { return i.prefix }

// Addr is the address, host bits included.
func (i Inet) Addr() netip.Addr {
	addr := i.prefix.Addr()
	return addr
}

// IsValid reports whether i holds an address: false for the zero value.
func (i Inet) IsValid() bool {
	isValid := i.prefix.IsValid()
	return isValid
}

// String is the canonical text, or "invalid Inet" for the zero value.
func (i Inet) String() string {
	if !i.prefix.IsValid() {
		return "invalid Inet"
	}
	bits := i.prefix.Bits()
	bitLen := i.prefix.Addr().BitLen()
	if bits == bitLen {
		addr := i.prefix.Addr().String()
		return addr
	}
	prefix := i.prefix.String()
	return prefix
}

func (i Inet) MarshalText() ([]byte, error) {
	if !i.prefix.IsValid() {
		err := errors.New("the zero Inet holds no address; use *Inet for a nullable value")
		return nil, err
	}
	data := []byte(i.String())
	return data, nil
}

func (i *Inet) UnmarshalText(value []byte) error {
	parsed, err := ParseInet(string(value))
	if err != nil {
		return err
	}
	*i = parsed
	return nil
}

func (i Inet) MarshalJSON() ([]byte, error) {
	text, err := i.MarshalText()
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(string(text))
	return data, err
}

func (i *Inet) UnmarshalJSON(value []byte) error {
	text, err := jsonText(value, "an inet", "*Inet")
	if err != nil {
		return err
	}
	err = i.UnmarshalText([]byte(text))
	return err
}

// Value writes the canonical text, which PostgreSQL's INET reads and
// SQLite's TEXT holds.
func (i Inet) Value() (driver.Value, error) {
	text, err := i.MarshalText()
	if err != nil {
		return nil, err
	}
	s := string(text)
	return s, nil
}

// Scan accepts any text ParseInet reads: PostgreSQL's output, abbrev()'s,
// and pgx's, which writes a host address with /32 or /128.
func (i *Inet) Scan(value any) error {
	switch v := value.(type) {
	case string:
		err := i.UnmarshalText([]byte(v))
		return err
	case []byte:
		err := i.UnmarshalText(v)
		return err
	}
	err := fmt.Errorf("scanning %s as an inet: unsupported source type", gowalker.TypeText(reflect.TypeOf(value)))
	return err
}

// CIDR is a SQL CIDR value: a network, an address prefix with no host bits
// set. Its canonical text is address/bits as net/netip writes it, the length
// always present: 192.168.0.0/24, 2001:db8::/32. JSON, text, SQL parameters
// and cursors use it. The zero value is invalid; use *CIDR for nullable
// values.
type CIDR struct{ prefix netip.Prefix }

// ParseCIDR reads address/bits. A value without a length, or with host bits
// set, is refused, as PostgreSQL refuses host bits.
func ParseCIDR(value string) (CIDR, error) {
	if !strings.Contains(value, "/") {
		err := fmt.Errorf("invalid cidr %q: expected address/bits", value)
		return CIDR{}, err
	}
	prefix, err := netip.ParsePrefix(value)
	if err != nil {
		err = fmt.Errorf("invalid cidr %q: %w", value, err)
		return CIDR{}, err
	}
	cidr, err := CIDRFromPrefix(prefix)
	if err != nil {
		err = fmt.Errorf("invalid cidr %q: %w", value, err)
		return CIDR{}, err
	}
	return cidr, nil
}

// CIDRFromPrefix is the network prefix, which must have no host bits set.
func CIDRFromPrefix(prefix netip.Prefix) (CIDR, error) {
	if !prefix.IsValid() {
		err := errors.New("the netip.Prefix is not valid")
		return CIDR{}, err
	}
	masked := prefix.Masked()
	if masked != prefix {
		err := fmt.Errorf("%s has bits set to the right of the mask; the network is %s", prefix, prefix.Masked())
		return CIDR{}, err
	}
	cidrFromPrefix := CIDR{prefix}
	return cidrFromPrefix, nil
}

// Prefix is the network.
func (c CIDR) Prefix() netip.Prefix { return c.prefix }

// IsValid reports whether c holds a network: false for the zero value.
func (c CIDR) IsValid() bool {
	isValid := c.prefix.IsValid()
	return isValid
}

// String is the canonical text, or "invalid CIDR" for the zero value.
func (c CIDR) String() string {
	if !c.prefix.IsValid() {
		return "invalid CIDR"
	}
	prefix := c.prefix.String()
	return prefix
}

func (c CIDR) MarshalText() ([]byte, error) {
	if !c.prefix.IsValid() {
		err := errors.New("the zero CIDR holds no network; use *CIDR for a nullable value")
		return nil, err
	}
	data := []byte(c.String())
	return data, nil
}

func (c *CIDR) UnmarshalText(value []byte) error {
	parsed, err := ParseCIDR(string(value))
	if err != nil {
		return err
	}
	*c = parsed
	return nil
}

func (c CIDR) MarshalJSON() ([]byte, error) {
	text, err := c.MarshalText()
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(string(text))
	return data, err
}

func (c *CIDR) UnmarshalJSON(value []byte) error {
	text, err := jsonText(value, "a cidr", "*CIDR")
	if err != nil {
		return err
	}
	err = c.UnmarshalText([]byte(text))
	return err
}

// Value writes the canonical text, which PostgreSQL's CIDR reads and
// SQLite's TEXT holds.
func (c CIDR) Value() (driver.Value, error) {
	text, err := c.MarshalText()
	if err != nil {
		return nil, err
	}
	s := string(text)
	return s, nil
}

// Scan accepts any text ParseCIDR reads, PostgreSQL's and pgx's included.
func (c *CIDR) Scan(value any) error {
	switch v := value.(type) {
	case string:
		err := c.UnmarshalText([]byte(v))
		return err
	case []byte:
		err := c.UnmarshalText(v)
		return err
	}
	err := fmt.Errorf("scanning %s as a cidr: unsupported source type", gowalker.TypeText(reflect.TypeOf(value)))
	return err
}

// normalizeInet is NormalizeScalar's FieldTypeInet: the canonical text of
// an Inet, a netip.Addr or netip.Prefix, or a string.
func normalizeInet(v any) (string, error) {
	var inet Inet
	var err error
	switch x := v.(type) {
	case Inet:
		inet = x
	case netip.Addr:
		inet, err = InetFromAddr(x)
	case netip.Prefix:
		inet, err = InetFromPrefix(x)
	case string:
		inet, err = ParseInet(x)
	default:
		err = fmt.Errorf("expected inet string, got %s", gowalker.TypeText(reflect.TypeOf(v)))
		return "", err
	}
	if err != nil {
		return "", err
	}
	text, err := inet.MarshalText()
	s := string(text)
	return s, err
}

// normalizeCIDR is NormalizeScalar's FieldTypeCIDR: the canonical text of a
// CIDR, a netip.Prefix or a string.
func normalizeCIDR(v any) (string, error) {
	var cidr CIDR
	var err error
	switch x := v.(type) {
	case CIDR:
		cidr = x
	case netip.Prefix:
		cidr, err = CIDRFromPrefix(x)
	case string:
		cidr, err = ParseCIDR(x)
	default:
		err = fmt.Errorf("expected cidr string, got %s", gowalker.TypeText(reflect.TypeOf(v)))
		return "", err
	}
	if err != nil {
		return "", err
	}
	text, err := cidr.MarshalText()
	s := string(text)
	return s, err
}
