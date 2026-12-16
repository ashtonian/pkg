// Package quarry provides the Resource and SchemaRegistry that
// unify filter and patch parsing for a single resource type.
//
// For filter-only or patch-only usage, import the sub-packages directly:
//
//	import "github.com/ashtonian/pkg/quarry/filter"
//	import "github.com/ashtonian/pkg/quarry/patch"
//
// Shared types (FieldType, Error, ParserConfig, SchemaGenerator) live in:
//
//	import "github.com/ashtonian/pkg/quarry/core"
//
// # Provider and Resource
//
// A Provider is the database every resource built on it runs on: SQLite
// (quarrysql), PostgreSQL (quarrypgx) or CockroachDB (quarrycrdb), one API
// on each, which quarryprovider opens from the application's configuration
// at startup.
// A Resource combines filter, patch, sort, and search parsing for a table
// on its provider, and runs what it parses there:
//
//	db, err := quarryprovider.Open(ctx, settings.Provider, quarrysql.Choice(settings.SQLite))
//	devices, err := quarry.New[Device](db.Provider(), "devices", quarry.TenantColumn("tenant_id"))
//	err = db.Provider().Check(ctx)
//	scope := quarry.Scope{Tenant: tenant}
//	req, err := devices.ParseList(query)
//	page, err := devices.List(ctx, req, scope)
//	change, err := devices.ParseMergePatch(body)
//	updated, err := devices.Update(ctx, change, quarry.ByID(id), scope)
//
// quarrysql's Example_configuredProvider is the whole program. Open takes a
// Choice for each provider the binary links, and opens the one the
// configuration names. ParsePatch reads a JSON Patch for the same update,
// and ApplyPatch applies one to a row in memory.
//
// In runs a resource in a transaction the provider began (Provider.Begin)
// or the application's own (quarrysql.Tx, quarrypgx.Tx, quarrycrdb.Tx), so
// quarry's writes commit with the application's.
//
// A resource composes each request it runs (the scope's floor and policy,
// the keyset and cursor, an update's target and options) and hands it to
// its provider's executor, which runs it and hands the rows back for the
// resource to scan into its type, compiled to the provider's dialect. An
// operation the provider does not support, such as stemmed search on
// SQLite, is refused before anything runs (ErrUnsupported).
//
// # SchemaRegistry
//
// SchemaRegistry holds each registered resource's schema document, which
// exchange.SchemaRoutes serve for frontend auto-generation of filter
// sidebars, search UIs, and edit forms. A name is registered once:
//
//	reg := quarry.NewSchemaRegistry()
//	err := quarry.RegisterResource(reg, products)
//	// …
//	routes, err := exchange.SchemaRoutes(reg)
//	// …
//	binding, err := quarryhttp.New(quarryhttp.WithReporter(func(r *http.Request, err error) {
//		logger.ErrorContext(r.Context(), "serving schema", slog.Any("error", err))
//	}))
//	// …
//	err = binding.Mount(mux, "/api", routes) // GET /api/schemas/{resource}, GET /api/schemas
//
// A schema document that cannot be encoded is answered 500 E2120 and
// handed to the binding's reporter; without one, the 500 is its only
// trace.
package quarry
