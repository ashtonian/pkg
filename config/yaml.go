package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"

	"go.yaml.in/yaml/v3"
)

// yamlParser parses YAML config files: one mapping, or an empty document,
// which sets nothing.
type yamlParser struct{}

// errManyDocuments is a YAML file with more than one document. Its text
// quotes nothing of the file, so a ParseError shows it.
var errManyDocuments = errors.New("it holds more than one YAML document, and a config file is one")

func (yamlParser) Unmarshal(b []byte) (map[string]any, error) {
	dec := yaml.NewDecoder(bytes.NewReader(b))
	var out map[string]any
	err := dec.Decode(&out)
	if errors.Is(err, io.EOF) {
		return out, nil // no document: an empty file, or comments alone
	}
	if err != nil {
		return nil, err
	}
	err = refuseSecondDocument(dec)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (yamlParser) Marshal(m map[string]any) ([]byte, error) {
	data, err := yaml.Marshal(m)
	return data, err
}

// refuseSecondDocument is errManyDocuments, at its line, when dec, which has
// read one document, has anything but comments left. What is left need not
// parse: the line is then the parser's, where it gave one.
func refuseSecondDocument(dec *yaml.Decoder) error {
	var second yaml.Node
	err := dec.Decode(&second)
	switch {
	case errors.Is(err, io.EOF):
		return nil
	case err != nil:
		err = fmt.Errorf("%w: %w", err, errManyDocuments)
		return err
	}
	err = fmt.Errorf("line %d: %w", second.Line, errManyDocuments)
	return err
}
