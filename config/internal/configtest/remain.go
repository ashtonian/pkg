package configtest

// RemainPlugins collects its unknown keys, as they are.
type RemainPlugins struct {
	Host  string         `koanf:"host"`
	Extra map[string]any `koanf:",remain" reload:"live"`
}

// RemainItem is what [RemainTyped] decodes an unknown key into.
type RemainItem struct {
	Port int `koanf:"port" alias:"listen"`
}

// RemainTyped collects its unknown keys as structs.
type RemainTyped struct {
	Name  string                `koanf:"name"`
	Items map[string]RemainItem `koanf:",remain"`
}

// RemainLabels collects its unknown keys as validated strings.
type RemainLabels struct {
	Team   string            `koanf:"team"`
	Values map[string]string `koanf:",remain" validate:"dive,min=3"`
}

// RemainSecrets collects its unknown keys as secrets.
type RemainSecrets struct {
	Addr  string            `koanf:"addr"`
	Paths map[string]string `koanf:",remain" sensitive:"true"`
}

// RemainConfig holds a remain field of each kind, one of them beneath a
// sensitive section, and an interface.
type RemainConfig struct {
	Plugins RemainPlugins  `koanf:"plugins"`
	Vault   *RemainSecrets `koanf:"vault"`
	Typed   RemainTyped    `koanf:"typed"`
	Locked  RemainLabels   `koanf:"locked" sensitive:"true"`
	Ext     any            `koanf:"ext"`
}
