// Package inspect prints and documents a [config] configuration: a loaded one
// with its secrets redacted, or a config type's settings as a usage table, an
// environment or file template, or a JSON Schema.
//
//	cfg, err := config.Load[AppConfig](ctx, config.WithFile("config.yaml"))
//	// ...
//	err = inspect.PrintRedacted(cfg, inspect.WithWriter(os.Stderr))
//
// It reads a config; it never loads one. It imports config and the packages
// under config/internal, and config does not import it.
//
// # A Loaded Config
//
// [PrintRedacted], [RedactedMapChecked], [RedactedTreeChecked] and [PrintEnv]
// show a config with every sensitive value redacted: tagged sensitive:"true",
// beneath such a field, text-capable and named like a credential (unless
// tagged sensitive:"false"), or under such a map key. Numeric counters,
// booleans and durations keep ordinary diagnostics. The checked map and tree
// helpers return an error on an invalid structural schema or a misspelt tag
// key, and never return partial results. All of them inspect live values
// without decoding default or example tags.
//
// [PrintExplain] prints where each value came from, values redacted, from the
// provenance [config.LoadSnapshot] or a loader with [config.WithProvenance]
// records.
//
// [Tree] exports raw resolved values, including secrets, and [TreeFunc] lets
// callers apply a leaf policy with the declared [config.Field] metadata. Both
// return detached trees. Text-marshal errors propagate; opaque values with no
// scalar representation fail, and cycles use [CYCLE] rather than promising a
// round trip.
//
// # A Config Type
//
// [PrintUsage] lists every key an operator can set with its environment
// variable, type, default, reload class and description, as a table, Markdown,
// JSON or an environment file. A default that is, or could hold, a sensitive
// value is withheld ([config.Field.PrintableDefault]), as is such an example
// tag's ([config.Field.PrintableExample]). [Usage] exposes the same catalog as
// values for custom documentation.
//
// [PrintTemplate] writes the config file a struct describes: every key with its
// default, which loads back as the defaults, and a key with none commented out,
// showing its example.
//
// [JSONSchema] describes the config file for editors and linters. It is
// advisory: [config.Load] is the authority.
package inspect
