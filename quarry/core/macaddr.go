package core

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"net"
	"reflect"

	"github.com/ashtonian/pkg/gowalker"
)

// MACAddr is a SQL MACADDR value, a 48-bit hardware address. Its canonical
// text is six lowercase hexadecimal octets separated by colons,
// 08:00:2b:01:02:03, which is PostgreSQL's output. JSON, text, SQL
// parameters and cursors use it. The zero value is invalid; use *MACAddr
// for nullable values.
type MACAddr string

// ParseMACAddr reads the six-octet forms net.ParseMAC reads: colon- or
// hyphen-separated octets, three dot-separated groups of four digits, or
// twelve digits. An EUI-64 or 20-octet address is refused.
func ParseMACAddr(value string) (MACAddr, error) {
	hw, err := parseMAC48(value)
	if err != nil {
		return "", err
	}
	macAddr := MACAddr(hw.String())
	return macAddr, nil
}

func parseMAC48(value string) (net.HardwareAddr, error) {
	hw, err := net.ParseMAC(value)
	if err != nil {
		err = fmt.Errorf("invalid MAC address %q: %w", value, err)
		return nil, err
	}
	if len(hw) != 6 {
		err = fmt.Errorf("invalid MAC address %q: expected 6 octets, got %d", value, len(hw))
		return nil, err
	}
	return hw, nil
}

func (m MACAddr) String() string {
	s := string(m)
	return s
}

// HardwareAddr is the address's octets.
func (m MACAddr) HardwareAddr() (net.HardwareAddr, error) {
	hardwareAddr, err := parseMAC48(string(m))
	return hardwareAddr, err
}

// MarshalText writes the canonical text, also of a MACAddr converted from a
// valid non-canonical string.
func (m MACAddr) MarshalText() ([]byte, error) {
	parsed, err := ParseMACAddr(string(m))
	if err != nil {
		return nil, err
	}
	data := []byte(parsed)
	return data, nil
}

func (m *MACAddr) UnmarshalText(value []byte) error {
	parsed, err := ParseMACAddr(string(value))
	if err != nil {
		return err
	}
	*m = parsed
	return nil
}

func (m MACAddr) MarshalJSON() ([]byte, error) {
	text, err := m.MarshalText()
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(string(text))
	return data, err
}

func (m *MACAddr) UnmarshalJSON(value []byte) error {
	text, err := jsonText(value, "a MAC address", "*MACAddr")
	if err != nil {
		return err
	}
	err = m.UnmarshalText([]byte(text))
	return err
}

// Value writes the canonical text, which PostgreSQL's MACADDR reads and
// SQLite's TEXT holds.
func (m MACAddr) Value() (driver.Value, error) {
	text, err := m.MarshalText()
	if err != nil {
		return nil, err
	}
	s := string(text)
	return s, nil
}

// Scan accepts any text ParseMACAddr reads, PostgreSQL's and pgx's
// included.
func (m *MACAddr) Scan(value any) error {
	switch v := value.(type) {
	case string:
		err := m.UnmarshalText([]byte(v))
		return err
	case []byte:
		err := m.UnmarshalText(v)
		return err
	}
	err := fmt.Errorf("scanning %s as a MAC address: unsupported source type", gowalker.TypeText(reflect.TypeOf(value)))
	return err
}

// normalizeMACAddr is NormalizeScalar's FieldTypeMACAddr: the canonical
// text of a MACAddr, a six-octet net.HardwareAddr or a string.
func normalizeMACAddr(v any) (string, error) {
	switch m := v.(type) {
	case MACAddr:
		parsed, err := ParseMACAddr(string(m))
		macAddr := string(parsed)
		return macAddr, err
	case net.HardwareAddr:
		parsed, err := ParseMACAddr(m.String())
		macAddr := string(parsed)
		return macAddr, err
	case string:
		parsed, err := ParseMACAddr(m)
		macAddr := string(parsed)
		return macAddr, err
	}
	err := fmt.Errorf("expected MAC address string, got %s", gowalker.TypeText(reflect.TypeOf(v)))
	return "", err
}
