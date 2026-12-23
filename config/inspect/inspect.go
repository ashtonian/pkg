package inspect

import (
	"encoding/json"
	"io"

	"github.com/ashtonian/pkg/config"
)

// Print formats accepted by [WithFormat].
const (
	FormatTable    = config.FormatTable
	FormatJSON     = config.FormatJSON
	FormatYAML     = config.FormatYAML
	FormatEnv      = config.FormatEnv
	FormatMarkdown = config.FormatMarkdown
)

// JSONSchemaDraft is the dialect [JSONSchema] writes.
const JSONSchemaDraft = config.JSONSchemaDraft

// PrintOption configures a printer's output.
type PrintOption = config.PrintOption

// UsageEntry is one key an operator can set, with safe printable metadata.
type UsageEntry = config.UsageEntry

// UsageBounds describes one conjunction of a [UsageEntry]'s translated bounds.
type UsageBounds = config.UsageBounds

// WithFormat sets the output format. Each printer documents the formats it
// writes and its default; any other value makes it return an error.
func WithFormat(format string) PrintOption {
	option := config.WithFormat(format)
	return option
}

// WithWriter sets the output destination. Defaults to os.Stdout.
func WithWriter(w io.Writer) PrintOption {
	option := config.WithWriter(w)
	return option
}

// WithFallbackEnvPrefixes names the prefixes a [config.WithEnvPrefixes] load
// reads beneath the one [PrintUsage], [PrintTemplate] and [PrintEnv] are given,
// in precedence order, so their output follows that load. The last call wins.
func WithFallbackEnvPrefixes(prefixes ...string) PrintOption {
	option := config.WithFallbackEnvPrefixes(prefixes...)
	return option
}

// WithUsageColumn adds a column to [PrintUsage]'s table and Markdown: title
// heads it and value gives each entry's cell. Columns are added in the order
// of the calls.
func WithUsageColumn(title string, value func(UsageEntry) string) PrintOption {
	option := config.WithUsageColumn(title, value)
	return option
}

// WithSortByName sorts the rows by key: [PrintRedacted]'s table and JSON,
// [PrintUsage] and [PrintExplain]. Other output keeps declaration order.
func WithSortByName() PrintOption {
	option := config.WithSortByName()
	return option
}

// WithIncludeDescriptions adds each field's desc tag to [PrintRedacted]'s
// table and JSON output. PrintUsage and PrintTemplate always show it.
func WithIncludeDescriptions() PrintOption {
	option := config.WithIncludeDescriptions()
	return option
}

// PrintRedacted writes a config's values, keyed by koanf path, with every
// sensitive value redacted. [WithFormat] selects FormatTable (the default),
// FormatJSON or FormatYAML. [config.PrintRedacted] states what counts as
// sensitive.
func PrintRedacted(cfg any, opts ...PrintOption) error {
	err := config.PrintRedacted(cfg, opts...)
	return err
}

// PrintEnv writes cfg as the environment variables that would load it under
// envPrefix, one export line per key. A key no variable sets alone, and a
// sensitive one, is a comment with no value.
func PrintEnv(cfg any, envPrefix string, opts ...PrintOption) error {
	err := config.PrintEnv(cfg, envPrefix, opts...)
	return err
}

// PrintExplain writes where each value of cfg came from: the key, the value as
// [PrintRedacted] shows it, the input source the merge kept, and the stages
// that changed it after decoding. provenance is the Provenance of the snapshot
// that holds cfg, which [config.LoadSnapshot] and a reloader with
// [config.WithProvenance] record; nil is an error.
//
// [WithFormat] selects FormatTable (the default) or FormatJSON; keys come in
// declaration order, or by name with [WithSortByName].
func PrintExplain[T any](cfg *T, provenance map[string]config.Origin, opts ...PrintOption) error {
	snapshot := config.Snapshot[T]{Config: cfg, Provenance: provenance}
	err := config.PrintExplain(snapshot, opts...)
	return err
}

// PrintUsage writes every key an operator can set for T: the variables that set
// it under envPrefix and the [WithFallbackEnvPrefixes] prefixes, its type,
// default, whether it is required, and its description. [WithFormat] selects
// FormatTable (the default), FormatJSON, FormatMarkdown or FormatEnv.
func PrintUsage[T any](envPrefix string, opts ...PrintOption) error {
	err := config.PrintUsage[T](envPrefix, opts...)
	return err
}

// Usage returns the entries [PrintUsage] writes, in declaration order, naming
// each key's variables under envPrefixes as [config.WithEnvPrefixes] takes
// them.
func Usage[T any](envPrefixes ...string) ([]UsageEntry, error) {
	entries, err := config.Usage[T](envPrefixes...)
	return entries, err
}

// PrintTemplate writes a config file for T: every key in declaration order with
// its default, preceded by its description, type and the variables that set
// it. Loading the file gives the same config as loading no source at all.
// [WithFormat] selects FormatYAML (the default) or FormatJSON.
func PrintTemplate[T any](envPrefix string, opts ...PrintOption) error {
	err := config.PrintTemplate[T](envPrefix, opts...)
	return err
}

// JSONSchema returns a JSON Schema (Draft 2020-12) for a config file of T, for
// editors and linters. It is advisory: [config.Load] is the one authority.
// [config.JSONSchema] lists the rules it translates and what it withholds.
func JSONSchema[T any](envPrefixes ...string) (json.RawMessage, error) {
	schema, err := config.JSONSchema[T](envPrefixes...)
	return schema, err
}

// RedactedMap returns a config's leaf values as text keyed by path, with every
// sensitive value replaced by "[REDACTED]". It returns nil on every error
// [RedactedMapChecked] returns.
func RedactedMap(cfg any) map[string]string {
	values := config.RedactedMap(cfg)
	return values
}

// RedactedMapChecked returns [RedactedMap]'s values, or nil and
// [config.ErrSchema] when a reached type has invalid or ambiguous keys or a
// misspelt tag key.
func RedactedMapChecked(cfg any) (map[string]string, error) {
	values, err := config.RedactedMapChecked(cfg)
	return values, err
}

// RedactedTree returns cfg's keys and values as a nested tree a koanf parser
// can marshal, with every sensitive value replaced by "[REDACTED]". It returns
// nil on every error [RedactedTreeChecked] returns.
func RedactedTree(cfg any) map[string]any {
	tree := config.RedactedTree(cfg)
	return tree
}

// RedactedTreeChecked returns [RedactedTree]'s values, or nil and an error when
// a reached type has invalid keys, a misspelt tag key or no scalar
// representation, or its text marshaler fails.
func RedactedTreeChecked(cfg any) (map[string]any, error) {
	tree, err := config.RedactedTreeChecked(cfg)
	return tree, err
}

// Tree returns cfg as nested maps, lists and scalars a load decodes back,
// including sensitive values. The result is detached from cfg.
func Tree(cfg any) (map[string]any, error) {
	tree, err := config.Tree(cfg)
	return tree, err
}

// TreeFunc returns cfg as [Tree] does, with each leaf replaced by leaf's
// result. leaf receives the leaf's key, its field and its value, sensitive ones
// included; a sensitive map, list or interface is passed once, whole.
func TreeFunc(cfg any, leaf func(key string, f config.Field, v any) any) (map[string]any, error) {
	tree, err := config.TreeFunc(cfg, leaf)
	return tree, err
}
