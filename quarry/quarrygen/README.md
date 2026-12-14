# quarrygen

Generate query handles from the public schema of a Quarry resource. An application can generate from its declarations without opening a provider. A remote SDK can generate from the schema JSON its server serves.

## Configuration and API

| Setting | Type | Default | Effect |
|---|---|---|---|
| dir | directory | required by Go API | Parent of each resource's sibling package |
| OwnPackage | bool | false | Emit one definition's Fields catalog into its row package in dir |
| -dir | path | . | Output parent for the command |
| -schema | file | required: without it the command prints its usage and exits 2 | Served schema or schema-list JSON |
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

The command exits 0 once every catalog is written, 1 when the schema file cannot be read or a catalog cannot be generated (the reason on stderr, no catalog replaced), and 2 with its usage on stderr for a command line it refuses.

## Troubleshooting

Each entry starts with the text the command prints, or the Go API returns; `<…>` stands for the name in the message.

- **`quarrygen: -schema is required` or `quarrygen: unexpected argument "<file>"` (exit 2).** The schema file was not named with its flag. Run `quarrygen -schema <file> …`; every flag goes before the first argument that is not one.
- **`open <file>: no such file or directory`.** The path is read relative to the working directory: from `go run ./quarry/cmd/quarrygen` at the workspace root, a file beside the SDK needs its path from there.
- **`invalid character …` or `json: cannot unmarshal …`.** The file is not a schema document. Check that it holds the body of `GET <api>/schemas/{resource}` or `GET <api>/schemas`, not an error answer or an HTML page (a missing bearer token, a wrong base path).
- **`quarrygen: empty schema list`.** The file is a schema list with no document: the server registered no resource for discovery. Check the server's registry, then the URL the file was saved from.
- **`quarrygen: "<resource>" needs an SDK row import/path.Type`.** A `-row` value does not end in an exported type name after a package path. Give it as `<resource>=example.org/sdk.Device`.
- **`quarrygen: missing SDK row for resource "<resource>"`.** Every document in the file needs a `-row`. Add `-row <resource>=<import path>.<Type>`, or save a file holding only the documents to generate.
- **`generating <resource>: <field>: missing row for relation target <target>`.** A relation's predicates are typed by its target's row. Add `-row <target>=…` too, even when the target's own catalog is generated separately.
- **`generating <resource>: ambiguous or invalid Go field "<Go name>" for "<field>"`, `… Go element member …` or `invalid or ambiguous patch member "<member>"`.** Two names in the document become the same Go identifier (`order_id` and `orderID` both `OrderID`), a name has no exported Go form, or a field is named `fields` or `patch`, which the catalog's `Fields` and `Patch` hold. Rename one of them in the server's declarations; the generator does not rename a member on its own, since the SDK's names would change with the document's order.
- **`generating <resource>: unknown schema value type "<type>"`, `<field>: unknown operator "<op>"` or `invalid numeric kind "<kind>"`.** The document comes from a newer quarry than the generator. Generate with the quarrygen of the server's quarry version.
- **`quarrygen: invalid package name "<name>q"`.** The resource's name, lowercased with `q` appended, is not a Go package name (a `-` or `.` in it). Rename the resource, or generate from the Go API with `Options.OwnPackage` into the row's own package.
- **`quarrygen: multiple catalogs would write <path>`.** Two resources lowercase to the same package. Rename one, or generate them into separate `-dir` parents.
- **`quarrygen: <path> is not a generated catalog`.** A `catalog_gen.go` without the generator's header is in the way, and quarrygen overwrites only files it wrote. Move that file, or pick another `-dir`; nothing was replaced.
- **`row <package>.<Type> is accessible only from its own package`.** The row type is in package `main` or unexported, so the sibling catalog cannot import it. Move it to an importable package, or generate with `Options.OwnPackage` into the row's package.
- **`quarrygen: <resource> needs a named struct row, got <type>`, `type <type> is private to its package`, `struct field <name> is private to <package>` or `unsupported Go field type <type>` (Go API).** The definition's row, or a field's type, cannot be named from generated code. Use a named, exported struct whose fields' types, and their fields' and type arguments', are exported from their packages.
- **`quarrygen: nil definition`, `quarrygen: nil model`, `quarrygen: definition has no schema` or `quarrygen: selected definition does not belong to the model` (Go API).** The generator's caller passed a nil or unbuilt definition, or selected one from another `Model`. Pass the definitions the server binds, built, and select from the same model.

## Code map

| File | Responsibility |
|---|---|
| [`write.go`](write.go) | Definition input, package naming and file output |
| [`types.go`](types.go) | Go operand types and imports |
| [`patch.go`](patch.go) | Merge-patch structs and nullable members |
| [`handles.go`](handles.go) | Schema capabilities and typed vocabulary methods |
| [`schema.go`](schema.go) | Served schema documents and SDK model bindings |
| [`handles_test.go`](handles_test.go) | Compiler checks on generated catalogs |
| [`../cmd/quarrygen/main.go`](../cmd/quarrygen/main.go) | The command: its flags, the refusal of a command line without `-schema`, exit statuses |
