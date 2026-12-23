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
	Port int `koanf:"port" default:"8080"`
}

// ListenConfig is a config whose default is already valid.
type ListenConfig struct {
	Host string `koanf:"host" default:"localhost"`
	Port int    `koanf:"port" default:"8080"`
}

// ErrMinMax is what [RangeConfig]'s Validate returns.
var ErrMinMax = errors.New("min must not exceed max")

// RangeConfig has a rule over two keys, which no tag states.
type RangeConfig struct {
	Min  int    `koanf:"min" validate:"min=0"`
	Max  int    `koanf:"max"`
	Mode string `koanf:"mode"`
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
	Raw     string `koanf:"raw"`
	Derived string `koanf:"derived" validate:"required"`
	Secret  string `koanf:"secret"`
}

// ShadowConfig has a key of each kind two sources can set.
type ShadowConfig struct {
	LogLevel string            `koanf:"log_level" default:"info"`
	Workers  int               `koanf:"workers" default:"4"`
	Password string            `koanf:"password" sensitive:"true"`
	Tokens   map[string]string `koanf:"tokens" sensitive:"true"`
	DB       struct {
		Host string `koanf:"host"`
		Port int    `koanf:"port"`
	} `koanf:"db"`
}

// MisspeltRuleConfig has a validate tag the default validator cannot read.
type MisspeltRuleConfig struct {
	Name  string             `koanf:"name"`
	Count int                `koanf:"count" validate:"requird"`
	Items []MisspeltRuleItem `koanf:"items" validate:"dive"`
}

// MisspeltRuleItem is an element of [MisspeltRuleConfig], with a rule that
// reads.
type MisspeltRuleItem struct {
	Port int `koanf:"port" validate:"min=1"`
}

// EditServer is a section [EditConfig] holds in a map, a list and alone.
type EditServer struct {
	Host string `koanf:"host"`
	Port int    `koanf:"port"`
}

// EditConfig is a config whose stored settings a test edits.
type EditConfig struct {
	Addresses map[string]EditServer `koanf:"addresses"`
	Primary   EditServer            `koanf:"primary" alias:"main"`
	Pool      []EditServer          `koanf:"pool"`
	Route     netip.Prefix          `koanf:"route"`
	Extra     any                   `koanf:"extra"`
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
