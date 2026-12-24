package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"

	"go.yaml.in/yaml/v3"
)

// yamlParser parses YAML config files: one mapping, or an empty document,
// which sets nothing. A key with nothing after it sets nothing either.
type yamlParser struct{}

// errManyDocuments is a YAML file with more than one document. Its text
// quotes nothing of the file, so a ParseError shows it.
var errManyDocuments = errors.New("it holds more than one YAML document, and a config file is one")

func (yamlParser) Unmarshal(b []byte) (map[string]any, error) {
	dec := yaml.NewDecoder(bytes.NewReader(b))
	var doc yaml.Node
	var written map[string]any
	err := dec.Decode(&doc)
	if errors.Is(err, io.EOF) {
		return written, nil // no document: an empty file, or comments alone
	}
	if err != nil {
		return nil, err
	}
	// Decoded as written first: the decoder refuses a key set twice, which
	// dropping an empty one of the two would hide.
	err = doc.Decode(&written)
	if err != nil {
		return nil, err
	}
	err = refuseSecondDocument(dec)
	if err != nil {
		return nil, err
	}
	dropped := dropEmptyValues(&doc)
	if !dropped {
		return written, nil
	}
	var set map[string]any
	err = doc.Decode(&set)
	if err != nil {
		return nil, err
	}
	return set, nil
}

// dropEmptyValues removes from n every mapping entry with an empty value (see
// emptyValue), and reports whether it held one. An empty list item stays a
// null, since removing it would renumber the items after it.
func dropEmptyValues(n *yaml.Node) bool {
	dropped := false
	if n.Kind == yaml.MappingNode {
		kept := make([]*yaml.Node, 0, len(n.Content))
		for entry := range slices.Chunk(n.Content, 2) {
			if emptyValue(entry[1]) {
				dropped = true
				continue
			}
			kept = append(kept, entry...)
		}
		n.Content = kept
	}
	for _, child := range n.Content {
		inChild := dropEmptyValues(child)
		dropped = dropped || inChild
	}
	return dropped
}

// emptyValue reports a value the file leaves out, as "port:" does, or an
// alias of one. The decoder reads it as the null it also reads null, ~ and
// !!null as, but those are written, and clear what a lower source set.
func emptyValue(n *yaml.Node) bool {
	if n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	empty := n.Kind == yaml.ScalarNode && n.Value == "" && n.Style == 0 && n.ShortTag() == "!!null"
	return empty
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
