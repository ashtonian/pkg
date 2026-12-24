package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"

	"go.yaml.in/yaml/v3"

	"github.com/ashtonian/pkg/config/internal/schema"
)

// yamlParser parses YAML config files: one mapping, or an empty document,
// which sets nothing. A key with nothing after it sets nothing either.
type yamlParser struct{}

// YAMLParser returns the parser that reads .yaml files, for YAML that comes
// from elsewhere: a provider that returns bytes, or files of another suffix
// (see [WithFileParser]). Given to an option it reads an integer by its field's
// type, so mode: 644 is mode 0644 for an fs.FileMode, which no parser that
// returns only YAML's numbers can do. Its own Unmarshal, called directly or by
// a parser that wraps it, returns those numbers.
func YAMLParser() Parser {
	return yamlParser{}
}

// errManyDocuments is a YAML file with more than one document. Its text
// quotes nothing of the file, so a ParseError shows it.
var errManyDocuments = errors.New("it holds more than one YAML document, and a config file is one")

func (p yamlParser) Unmarshal(b []byte) (map[string]any, error) {
	written, err := p.unmarshalWritten(b)
	if err != nil {
		return nil, err
	}
	tree, _ := schema.YAMLNumbers(written).(map[string]any)
	return tree, nil
}

// unmarshalWritten is Unmarshal for a load. A key is the text the file writes,
// and an integer is a schema.WrittenInteger, so that the types reading them, a
// map's key type or a field's, decide what they are.
func (yamlParser) unmarshalWritten(b []byte) (map[string]any, error) {
	dec := yaml.NewDecoder(bytes.NewReader(b))
	var doc yaml.Node
	err := dec.Decode(&doc)
	if errors.Is(err, io.EOF) {
		return nil, nil // no document: an empty file, or comments alone
	}
	if err != nil {
		return nil, err
	}
	// Decoded as written first: the decoder refuses a root that is no mapping,
	// aliases that expand without end, and a key set twice, which dropping an
	// empty one of the two would hide.
	var written map[string]any
	err = doc.Decode(&written)
	if err != nil {
		return nil, err
	}
	err = refuseSecondDocument(dec)
	if err != nil {
		return nil, err
	}
	settleEntries(&doc)
	var root yamlValue
	err = doc.Decode(&root)
	if err != nil {
		return nil, err
	}
	tree, _ := root.value.(map[string]any) // nil for a document that is null
	return tree, nil
}

// settleEntries drops from the mappings in n every entry with an empty value
// (see emptyValue) and makes the key of every other its text (see textKey). An
// empty list item stays a null, since removing it would renumber the items
// after it.
func settleEntries(n *yaml.Node) {
	if n.Kind == yaml.MappingNode {
		kept := make([]*yaml.Node, 0, len(n.Content))
		for entry := range slices.Chunk(n.Content, 2) {
			if emptyValue(entry[1]) {
				continue
			}
			kept = append(kept, textKey(entry[0]), entry[1])
		}
		n.Content = kept
	}
	for _, child := range n.Content {
		settleEntries(child)
	}
}

// textKey is mapping key n as the text the file writes. YAML reads an unquoted
// one as a value of its own: 010 as 8, 1.10 as 1.1 and a date as a time. n is
// left as it is, since an alias elsewhere can use it as a value.
func textKey(n *yaml.Node) *yaml.Node {
	key := n
	if key.Kind == yaml.AliasNode {
		key = key.Alias
	}
	if key.Kind != yaml.ScalarNode {
		return n
	}
	tag := key.ShortTag()
	switch tag {
	case "!!int", "!!float", "!!bool", "!!timestamp", "!!null":
		text := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key.Value, Line: n.Line, Column: n.Column}
		return text
	}
	return n
}

// yamlValue decodes a YAML value as the parser returns it: a map[string]any, a
// []any, a schema.WrittenInteger, or the scalar YAML makes of any other.
type yamlValue struct {
	value any
}

// UnmarshalYAML leaves a mapping to the decoder, which knows merge keys. The
// decoder never calls it for a null, whose value stays nil.
func (y *yamlValue) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.MappingNode:
		var entries map[string]yamlValue
		err := n.Decode(&entries)
		if err != nil {
			return err
		}
		m := make(map[string]any, len(entries))
		for k, e := range entries {
			m[k] = e.value
		}
		y.value = m
	case yaml.SequenceNode:
		// Item by item: decoded into a slice, a null item would be left out.
		list := make([]any, len(n.Content))
		for i, item := range n.Content {
			var e yamlValue
			err := item.Decode(&e)
			if err != nil {
				return err
			}
			list[i] = e.value
		}
		y.value = list
	default:
		var scalar any
		err := n.Decode(&scalar)
		if err != nil {
			return err
		}
		y.value = scalar
		if writesInteger(n) {
			y.value = schema.WrittenInteger{Text: n.Value, Value: scalar}
		}
	}
	return nil
}

// decimalDigits matches digits YAML reads as a float when they can't be octal,
// as 0080 can't, or are too many for an integer.
var decimalDigits = regexp.MustCompile(`^[+-]?[0-9][0-9_]*$`)

// writesInteger reports a scalar that is an integer as the file writes it.
func writesInteger(n *yaml.Node) bool {
	tag := n.ShortTag()
	ok := tag == "!!int" || tag == "!!float" && decimalDigits.MatchString(n.Value)
	return ok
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
