// Package inspect prints and documents a [config] configuration: a loaded one
// with its secrets redacted, or a config type's settings as a usage table, an
// environment or file template, or a JSON Schema.
//
//	cfg, err := config.Load[AppConfig](ctx, config.WithFile("config.yaml"))
//	// ...
//	err = inspect.PrintRedacted(cfg, inspect.WithWriter(os.Stderr))
//
// It reads a config; it never loads one. For a loaded config, [PrintRedacted]
// and [PrintEnv] write its values, [PrintExplain] says which source set each,
// and [RedactedMap], [RedactedTree], [Tree] and [TreeFunc] return them as data.
// For a config type, [PrintUsage], [PrintTemplate] and [JSONSchema] write what
// can be set and how, and [Usage] returns it.
//
// Nothing here prints a config's sensitive values. Tree returns them, and
// TreeFunc passes them to its callback.
package inspect
