package configtest

// ProvenanceItem is an element of [ProvenanceConfig]'s map and its optional
// section.
type ProvenanceItem struct {
	Port  int `config:"port"`
	Limit int `config:"limit" default:"50"`
}

// ProvenanceDB is a nested section with tag defaults and a secret.
type ProvenanceDB struct {
	Host     string `config:"host" default:"localhost"`
	Port     int    `config:"port" default:"5432"`
	Password string `config:"password"`
}

// ProvenanceConfig has a key for each way a value gets its origin.
type ProvenanceConfig struct {
	Name     string                    `config:"name" default:"app"`
	Region   string                    `config:"region"`
	Zone     string                    `config:"zone"`
	Replicas int                       `config:"replicas"`
	Debug    bool                      `config:"debug"`
	Unset    string                    `config:"unset"`
	DB       ProvenanceDB              `config:"db"`
	Labels   map[string]string         `config:"labels"`
	Tags     []string                  `config:"tags"`
	Items    map[string]ProvenanceItem `config:"items"`
	Opt      *ProvenanceItem           `config:"opt"`
}
