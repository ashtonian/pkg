// Package core provides shared types for the quarry/filter and quarry/patch
// sub-packages: field types, error types, parser configuration, and the
// schema generator with configurable naming conventions.
//
// Most users import quarry or its sub-packages (filter, patch) directly.
// Import core when you need shared types for custom schema construction or
// when configuring the schema generator.
//
// # Naming Conventions
//
// The schema generator converts Go struct field names to SQL column names
// and type names to table names. Override the defaults with convention
// functions:
//
//	gen := core.NewSchemaGenerator(
//	    core.WithColumnConvention(core.CamelCase),     // productType instead of product_type
//	    core.WithTableConvention(core.Singular),        // product instead of products
//	    core.WithFieldNameTag("bson"),                   // read field names from bson tag
//	    core.WithColumnTag("sql"),                       // read column names from sql tag
//	)
//
// # Tag Resolution Priority
//
// Column name: column tag value (default "db") → [NamingConvention] → snake_case.
// A [SQLColumnMapper] maps that column to the SQL expression that reads it.
//
// Table name: [WithSQLTableName] → [TableConvention] → plural snake_case.
//
// Field name: the configured tag (default "json") under encoding/json's
// rules: an untagged exported field is named by its Go name, and "-" hides
// a field.
//
// # Error Types
//
// A request is refused with a [ParseError]: it carries an E-code, a message
// written for the client, and the offending path or operation index;
// errors.Is matches it against a [Code] or any error with the same code.
// Schema generation and [ParserConfig.Validate] return plain errors naming
// the field or option to fix: they are the server's configuration, raised
// at startup.
//
// # Values
//
// [NormalizeScalar], [NormalizeInt], [NormalizeFloat] and [NormalizeJSON]
// give request values their canonical form — exact integers range-checked
// against the destination kind, canonical UUIDs and UTC timestamps, generic
// JSON documents — and [TypeOf] classifies Go field types into the storage
// model schemas are built from.
package core
