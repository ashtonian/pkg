# quarrygen

Generate query handles from the public schema of a Quarry resource. An application can generate from its declarations without opening a provider. A remote SDK can generate from the schema JSON its server serves.

## Configuration and API

| Setting | Type | Default | Effect |
|---|---|---|---|
| dir | directory | required by Go API | Parent of each resource's sibling package |
| OwnPackage | bool | false | Emit one definition's Fields catalog into its row package in dir |
| -dir | path | . | Output parent for the command |
| -schema | file | required | Served schema or schema-list JSON |
| -row | repeated binding | required per document | Bind resource=import/path.Type to the SDK's actual model |

Call `Write(dir, defs...)` from an application-owned main. For a package that queries its own definition, call the Write method of `Options` with `OwnPackage` set. Each `Definition` supplies its schema and its Go row identity. Only the schema declares capabilities. StructFields supplies the definition’s configured field names for Go operands and patches. Sources supplying only a row type and schema use the row’s JSON names. Document operands preserve inline structs, their tags and instantiated Go types. An element member whose Go name overlaps a handle operation uses the Member_ prefix, as in Member_Contains. A composite membership key whose Go name already names a field uses the _Key suffix. Definition generation takes a named struct row. The schema-file command uses exported SDK row names. Catalogs for resources with no query fields still provide their typed Patch. Each generated field exposes exactly its declared operators, with additional ascending and descending order methods for sort fields. Optional equality and pattern comparisons take pointers. A nil pointer yields the empty condition.

`WriteSchema` consumes the same served documents as the command. Bind each relation target's SDK row, including targets whose own catalog is generated separately. A generated Patch holds a nullable member for each merge-patch field. Writable relations expose membership operations. A range facet reports labels, and a numeric terms facet reports numeric keys of its declared kind. A standalone definition describes its own columns. To include declared relations without a database, call `WriteModel` with the same Model the server binds. The WriteModel method of Options accepts a subset of its definitions. Select one member with OwnPackage to generate its Fields in place. All model members remain available to type its relation predicates.

## External dependencies, build and test

The generator reads Quarry and its client vocabulary. Generated catalogs import the vocabulary and the row packages they use. Run the following from the workspace root:

```sh
go run ./quarry/cmd/quarrygen -schema schemas.json -dir sdk -row devices=example.org/model.Device
go test -tags unit ./quarry/quarrygen
```

## Operations and security

Run generation during development or CI. Check generated files into the consuming package. A schema decoding or formatting error is returned before any catalog is replaced. Output is replaced atomically per file. Only a catalog carrying the generator header may be overwritten. Generation performs no network access and executes no schema content.

## Code map

| File | Responsibility |
|---|---|
| [`write.go`](write.go) | Definition input, package naming and file output |
| [`types.go`](types.go) | Go operand types and imports |
| [`patch.go`](patch.go) | Merge-patch structs and nullable members |
| [`handles.go`](handles.go) | Schema capabilities and typed vocabulary methods |
| [`schema.go`](schema.go) | Served schema documents and SDK model bindings |
| [`handles_test.go`](handles_test.go) | Compiler checks on generated catalogs |
