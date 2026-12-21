// Package cookbook holds runnable recipes for the config package, each a
// program with a test: kubernetes (ConfigMap and Secret volumes with hot
// reload), database (settings from a table), settingsstore (settings an
// admin API checks with its own load, stores and reloads), awssecrets (AWS Secrets Manager
// through SecretsFrom), vault (koanf's Vault provider) and service (Kong,
// validation, the reloader and appliers in one main). The README's recipe
// blocks are excerpts of these files, checked by make docs-check.
package cookbook
