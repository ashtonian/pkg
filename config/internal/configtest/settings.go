package configtest

import (
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
)

// LeakedSecret is a value no error, log or printed config may hold.
const LeakedSecret = "FAKE_SECRET_VALUE" //nolint:gosec // a marker, not a credential

// PortConfig is the smallest config with a default.
type PortConfig struct {
	Port int `config:"port" default:"8080"`
}

// ListenConfig is a config whose default is already valid.
type ListenConfig struct {
	Host string `config:"host" default:"localhost"`
	Port int    `config:"port" default:"8080"`
}

// ErrMinMax is what [RangeConfig]'s Validate returns.
var ErrMinMax = errors.New("min must not exceed max")

// RangeConfig has a rule over two keys, which no tag states.
type RangeConfig struct {
	Min  int    `config:"min" validate:"min=0"`
	Max  int    `config:"max"`
	Mode string `config:"mode"`
}

func (c *RangeConfig) Validate() error {
	if c.Min > c.Max {
		return ErrMinMax
	}
	return nil
}

// PostLoadConfig shows the order of a load: Raw is what the file sets, Derived
// is what only a post-load hook can compute, and Derived carries a validate tag
// so a test can prove the validator runs after the hook.
type PostLoadConfig struct {
	Raw     string `config:"raw"`
	Derived string `config:"derived" validate:"required"`
	Secret  string `config:"secret"`
}

// ShadowConfig has a key of each kind two sources can set.
type ShadowConfig struct {
	LogLevel string            `config:"log_level" default:"info"`
	Workers  int               `config:"workers" default:"4"`
	Password string            `config:"password" sensitive:"true"`
	Tokens   map[string]string `config:"tokens" sensitive:"true"`
	DB       struct {
		Host string `config:"host"`
		Port int    `config:"port"`
	} `config:"db"`
}

// MisspeltRuleConfig has a validate tag the default validator cannot read.
type MisspeltRuleConfig struct {
	Name  string             `config:"name"`
	Count int                `config:"count" validate:"requird"`
	Items []MisspeltRuleItem `config:"items" validate:"dive"`
}

// MisspeltRuleItem is an element of [MisspeltRuleConfig], with a rule that
// reads.
type MisspeltRuleItem struct {
	Port int `config:"port" validate:"min=1"`
}

// EditServer is a section [EditConfig] holds in a map, a list and alone.
type EditServer struct {
	Host string `config:"host"`
	Port int    `config:"port"`
}

// EditConfig is a config whose stored settings a test edits.
type EditConfig struct {
	Addresses map[string]EditServer `config:"addresses"`
	Primary   EditServer            `config:"primary" alias:"main"`
	Pool      []EditServer          `config:"pool"`
	Route     netip.Prefix          `config:"route"`
	Extra     any                   `config:"extra"`
}

// Validate refuses two addresses on one port, so a check judges the
// entries an edit leaves in place.
func (c *EditConfig) Validate() error {
	seen := map[int]string{}
	for _, name := range slices.Sorted(maps.Keys(c.Addresses)) {
		other, ok := seen[c.Addresses[name].Port]
		if ok {
			err := fmt.Errorf("addresses %s and %s share a port", other, name)
			return err
		}
		seen[c.Addresses[name].Port] = name
	}
	return nil
}

// TextLevel is an integer whose text, and so its map key, is lvl-<n>.
type TextLevel int

func (l TextLevel) MarshalText() ([]byte, error) {
	text := []byte(fmt.Sprintf("lvl-%d", int(l)))
	return text, nil
}

func (l *TextLevel) UnmarshalText(b []byte) error {
	var n int
	_, err := fmt.Sscanf(string(b), "lvl-%d", &n)
	if err != nil {
		err = fmt.Errorf("reading level %q: %w", b, err)
		return err
	}
	*l = TextLevel(n)
	return nil
}
