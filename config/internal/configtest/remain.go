package configtest

// RemainPlugins collects its unknown keys, as they are.
type RemainPlugins struct {
	Host  string         `config:"host"`
	Extra map[string]any `config:",remain" reload:"live"`
}

// RemainItem is what [RemainTyped] decodes an unknown key into.
type RemainItem struct {
	Port int `config:"port" alias:"listen"`
}

// RemainTyped collects its unknown keys as structs.
type RemainTyped struct {
	Name  string                `config:"name"`
	Items map[string]RemainItem `config:",remain"`
}

// RemainLabels collects its unknown keys as validated strings.
type RemainLabels struct {
	Team   string            `config:"team"`
	Values map[string]string `config:",remain" validate:"dive,min=3"`
}

// RemainSecrets collects its unknown keys as secrets.
type RemainSecrets struct {
	Addr  string            `config:"addr"`
	Paths map[string]string `config:",remain" sensitive:"true"`
}

// RemainConfig holds a remain field of each kind, one of them beneath a
// sensitive section, and an interface.
type RemainConfig struct {
	Plugins RemainPlugins  `config:"plugins"`
	Vault   *RemainSecrets `config:"vault"`
	Typed   RemainTyped    `config:"typed"`
	Locked  RemainLabels   `config:"locked" sensitive:"true"`
	Ext     any            `config:"ext"`
}
