# Writes

A resource's writes are declared once ([definitions and writes](schema-configuration.md#definitions-and-writes)): who writes each field, where a created row's key comes from, the lifecycle columns, the defaults, the unique constraints and the row bounds. Each write is held to the scope a list in the same scope reads: the tenant, live rows and the policy. This guide covers creates; updates are in [resource updates](patches.md#resource-updates).

## Creates

A create serves a collection endpoint in two calls: a parser validates the body into `*quarry.CreateRequest`s, and `Create` composes and inserts them under the server's scope.

```go
rows, err := devices.ParseCreateRequest(r.Header.Get("Content-Type"), r.Body)
if err != nil {
	quarryhttp.WriteError(w, r, err) // E2063, E2076, E2086, E2090, E2091, E2096, or a member's own code
	return
}
res, err := devices.Create(ctx, rows, quarry.Scope{Tenant: tenantID, Policy: policy})
if err != nil {
	/* a *core.ParseError (E2096, E2097, E2085) is the request's: WriteError answers it;
	   ErrConflict is a key or unique value the table holds; ErrTenantRequired, ErrTenantInvalid,
	   ErrWriteScope and ErrForeign are the server's. Nothing was kept, unless ErrCommitUnknown */
}
// res.Created: the rows as stored, in the request's order. res.RelationRows: the pairs written.
```

`quarryhttp.ParseList` reads a `POST` on the collection path as a list body ([the same request as a POST body](http-errors.md#the-same-request-as-a-post-body)), so a server that serves list bodies there routes its create on another path.

### Reading a create body

- `ParseCreate(body)` validates one JSON object as a create of one row. Each member is named by its JSON name and held to what a merge patch of its field takes: type, `enum`, bounds, document schema and `PatchPolicy` ([validation](patches.md#validation)). A `null` member clears a nullable field.
- A member the client does not write on a create is E2091 naming it: a `server` or read-only field, the tenant, soft-delete or a lifecycle column, a computed column, or the key under `GenerateKeys` or `DatabaseKeys`. A member no field has is E2076, as in a patch. A body that leaves out a `required` member, or a key column under `ClientKeys`, is E2090.
- The member of a `Writable` many-to-many names the row's related keys, as a merge patch replacing the set names them (`{"tags": ["red", "blue"]}`, [change membership](relations.md#change-membership)).
- `ParseCreateBatch(body)` validates a JSON array of objects, each element as `ParseCreate` validates one, an element's error carrying its index. An array of more elements than the resource's `MaxRows` is E2096, refused at the element past the bound, before the rest is read; E2096 also matches `quarry.ErrTooManyRows`.
- `ParseCreateRequest(contentType, body)` reads an HTTP body of `application/json`: an object is a create of one row and an array a batch. The body is read no further than `PatchBodyLimit` (E2063); another media type is E2086, and a read that fails is a `*BodyReadError`.
- The server makes a create of its own with `ServerCreate(row)`, every field a create body or the server writes taken from `row` as it is, none left to a default, or with `ServerCreateMap(values)`, a body's members by their JSON names, the `server` fields among them, a member left out taking its default. Each value is refused as a body's would be.

The body parsers take `PatchOption`s, as `ParseMergePatch` does: a policy (`WithPatchConstraints`) and the request's validators (`WithPatchValidators`), each member of the body one operation ([policy](patches.md#policy)). A request is its resource's: a create of another resource's request, over the same table or not, is `quarry.ErrForeign`.

### How a row is composed

`Create(ctx, rows, scope, opts...)` composes every row before any statement runs:

1. The members its request names.
2. Each member it leaves out that has a default: `Default`'s value, or `DefaultFunc`'s, called with `ctx`. A `DefaultFunc` error fails the create, naming the row (`quarry: devices: create row 3: …`).
3. The key: the request's under `ClientKeys`, `KeyGenerator.NewKey(ctx)`'s under `GenerateKeys`, the database's under `DatabaseKeys`, read back with the row. A generator that gives two rows one key is a server error, not the request's.
4. The tenant, from `Scope.Tenant`. A tenant-scoped resource needs one (`ErrTenantRequired`) that its tenant column can hold (`ErrTenantInvalid`).
5. The `CreatedAt` and `UpdatedAt` columns, at the resource clock's time read once for the create, or a call's `Stamp` or `StampSQL` of `UpdatedAt`'s column. The memory provider refuses `StampSQL` (`ErrUnsupported`).
6. NULL for every other column, the soft-delete column included. A database `DEFAULT` applies only through `DatabaseDefault`, whose column the create never sends and reads back, so every provider stores the same row.

A create writes its tenant's live rows, so `Scope.Governance` or `Scope.IncludeDeleted` is `quarry.ErrWriteScope`.

### Refused before any statement

A batch is refused whole, before anything is written:

- More rows than `MaxRows` (`WriteLimits`, or the call's `WithLimits`) is E2096, which matches `ErrTooManyRows`. A server that gathers rows parsed apart is held to it here.
- Two rows with one key, or with the values of one declared `Unique`, are E2097. Its `Index` is the later row, `details.rows` names both, and a unique value's adds `details.constraint`. NULLs never duplicate, as in the databases.

A key or a unique value the table already holds is a `*quarry.ConstraintError` matching `quarry.ErrConflict`, under the `*StatementError` of the `insert` stage; its `Index` is the batch row where the provider can tell ([unique constraints](schema-configuration.md#unique-constraints)).

### Statements and transaction

A create runs in one transaction, or under a savepoint of the transaction the resource runs in (`Resource.In`), which a failed create leaves usable. An error means nothing it wrote is kept, unless `errors.Is(err, quarry.ErrCommitUnknown)`: the `COMMIT` went unanswered and may have been applied, so read before retrying.

1. **Rows.** One `INSERT … RETURNING` a chunk of at most `MaxParameters` parameters. On PostgreSQL and CockroachDB a chunk binds its rows as one JSON document, so one statement writes every row; where the database fills the keys and CockroachDB's `RETURNING` keeps no order, one statement a row. On SQLite every value is a parameter, so a statement holds as many rows as the budget holds all their values: 99 rows of ten columns at the default 999, six statements for 500 rows.
2. **Pairs.** One statement a `Writable` many-to-many whose rows name targets, binding every row's targets as one parameter. A target the scope may not relate is skipped, as a membership add skips it: another tenant's, a soft-deleted one, one the relation's `Scope.Related` policy refuses, or none at all. `CreateResult.RelationRows` counts the pairs written.
3. **Reread.** One statement that reads the rows again: under a policy (below), or for a resource whose computed columns (`ReadExpr`) may read the pairs the create wrote. `Created` holds the rows it read.

`CreateResult.Created` holds the rows as the database stored them, keys, defaults and stamps included, in the order of the requests.

### Policy

Under `Scope.Policy` a create makes only rows its scope then lists. Once the pairs are written, in the create's transaction, the rows are read back by key under the floor and the policy a list in the same scope reads. A row that read does not return is E2085, its `Index` the first such row, and nothing is kept, the rows the policy admits included.

The policy therefore judges each row as stored, whatever it reaches: a default or a column the database fills, a membership or a raw SQL predicate, and a relation predicate over the pairs the create just wrote. A policy that admits only rows tagged `red` refuses a create of an untagged row and admits one that names `red` among its tags:

```go
tagged := quarry.Scope{Tenant: "t1", Policy: &filter.PolicyConstraints{Constraints: []*filter.PolicyConstraint{
	{Field: "id", Member: &filter.Lookup{Table: "item_tags", Project: "item_id", Where: filter.WhereEq("tag_id", "red")}},
}}}
_, err := items.Create(ctx, rows, tagged) // {"id":"c","tags":["blue"]}: E2085, index 0
_, err = items.Create(ctx, rows, tagged)  // {"id":"c","tags":["red","blue"]}: created, 2 pairs
```

The read-back is one statement on a SQL provider, the keys bound as one parameter as a get's are, and a lookup of each key on the memory provider. A create under no policy reads nothing back for it.

### Building a create's statements

`BuildCreate(ctx, rows, scope, opts...)` composes the create as `Create` does and returns its `*quarry.CreatePlan` for an application that runs the statements itself, in one transaction:

1. `Inserts`, in order: each chunk's `INSERT … RETURNING` returns the resource's `Columns` of rows `First` to `First+Rows-1`.
2. `Relations(owners)`, where `owners` are the inserted rows' keys in the create's order, as the inserts returned them: a database-filled key is known only then. `HasRelations` reports whether there are any.
3. `Reread(owners)`, nil when there is nothing to read again. When `Admits` reports a policy, it selects the rows the floor and the policy pass, and the application must refuse the create (E2085) and roll back when it returns fewer rows than `owners`.

`Describe` lists the stages in that order. `BuildCreate` compiles SQL, so the memory provider refuses it (`ErrUnsupported`), and on CockroachDB it refuses a resource no catalog read has found yet (`ErrCatalogUnchecked`, [the catalog check](operations.md#the-catalog-check)).

### Observing a create

A create's stages run under `quarry.OperationCreate`: `insert` for each chunk, `relations` for each relation's pairs and `reread`, each with its `*StatementError` name ([observing stages](operations.md#observing-stages)). A resource no read has answered checks itself on its first create, as on its first list.
