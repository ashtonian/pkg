package config

import "go.yaml.in/yaml/v3"

// yamlParser parses YAML config files: one mapping, or an empty document,
// which sets nothing.
type yamlParser struct{}

func (yamlParser) Unmarshal(b []byte) (map[string]any, error) {
	var out map[string]any
	err := yaml.Unmarshal(b, &out)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (yamlParser) Marshal(m map[string]any) ([]byte, error) {
	data, err := yaml.Marshal(m)
	return data, err
}
