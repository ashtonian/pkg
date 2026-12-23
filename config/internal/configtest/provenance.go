package configtest

// ProvenanceItem is an element of [ProvenanceConfig]'s map and its optional
// section.
type ProvenanceItem struct {
	Port  int `koanf:"port"`
	Limit int `koanf:"limit" default:"50"`
}

// ProvenanceDB is a nested section with tag defaults and a secret.
type ProvenanceDB struct {
	Host     string `koanf:"host" default:"localhost"`
	Port     int    `koanf:"port" default:"5432"`
	Password string `koanf:"password"`
}

// ProvenanceConfig has a key for each way a value gets its origin.
type ProvenanceConfig struct {
	Name     string                    `koanf:"name" default:"app"`
	Region   string                    `koanf:"region"`
	Zone     string                    `koanf:"zone"`
	Replicas int                       `koanf:"replicas"`
	Debug    bool                      `koanf:"debug"`
	Unset    string                    `koanf:"unset"`
	DB       ProvenanceDB              `koanf:"db"`
	Labels   map[string]string         `koanf:"labels"`
	Tags     []string                  `koanf:"tags"`
	Items    map[string]ProvenanceItem `koanf:"items"`
	Opt      *ProvenanceItem           `koanf:"opt"`
}
