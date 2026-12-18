# Writes

A resource's writes are declared once ([definitions and writes](schema-configuration.md#definitions-and-writes)): who writes each field, where a created row's key comes from, the lifecycle columns, the defaults, the unique constraints and the row bounds. Each write is held to the scope a list in the same scope reads: the tenant, live rows and the policy. This guide covers creates, replaces, deletes, restores, the rows a belongs-to names, and concurrency; updates are in [resource updates](patches.md#resource-updates).

## Creates

A create serves `POST {collection}` in two calls: a parser validates the body into `*quarry.CreateRequest`s, and `Create` composes and inserts them under the server's scope. The create route `exchange.Routes` builds is these two calls, answered 201 with `{"created": [...]}` and, for one row, its `Location` and `ETag` (an empty array creates nothing and sends no statement: 200 with `{"created": []}`); a handler of the application's own makes them so:

```go
rows, err := devices.ParseCreateRequest(r.Header.Get("Content-Type"), r.Body)
if err != nil {
	s.answer(w, r, err) // exchange.Problem: E2063, E2076, E2086, E2090, E2091, E2096, or a member's own code
	return
}
res, err := devices.Create(ctx, rows, quarry.Scope{Tenant: tenantID, Policy: policy})
if err != nil {
	/* a *core.Error (E2096, E2097, E2085) and ErrConflict (E2093, a key or unique value the
	   table holds) are the request's: exchange.Problem answers them; ErrTenantRequired, ErrTenantUnbound, ErrTenantInvalid,
	   ErrWriteScope and ErrForeign are the server's. Nothing was kept, unless ErrCommitUnknown */
}
// res.Created: the rows as stored, in the request's order. res.RelationRows: the pairs written.
```

A list body travels to the collection's `/query` ([the same request as a POST body](http-errors.md#the-same-request-as-a-post-body)), so `POST {collection}` is the create's alone.

### Reading a create body

- `ParseCreate(body)` validates one JSON object as a create of one row. Each member is named by its JSON name, written whole and held to what a replace of its field takes: type, `enum`, bounds, document schema, document depth (`MaxDocumentDepth`, E2074) and `PatchPolicy` ([validation](patches.md#validation)). A `null` member writes NULL to a nullable field, whatever its `patch_ops`: a create clears nothing stored, so it needs no `remove`.
- A typed document is stored as its type writes it, as a replace stores it ([typed document behavior](patches.md#typed-document-behavior)): decoded into its Go type and encoded again, so a member the body leaves out takes its zero value, and a create of `{"profile":{}}` stores the full document a replace of it stores. A member sent as `null` is stored as the type writes null for it where it holds one: null for a pointer, map, slice, `any` or `json.RawMessage`. A member whose type holds no null, such as a `string` or a struct, sent as `null` has no value: it is stored as one the body leaves out, at its zero value. A map entry, or a list element within the document, sent as such a `null` is stored as its element's zero value, a struct's with each member at its own (`{"labels":{"k":null}}` stores `"k":""`). An untyped document (`map[string]any`, `any`, `json.RawMessage`) is stored as sent, its nulls kept, and a struct, map or list type that writes itself (`driver.Valuer`) as its `Value` writes the value decoded ([types that write themselves](schema-configuration.md#types-that-write-themselves)). A create's body is no merge patch: a `null` in it deletes nothing. Every path that creates a row stores the same: `ParseCreate`, `ParseCreateBatch`, `ServerCreate`, `ServerCreateMap`, an upsert's insert and a column `Default`.
- A document member's tags apply as a create's ([document member rules](schema-configuration.md#document-member-rules)): a member the body leaves out, or sends as such a `null`, takes its `default` where `default_on` lists `create`, at any depth, and one `required` on `create` is E2077 naming it. A struct held by value that the body leaves out is filled by its members' defaults. Each member is held to its constraint tags (`enum`, bounds, element counts), E2077 at the member's path. `ServerCreate` writes a Go value, which takes no default.
- A member the client does not write on a create is E2091 naming it: a `server` or read-only field, the tenant, soft-delete or a lifecycle column, a computed column, the key under `GeneratedKeys` or `DatabaseKeys`, or a field whose `patch_ops` allow no `replace` (an append-only array's), which a body would write whole. A member no field has is E2076, as in a patch. A body that leaves out a member required on create (its `required` tag lists `create`, [required fields](schema-configuration.md#required-fields)), or a key column under `ClientKeys`, is E2090, as is one naming part of the key under `ClientOrGeneratedKeys`. A key value under `ClientKeys` or `ClientOrGeneratedKeys` whose text (`KeyTexts`) is empty, `.` or `..` is E2077 on its member: URL parsing drops such a segment from a path, so no [item route](http-errors.md#one-rows-url) would reach the row, and `client.ItemPath` and the TypeScript SDK refuse the value alike. The server's own create (`ServerCreate`, `ServerCreateMap`) may name any key. The refusals come in that order: E2091 for the first such member, then every member's value, then E2090, then the key's text. The body names each member of its schema once, so `MaxOperations` does not bound it. The schema document's `create` lists the members it writes, each `required` one, and the members it refuses (`refused`), and each typed document's `members` with what a create does with each left out ([schema discovery](schema-configuration.md#schema-discovery)).
- The member of a `Writable` many-to-many names the row's related keys, as a replace of the set names them (`{"tags": ["red", "blue"]}`, [change membership](relations.md#change-membership)).
- `ParseCreateBatch(body)` validates a JSON array of objects, each element as `ParseCreate` validates one, an element's error carrying its index. An array of more elements than the resource's `MaxRows` is E2096, refused at the element past the bound, before the rest is read; E2096 also matches `quarry.ErrTooManyRows`.
- `ParseCreateRequest(contentType, body)` reads an HTTP body of `application/json`: an object is a create of one row and an array a batch. The body is read no further than `PatchBodyLimit` (E2063); another media type is 415 E2123 ([body media types](http-errors.md#body-media-types)), and a read that fails is a `*BodyReadError`.
- The server makes a create of its own with `ServerCreate(row)`, every field a create body or the server writes taken from `row` as it is, none left to a default, or with `ServerCreateMap(values)`, a body's members by their JSON names, the `server` fields among them, a member left out taking its default on create, and one required on create refused (E2090). Each value is refused as a body's would be. A field whose `patch_ops` allow no `replace` is written by neither: `ServerCreate` leaves it to its default, and `ServerCreateMap` refuses it (E2091).

For a `json.RawMessage` field declared with `ColumnType` as `core.SQLJSON` or `core.SQLJSONB`, `ServerCreateMap` distinguishes a nil member (SQL NULL) from a present `json.RawMessage("null")` (the JSON document null). An omitted member takes its declared default. A JSON null satisfies a database NOT NULL constraint.

The body parsers take `PatchOption`s, as `ParseMergePatch` does: a policy (`WithPatchConstraints`) and the request's validators (`WithPatchValidators`), each member of the body one operation ([policy](patches.md#policy)). A request is its resource's: a create of another resource's request, over the same table or not, is `quarry.ErrForeign`.

### A key the client names or the server makes

`quarry.ClientOrGeneratedKeys()` lets a create body name its row's key or leave it to the server ([keys of created rows](schema-configuration.md#keys-of-created-rows)), for an API whose clients may keep an id of their own (an import, an idempotent retry) and otherwise get a generated one. The schema document's `key_source` is `client_or_generated`, and its `create` section lists the key's members without `required`.

- A body that names every key column but the tenant column writes that key, held as under `ClientKeys`: a text no item route carries is E2077, two rows of one batch naming it are E2097, and a stored row holding it fails the create with `ErrConflict`, the key's `*ConstraintError` (`Key` true).
- A body that names none takes `KeyGenerator.NewKey(ctx)`'s key, called once for each such row in the batch's order, with the create's context (`quarry.WriteTime` included). A key the generator gives that another row of the batch holds is the server's error, not the request's; one a stored row holds is `ErrConflict`, as under `GeneratedKeys`.
- A body that names part of a key of several columns is E2090 naming the first it leaves out.
- One batch may mix rows of both.
- `ServerCreate(row)` takes the key `row` holds, and leaves it to the generator when each key field holds its type's zero value; `ServerCreateMap(values)` takes the key its values name, or the generator's when they name none.
- `OnConflict` on a target that holds the key resolves a row that names its key against the row holding it, so a client that lost a create's answer may send it again and read back what the first attempt wrote. The target is `quarry.KeyConflict`, or, on a tenant-scoped resource whose key does not hold the tenant column, a `Unique` over the tenant column and the key, since `KeyConflict` there is E2103 ([resolving conflicts](#resolving-conflicts)). A row whose key the generator made conflicts with no row on such a target: a stored row holding that key fails the create as a plain create's conflict does, the key's `*ConstraintError`.

```go
notes, err := quarry.MustDefine[Note]("notes", quarry.ClientOrGeneratedKeys()).
	Bind(provider, quarry.WithKeyGenerator(keys))
rows, err := notes.ParseCreateBatch([]byte(`[{"id":"n-imported","text":"kept"},{"text":"new"}]`))
res, err := notes.Create(ctx, rows, scope, quarry.OnConflict(quarry.KeyConflict, quarry.SkipExisting()))
// res.Created: n-imported under its own key, the new row under keys.NewKey's;
// sent again, n-imported is in res.Existing as the first create wrote it.
```

### How a row is composed

`Create(ctx, rows, scope, opts...)` composes every row before any statement runs:

1. The members its request names.
2. Each member it leaves out that has a default on create (`DefaultOn`, both a create and a replace without it): `Default`'s value, or a `GeneratedDefault` column's `DefaultFunc` (`WithDefaultFunc`), called with `ctx` carrying the create's instant (`quarry.WriteTime`, [defaults](schema-configuration.md#defaults)), written whole as a member is, so a default given as a map is stored as the document's type writes it, as a replace that resets the column stores it. A `DefaultFunc` error fails the create, naming the row (`quarry: devices: create row 3: …`).
3. The key: the request's under `ClientKeys`, `KeyGenerator.NewKey(ctx)`'s under `GeneratedKeys` (the generator `WithKeyGenerator` gave `Bind`, `ctx` carrying the same instant), under `ClientOrGeneratedKeys` the request's, or the generator's for a request that names none ([a key the client names or the server makes](#a-key-the-client-names-or-the-server-makes)), the database's under `DatabaseKeys`, read back with the row. A generator that gives two rows one key, or a row the key another row names, is a server error, not the request's.
4. The tenant, from `Scope.Tenant`. A tenant-scoped resource needs one (`ErrTenantRequired`) that its tenant column can hold (`ErrTenantInvalid`); a global resource's row takes none, and a resource that declares neither refuses one (`ErrTenantUnbound`, [tenancy](schema-configuration.md#tenancy)).
5. The `CreatedAt` and `UpdatedAt` columns, at the resource clock's time read once for the create, the instant steps 2 and 3 read, or a call's `Stamp` or `StampSQL` of `UpdatedAt`'s column.
6. NULL for every other column, the soft-delete column included. A database `DEFAULT` applies only through `DatabaseDefault`, whose column the create never sends and reads back, so every provider stores the same row.

A create writes its tenant's live rows, so `Scope.Governance` or `Scope.IncludeDeleted` is `quarry.ErrWriteScope`.

### Refused before any statement

A batch is refused whole, before anything is written:

- More rows than `MaxRows` (`WriteLimits`, or the call's `WithLimits`) is E2096, which matches `ErrTooManyRows`. A server that gathers rows parsed apart is held to it here.
- Relation members that name more junction rows than `MaxPairs`, counted over every row and relation, are E2098, which matches `ErrTooManyRows`: `index` is the row whose members pass it, `details.field` the relation among them that does, `details.count` the pairs the batch names and `details.limit` the bound ([write limits](schema-configuration.md#write-limits)).
- Two rows with one key, or with the values of one declared `Unique`, are E2097. Its `Index` is the later row, `details.rows` names both, and a unique value's adds `details.constraint`. NULLs never duplicate, as in the databases.

A key or a unique value the table already holds is a `*quarry.ConstraintError` matching `quarry.ErrConflict`, under the `*StatementError` of the `insert` stage; its `Index` is the batch row where the provider can tell ([unique constraints](schema-configuration.md#unique-constraints)).

### Statements and transaction

A create runs in one transaction, or under a savepoint of the transaction the resource runs in (`Resource.In`), which a failed create leaves usable. An error means nothing it wrote is kept, unless `errors.Is(err, quarry.ErrCommitUnknown)`: the `COMMIT`'s outcome is unknown and the create may have been applied, so read before retrying ([which commits](#transactions-run-again)).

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

The read-back is one statement, the keys bound as one parameter as a get's are. A create under no policy reads nothing back for it.

### Resolving conflicts

`quarry.OnConflict(target, resolution)` makes a create resolve a row that conflicts on `target` rather than fail: an upsert. `target` names a declared `Unique` or `LiveUnique` ([unique constraints](schema-configuration.md#unique-constraints)), or is `quarry.KeyConflict` (`"$key"`) for the key; a `LiveUnique` target conflicts with live rows alone. A row conflicts when a row of the table holds its values of the target's columns; a row holding NULL in one of them conflicts with none, as NULLs are distinct. A conflict on any other constraint fails the create as it would without the option.

- `quarry.SkipExisting()` leaves the existing row as it stands and reports it in `CreateResult.Existing`.
- `quarry.MergeExisting(opts...)` writes each of the row's members into the existing row whole, as a replace writes it: a typed document as its type writes it, a type that writes itself as its `Value` writes it, an untyped document as sent, a relation's memberships as exactly the keys given. A member the row does not name keeps its stored value. A body upsert and a `ServerCreate` upsert of the same row store the same values. To merge into a stored document, update the row with a merge patch (`ParseMergePatch`, [resource updates](patches.md#resource-updates)). The write runs under the update's rules: the patch schema (the server patch schema for `ServerCreate`), the request's patch options, `UpdatedAt`'s stamp and `SkipUnchanged`. A member the patch does not write that a response carries, such as the key or a `quarry:"create"` field, is held to the stored value, as a replace holds one (E2092); any other member, a computed column's or one a body may not name, is E2091. Every row's merge is composed before any statement, so such a member refuses the create whether or not its row conflicts. A row the merge changes is reported in `Updated` as the merge left it, and one it leaves unchanged in `Existing`.
  - `quarry.MergeMembers(names...)` limits the merge to those members, by their JSON names: a member it leaves out is the create's alone, neither written into the existing row nor compared with it. A name no field has is refused.
  - `quarry.Revive()` reaches soft-deleted rows too: a deleted existing row is restored (`Restore`), then merged into, and reported in `Updated`. Without it, a soft-deleted row conflicts as a row the scope does not reach does. A resource without a `DeletedColumn` refuses it, and so does a `LiveUnique` target, on which no deleted row conflicts (`ErrUnsupported`).

```go
res, err := devices.Create(ctx, rows, scope,
	quarry.OnConflict("devices_serial", quarry.MergeExisting(quarry.MergeMembers("name", "firmware"))))
// res.Created, res.Updated, res.Existing: the rows by outcome, each in the order of rows.
// *res.Indexes: each one's position among rows. A create without OnConflict leaves Indexes nil.
```

Refused before any statement, beside a plain create's refusals:

- A target the resource does not declare is `quarry.ErrConflictTarget` (422 E2067 naming `on_conflict` over HTTP).
- A target that includes a key column under `GeneratedKeys` or `DatabaseKeys`, or a `DatabaseDefault` column, is E2104. Under `ClientOrGeneratedKeys`, a target that includes only part of a composite key is E2104 if it respects the tenant scope and any row leaves its key to the generator. A generated value could otherwise select another row for the merge. When the target includes the entire key, only rows that supply their keys can resolve a conflict. A generated key that already exists fails as it would on a plain create.
- On a tenant-scoped resource, a target that does not hold the tenant column is E2103, since another tenant's row could hold the row's values: the constraint spans tenants. This refuses `KeyConflict` too where the key does not hold the tenant column. Each error names the constraint in `details.constraint`, the key's none.
- Two rows with one value of the target are E2097, as two of the key or of any declared `Unique` are.

A create with `OnConflict` runs in one transaction, or under a savepoint of `Resource.In`'s, and a transaction that fails to serialize runs again from the start where the provider runs its own transactions again (CockroachDB):

1. **Insert.** The rows, ordered by their values of the target, in the chunks a plain create sends, as `INSERT … ON CONFLICT (<target columns>) DO NOTHING RETURNING`. The rows it returns are created, with their pairs and the policy's read-back as a plain create's. Two creates of overlapping rows insert them in one order, so one waits for the other rather than each for the other: inserted in opposite orders, PostgreSQL detects a deadlock (40P01).
2. **Read.** One read of the existing rows holding the skipped rows' values, under the floor an update in the same scope selects its targets by: the tenant, live rows (every row under `Revive`) and the policy. It locks them (`FOR UPDATE`), in key order. A skipped row whose existing row it does not find, one deleted since or that the scope does not reach (soft-deleted, or hidden by the policy), is inserted once more; a row that conflicts again is the `*ConstraintError` matching `ErrConflict` (409 E2093) a plain create's conflict would be, so the create tells nothing of a row its scope does not reach.
3. **Merge.** Under `MergeExisting`: the restore of the revived rows, then one update batch of every row's members, with `SkipUnchanged`. A merge that changes a relation's pairs or carries a precondition runs as an update of its own row, since an update batch writes neither, and reports the row in `Updated` when it wrote the row: a column, or a membership ([membership writes](patches.md#membership-writes)).

Concurrent creates of the same values each resolve rather than fail: one creates the row, the others merge into it or skip it, on every provider and at PostgreSQL's and CockroachDB's `READ COMMITTED`. A resource's `BuildCreate` refuses `OnConflict` (`ErrUnsupported`): which rows the merge writes depends on what the insert returned. Its stages are a plain create's `insert`, the read under `quarry.OperationGet` (`page`) and the update batch's ([observing stages](operations.md#observing-stages)).

Over HTTP the create route takes the target and the resolution as `?on_conflict=<name|$key>&resolution=merge|skip` ([exchange routes](../exchange/README.md#routes)): `merge` needs the resource to serve updates (`quarry.Operations`), and `Revive` and `MergeMembers` are the Go API's alone. The answer is `{"created": [...], "updated": [...], "existing": [...], "indexes": {"created": [...], "updated": [...], "existing": [...]}}`, 201 when every row was created and 200 otherwise, and for one row its `ETag`, with its `Location` only when the row was created.

### Building a create's statements

`BuildCreate(ctx, rows, scope, opts...)` composes the create as `Create` does and returns its `*quarry.CreatePlan` for an application that runs the statements itself, in one transaction:

1. `Inserts`, in order: each chunk's `INSERT … RETURNING` returns the resource's `Columns` of rows `First` to `First+Rows-1`.
2. `Relations(owners)`, where `owners` are the inserted rows' keys in the create's order, as the inserts returned them: a database-filled key is known only then. `HasRelations` reports whether there are any.
3. `Reread(owners)`, nil when there is nothing to read again. When `Admits` reports a policy, it selects the rows the floor and the policy pass, and the application must refuse the create (E2085) and roll back when it returns fewer rows than `owners`.

`Describe` lists the stages in that order. On CockroachDB `BuildCreate` refuses a resource no catalog read has found yet (`ErrCatalogUnchecked`, [the catalog check](operations.md#the-catalog-check)).

### Observing a create

A create's stages run under `quarry.OperationCreate`: `insert` for each chunk, `relations` for each relation's pairs and `reread`, each with its `*StatementError` name ([observing stages](operations.md#observing-stages)). A resource no read has answered checks itself on its first create, as on its first list.

## Replaces

A replace serves `PUT` on an item: its body is the row whole, what a get answers for it, and the row becomes that body. A parser validates it into a `*quarry.ReplaceRequest`, and `Replace` writes it over the row of a key under the server's scope.

```go
put, err := devices.ParseReplaceRequest(r.Header.Get("Content-Type"), r.Body)
if err != nil {
	s.answer(w, r, err) // exchange.Problem: E2063, E2076, E2086, E2090, E2091, or a member's own code
	return
}
res, err := devices.Replace(ctx, put, quarry.Key{id}, quarry.Scope{Tenant: tenantID})
if err != nil {
	/* E2092 (409), ErrNotFound (E2101, a key the scope reaches no row of) and ErrConflict (E2093, a
	   unique value another row holds) are the request's: exchange.Problem answers them. Nothing was
	   kept, unless ErrCommitUnknown */
}
// res.Changed: the row as stored, or res.Unchanged under SkipUnchanged when nothing changed.
```

### Reading a replace body

- `ParseReplace(body)` validates one JSON object, every member by its JSON name. Each member a patch may replace (`quarry:"patch"`, the memberships of `Writable` relations, unless `patch_ops` allow no `replace`) is held to what a patch of its field takes, as a `replace` operation of the whole member: a document is replaced, not merged, and a relation's memberships become exactly the keys given, none for `null`, which a get answers for a relation field it does not fill.
- A member a response carries that the replace does not write may be left out or carry the stored value: the key, the tenant, a lifecycle column, a `create`, `server`, computed or read-only field, and a `patch` field whose `patch_ops` allow no `replace` (an append-only array's), which only its patches write. `Replace` compares it with the row under the row's lock, before anything is written: as its column compares values, so a timestamp at the same instant in another offset, a UUID in either case or a document with its members in another order is the stored value. Another value is E2092, naming the member, and nothing is written. A client can therefore read a row, change it and put it back without stripping members.
- A member the resource stores no column of, a field the service fills, is E2091, as in a create: there is no stored value to hold it to. So is a member no response carries whose `patch_ops` allow no `replace`. A member no field has is E2076, as in a patch.
- A `null` for a nullable field whose `patch_ops` allow no `remove` (`patch.PathSchema.RefusesClear`) would clear a value no patch may clear ([validation](patches.md#validation)), so `Replace` holds it to the stored row too, under the row's lock: it passes where the stored value is NULL, so what a get answers goes back whole, and is E2064 naming the member, with nothing written, where a value is stored. `ServerReplace` holds a nil such field the same. A `null` for a field that is not nullable is E2077 at parse, as on every other path.
- A document member's tags apply as a replace's ([document member rules](schema-configuration.md#document-member-rules)): a member the document leaves out takes its `default` where `default_on` lists `replace`, and one `required` on `replace` is E2077 naming it; each member is held to its constraint tags. An upsert's update writes each member it names as a replace does, after its body was held to a create's rules.
- A writable member a response carries that the body leaves out is reset: to its default on replace (`Default`, or a `GeneratedDefault` column's `DefaultFunc` called with the replace's context, which carries the instant its `UpdatedAt` stamp is taken from, `quarry.WriteTime`; a default `DefaultOn` scopes to create alone resets nothing), or NULL, and a relation's memberships emptied. A member required on replace left out is E2090 ([required fields](schema-configuration.md#required-fields)), and so is one that declares no default on replace and whose field holds no NULL or allows no `remove`: the replace could not reset it.
- The schema document's `replace` states each of these rules: its `fields` are the members it writes, each it requires marked `required`, each typed document's `members` with what a replace does with each left out, `held` the members it compares and `refused` those that are E2091. The body is not bounded by `MaxOperations`.
- A writable member no response carries, a `Writable` relation the row type has no field of or a patch column the resource does not read (`ReadColumns`), is not part of what the client read: leaving it out keeps it as stored, and naming it writes it.
- `ParseReplaceRequest(contentType, body)` reads an HTTP body of `application/json`, no further than `PatchBodyLimit` (E2063); another media type is 415 E2123 ([body media types](http-errors.md#body-media-types)), and a read that fails is a `*BodyReadError`.
- `ServerReplace(row)` is the server's replace: every field the server writes (`patch`, `create` and `server` fields, the memberships of `Writable` relations the row type has a field of) taken from `row` as it is, none left to a default, a nil relation field emptying its memberships. The key, the tenant, the lifecycle columns, read-only fields and fields whose `patch_ops` allow no `replace` are neither written nor compared, so `row` may be one the server read or built.

The parsers take `PatchOption`s, as `ParseMergePatch` does ([policy](patches.md#policy)). A request is its resource's: a replace of another resource's request is `quarry.ErrForeign`.

### How a replace runs

`Replace(ctx, req, key, scope, opts...)` composes one patch that writes every member the request writes and every member it resets, and runs it as `Update` runs a patch by key: under the floor a list in the scope reads (the tenant, live rows, `Scope.Policy`), in one transaction or under a savepoint of the one the resource runs in (`In`), with the lifecycle columns, the call's `UpdateOption`s and the resource's observer. It needs no executor operation of its own.

- A key the scope reaches no row of, none, another tenant's or a soft-deleted one, is `quarry.ErrNotFound`: a replace never creates a row; creating is `Create`'s.
- A replace that names members it holds to the stored row reads the row first under its lock (the `current` stage), the sink compares them, and only then does the `owner` statement write, reaching that row alone: a row restored after `current` read none is not found, never written uncompared ([locked targets](patches.md#locked-targets)).
- Under `SkipUnchanged` a replace that writes the stored values reports the row `Unchanged` and leaves its `UpdatedAt` and version, so an ETag computed from the row does not move. One that writes the stored columns and moves a membership writes the row: `Changed`, stamped and counted ([membership writes](patches.md#membership-writes)).
- With `quarry.Judge` the members a replace holds are compared first, and the function then sees the row it would leave ([judging rows](patches.md#judging-rows)). The body's broken constraints are refused when it is parsed, as ever.
- Its stages run under `quarry.OperationReplace`.

A conditional replace runs in the application's own `Provider.Transact`, after a get with `ForUpdate` that checks the row is as the client read it (below).

### Building a replace's statements

`BuildReplace(ctx, req, key, scope, opts...)` composes the replace as `Replace` does, `ctx` passed to the `DefaultFunc`s of the members it resets, and returns the `*quarry.ReplacePlan[T]` it runs, for an application that runs the statements itself. A `ReplacePlan` is the `UpdatePlan` of the patch the replace composed ([building an update](patches.md#resource-updates)), with the comparison of the members its body names that it does not write:

1. `Current`, when the plan has it, reads the row as it stands and locks it. A plan that holds members (`Judges`) always has it, unless `Owner` writes no column (`Assigns`), when `Owner`'s locking `SELECT` reads the row instead.
2. `Judge(rows)` compares the held members with `Current`'s rows, before `Owner` runs, or, for a plan without `Current`, with `Owner`'s rows before the relation statements. It returns E2092, or E2064 for a null that would clear a value no patch may clear, and the application rolls back: nothing is written. A plan that holds nothing passes every row.
3. `Owner(locked)`, `locked` the key of the row `Current` returned (nil without `Current`), then `Relations`, `Touch` and `Reread` for the key of the row `Owner` returned, as an update's plan runs them ([locked targets](patches.md#locked-targets)). With `Current` and no row from it, `Owner(nil)` is nil: nothing is written.

No row from `Current` or `Owner` is `ErrNotFound`: a replace never creates a row. `Describe` lists the stages under `OperationReplace`. On CockroachDB `BuildReplace` refuses a resource no catalog read has found yet (`ErrCatalogUnchecked`). Its other refusals are `Replace`'s, before anything is compiled.

## Deletes

A delete serves `DELETE` on an item or on a collection's keys. `Delete` removes the rows a target names under the server's scope: by key (`ByID`, `ByIDs`, `ByKey`, `ByKeys`) or by filter (`ByFilter`), as an update's target names them.

```go
res, err := devices.Delete(ctx, quarry.ByIDs("d1", "d2"), quarry.Scope{Tenant: tenantID})
if err != nil {
	/* ErrTooManyRows is a filter matching more than MaxRows; a *ConstraintError of kind
	   ConstraintReference a has-many row that restricts it. Nothing was kept, unless ErrCommitUnknown */
}
// res.Deleted: the rows deleted. res.Missing: the keys the scope reaches no row of.
// res.RelationRows: the pairs a hard delete removed.
```

### Soft and hard

- **Soft.** On a resource that declares `DeletedColumn`, a delete is an update: it stamps the deleted column with the resource clock's instant, read once for the call, and `UpdatedAt` with the later of that instant and a step past the row's stamp ([update stamps](schema-configuration.md#update-stamps)), and counts the version. A call's `Stamp` of `UpdatedAt`'s column replaces the clock's time for it, and `Stamp` or `StampSQL` of another column writes that column too. The row keeps its memberships and the rows that reference it, so a restore brings it back whole. `Deleted` holds the rows as the delete left them.
- **Hard.** `quarry.Hard()`, or a resource without a deleted column, removes the rows. `Deleted` holds them as they stood. A hard delete writes no column, so a `Stamp` or `StampSQL` is refused.
- **Purge.** A hard delete under `Scope.IncludeDeleted` reaches the target's soft-deleted rows as well as its live ones.

A delete is held to the scope a list in the same scope reads: the tenant, live rows and `Scope.Policy`. A soft delete therefore finds a row deleted already missing, and `Scope.IncludeDeleted` on a soft delete is `quarry.ErrWriteScope`, as is `Scope.Governance` on any delete. A tenant-scoped resource needs `Scope.Tenant` (`ErrTenantRequired`).

### Targets and missing keys

- A key target's keys the scope reaches no row of are `Missing`, each once, as the call named it: another tenant's, one the policy refuses, one a soft delete finds deleted, or none. The rest are deleted.
- `quarry.RequireAll()` refuses a delete with a missing key: `quarry.ErrNotFound`, naming the caller's index of the first, and nothing is deleted. A soft delete judges the targets under their lock before it writes, and a hard delete judges the rows it deleted before it commits.
- A target naming more keys than `MaxRows` (`WriteLimits`, or the call's `WithLimits`) is `ErrTooManyRows` before anything runs. A `ByFilter` target that matches more rows than `MaxRows` is `ErrTooManyRows` too, and nothing is deleted: a hard delete counts the target under its lock to one row past the bound before it deletes, and a soft delete counts it as an update does.
- The zero `Target` is `quarry.ErrNoTarget`, and a filter another resource parsed `quarry.ErrForeign`.

### Pairs and the rows that reference a row

A hard delete removes the pairs of each `Writable` many-to-many first, in the same transaction, then the rows; `RelationRows` counts the pairs. The pairs of a many-to-many that is not `Writable` are the schema's: a pair table's foreign key decides.

A has-many relation declares what a hard delete of its owner does to the related rows, its `OnDelete`:

- **`quarry.Restrict`**, the default: a related row refuses the delete. It fails with a `*quarry.ConstraintError` of kind `ConstraintReference`, its `Table` the resource's, under the `*StatementError` of the `delete` stage, and nothing is deleted.
- **`quarry.Cascade`**: the related rows are deleted too, and their own has-many rules apply in turn, to any depth, a self-referencing tree included.
- **`quarry.SetNull`**: the related rows stay, their foreign key columns set to NULL but the tenant column, which a row keeps.
- **`quarry.Orphan`**: the related rows stay as they are, still naming the deleted owner: a relation the schema enforces no foreign key of, such as a history kept after its subject goes.

```go
quarry.Related(owners, "devices", quarry.HasMany(devices, "owner_id", quarry.OnDelete(quarry.Cascade)))
```

- The providers leave each rule to the schema, which the [catalog check](operations.md#the-catalog-check) holds to it, the default as a declared rule. `Restrict`, `Cascade` and `SetNull` need a foreign key from the relation's columns to the owner's whose `ON DELETE` carries the rule out (`RESTRICT` or `NO ACTION`, `CASCADE`, `SET NULL`), on a connection that enforces it; `Orphan` needs none the connection enforces. A has-many over a table with no such foreign key is therefore refused until it declares `OnDelete(quarry.Orphan)` or the migration adds the key, so a delete does the same on every provider. `quarrysql.Open` has every SQLite connection enforce foreign keys (`PRAGMA foreign_keys`), which SQLite leaves off; a database the application opens for `quarrysql.New` sets `_pragma=foreign_keys(1)` itself. A row a cascade reaches loses its `Writable` pairs through the pair table's foreign key. The `ConstraintError` of a refused delete names the foreign key on PostgreSQL and CockroachDB, and nothing on SQLite.
- `OnDelete` is a has-many's alone: a belongs-to's owner is the row holding the foreign key, and a hard delete removes a `Writable` many-to-many's pairs itself. `SetNull` needs a foreign key column that holds NULL, the tenant column aside, and a foreign key that clears no other: one that pairs the tenant columns names the columns to clear, `ON DELETE SET NULL (site_id)`, which PostgreSQL 15 and later have, and PostgreSQL 14, SQLite and CockroachDB do not ([keys that hold the tenant](relations.md#keys-that-hold-the-tenant)).
- A belongs-to restricts a hard delete of the row it names on its own, as its foreign key does, unless a has-many over the same columns declares the rule ([references](#references)).
- A soft delete applies no rule: the row is still there.

### Statements and transaction

A delete runs in one transaction, or under a savepoint of the transaction the resource runs in (`Resource.In`), which a failed delete leaves usable. An error means nothing it wrote is kept, unless `errors.Is(err, quarry.ErrCommitUnknown)`.

- A soft delete runs as an update ([resource updates](patches.md#resource-updates)): under `RequireAll` it reads the target's rows under their lock first (`current`); otherwise it locks a filter's or several keys' rows in key order (`lock`). Then one `UPDATE … RETURNING` writes the rows that statement locked (`owner`).
- A hard delete on PostgreSQL and CockroachDB locks the target's rows in key order first (`lock`, `SELECT <key columns> … ORDER BY … FOR UPDATE`) when it targets a filter, several keys or rows with pairs, so two deletes over overlapping rows lock them in one order and a filter is counted before anything is deleted. SQLite's write transaction already holds every other writer off, so there it reads only a filter's keys, to count them. Then, for the rows `lock` returned and no other ([locked targets](patches.md#locked-targets)), one `DELETE` per `Writable` many-to-many removes the rows' pairs (`relations`), and one `DELETE … RETURNING` removes the rows that hold no pair (`delete`): a row a write that does not lock it pairs in between, from the relation's other side without a foreign key, is left with its pairs. A row that comes to match the target after `lock` ran is not the delete's: the owner row stays the lock unit of its memberships ([locking reads](#locking-reads)). No row from `lock` deletes nothing.

### Building a delete's statements

`BuildDelete(target, scope, opts...)` composes the delete as `Delete` does and returns its `*quarry.DeletePlan` for an application that runs the statements itself, in one transaction:

- A soft delete is `Soft`, the `*UpdatePlan` it runs.
- A hard delete is `Lock`, when set, which returns the key columns of the rows it locked, in key order; then `Pairs(locked)` in order and `Owner(locked)`, `locked` the keys `Lock` returned, or nil without `Lock`. Both reach those rows alone, and are nil when `Lock` returned no row: nothing is deleted. When `MaxRows` is set, the application refuses the delete (`ErrTooManyRows`) and rolls back when `Lock` returns more than `MaxRows` rows.

`Describe` lists the stages under `OperationDelete`. On CockroachDB `BuildDelete` refuses a resource no catalog read has found yet (`ErrCatalogUnchecked`).

### Observing a delete

A delete's stages run under `quarry.OperationDelete`: a soft delete's are its update's (`current` or `lock`, then `owner`), and a hard delete's `lock`, `relations` for each relation's pairs and `delete`, each with its `*StatementError` name ([observing stages](operations.md#observing-stages)).

## Restores

`Restore(ctx, target, scope, opts...)` brings a soft-deleted row back: the update that clears the deleted column, stamps `UpdatedAt` past the row's stamp ([update stamps](schema-configuration.md#update-stamps)) and counts the version, under the call's `UpdateOption`s (`Stamp`, `Increment`, `WithLimits`).

```go
res, err := devices.Restore(ctx, quarry.ByID(id), quarry.Scope{Tenant: tenantID})
// res.Changed: the rows restored. res.Unchanged: target rows that were live already.
```

- It reaches the target's rows deleted or not, as `Scope.IncludeDeleted` would, and is held to the rest of the scope: the tenant and `Scope.Policy`, which judges each row as it stands. The rows its relations reach stay live rows.
- A live target row is `Unchanged` and keeps its stamps and version, as under `SkipUnchanged`. A key the scope reaches no row of is in neither list.
- A `ByFilter` target that matches more rows than `MaxRows` is `ErrTooManyRows`, and nothing is restored. The zero `Target` is `ErrNoTarget`, and `Scope.Governance` `ErrWriteScope`.
- A resource without a deleted column refuses it (`quarry.ErrUnsupported`) and serves no restore route: its `Operations` list `restore` only with a `DeletedColumn`.
- It runs in one transaction, or under a savepoint of the one the resource runs in, as an update under `SkipUnchanged`: `current` reads the target's rows under their lock, and `owner` writes those it restores. Its stages run under `quarry.OperationRestore`, and it needs no executor operation of its own.

`BuildRestore(target, scope, opts...)` composes the restore as `Restore` does and returns the `*quarry.UpdatePlan` it runs, for an application that runs the statements itself ([building an update](patches.md#resource-updates)): `Current`, then `Owner`, in one transaction. `Describe` lists its stages under `OperationRestore`. On CockroachDB it refuses a resource no catalog read has found yet (`ErrCatalogUnchecked`). Its other refusals are `Restore`'s.

## References

A belongs-to names a row of its target: `quarry.BelongsTo(suppliers, "supplier_id")` declares that each product's `supplier_id` names a supplier, as the schema's foreign key holds it. Every write is held to it on every provider: a create, a replace, an update and each of their batches.

```go
quarry.Related(products, "supplier", quarry.BelongsTo(suppliers, "supplier_id"))
quarry.Related(readings, "sensor", quarry.BelongsTo(sensors, "sensor_id", quarry.Unenforced())) // kept after the sensor goes
```

- A row whose columns name no row of the target is refused with a `*quarry.ConstraintError` of kind `ConstraintReference`, coded E2099 (`quarry.ECodeReferenceViolated`), which `exchange.Problem` answers 409, and nothing of its batch is written.
- When both resources are tenant-scoped and the relation is not `PolicyScoped`, the row named must be the writer's tenant's: a product naming another tenant's supplier is refused as one naming none. Otherwise the row named need only exist: a `Global` resource's row, or a `PolicyScoped` relation's, whose rows the server's policy shares across tenants.
- A NULL in any of the columns names no row and is written, as a foreign key's `MATCH SIMPLE` holds it. A soft-deleted target row still exists, so a row may name it.
- An update or a replace that leaves the columns as they were does not look the row up again.
- A hard delete of a row another row names is refused the same way, unless a has-many over the same columns, the belongs-to's inverse, declares the `OnDelete` that carries it out ([pairs and the rows that reference a row](#pairs-and-the-rows-that-reference-a-row)). So is an update that rewrites the columns a row names, where they are a `Unique`'s rather than the key, unless another row holds the old values.

The columns a belongs-to references, the target's key or its `References` columns, must be the target's key or a `quarry.Unique` it declares, since a foreign key references a unique key; `NewModel` refuses any other, a `quarry.LiveUnique` among them, whose partial index no foreign key can reference. Where the tenant is held, the foreign key pairs the tenant columns too, so the `Unique` may hold the target's tenant column beside them: `References("code")` within a tenant references `quarry.Unique("suppliers_tenant_code", "tenant_id", "code")`, whose codes repeat across tenants.

- The providers leave the reference to the schema's foreign key, which the [catalog check](operations.md#the-catalog-check) holds to the declaration: one from the belongs-to's columns to the referenced ones, the tenant columns paired too where the tenant is held, on a connection that enforces it, whose `ON DELETE` restricts (`NO ACTION` or `RESTRICT`) unless the inverse has-many declares the rule it carries out. The `ConstraintError` of a refused write names the foreign key on PostgreSQL and CockroachDB, and nothing on SQLite.

`quarry.Unenforced()` declares a belongs-to the schema holds no foreign key of, such as a reading kept after its sensor goes, or a reference the application reconciles later: every provider writes whatever the row names, and deletes a row others name, and the catalog check refuses a foreign key that covers its columns. The has-many over the same columns, where the model declares one, must agree: an enforced belongs-to's declares a rule other than `Orphan`, and an `Unenforced` one's declares `OnDelete(quarry.Orphan)`. `NewModel` refuses a disagreement, so a model states each relation's enforcement once.

## Concurrency

Three tools keep concurrent writers from losing each other's work, each on every provider.

### Version columns

`quarry.VersionColumn(column)` declares a lifecycle column quarry moves on every write that changes a row: 1 on create, one more on each update, batch row or replace that writes the row's columns or moves its memberships ([membership writes](patches.md#membership-writes)). A write that changes both moves it once. A row a `SkipUnchanged` write leaves, and a membership write that moves no membership, keep their version. The column is an integer that holds no NULL, and no call increments or stamps it (`Increment` and `Stamp` of it are refused).

A server compares the version a client read with the row's, in the transaction that writes it after a get with `ForUpdate`, so a client that read a stale row is refused instead of overwriting the newer one. Over HTTP the item routes do this for an `If-Match` (`exchange.Conditional`), with `rowtag.Version` naming each row's state by its version ([conditional requests](../exchange/README.md#conditional-requests)). A membership is part of that state: a write that adds or removes one moves the row's version and its `UpdatedAt` stamp, by the strictly increasing rule a column write stamps by ([update stamps](schema-configuration.md#update-stamps)), so a client that read the row before another writer moved its memberships is refused too, whichever column its ETag reads.

### Locking reads

`quarry.ForUpdate()` locks the rows a get reads until the transaction the resource runs in ends, so no other transaction writes them first: read with `ForUpdate`, decide, write, in one transaction. PostgreSQL and CockroachDB take the lock with `SELECT … FOR UPDATE` on the resource's rows alone, not its includes' or expansions'; SQLite's write transaction already holds every other writer off. A get outside a transaction, whose lock would end with its statement, is `quarry.ErrNoTransaction` before anything runs.

The owner row is the lock unit of its memberships: every write that changes a row's memberships takes that row's lock first, as a column write does. A membership-only patch's `owner` statement is a `SELECT … FOR UPDATE` of the owners, a column write's `UPDATE` locks them, a replace rides the update, and a create's pairs follow its own `INSERT`. A locked read of a row therefore sees memberships no concurrent writer can change.

### Transactions run again

`Provider.Transact(ctx, fn)` runs `fn` in a transaction of its own and commits it. `fn` scopes each resource to the transaction (`Resource.In`), and none of its writes is kept unless all are:

```go
err := p.Transact(ctx, func(ctx context.Context, tx *quarry.Tx) error {
	in, err := devices.In(tx)
	if err != nil {
		return err
	}
	row, err := in.Get(ctx, nil, quarry.Key{id}, scope, quarry.ForUpdate())
	if err != nil {
		return err
	}
	patch, err := devices.ParseMergePatch(renamed(row.Item))
	if err != nil {
		return err
	}
	_, err = in.Update(ctx, patch, quarry.ByID(id), scope)
	return err
})
```

- An error `fn` returns rolls the transaction back and is `Transact`'s, the rollback's failure joined when it fails too; so is a failed commit. A panic in `fn` rolls it back and panics on.
- Once `fn` returns, the transaction settles as a write's own does, past `ctx`'s cancellation: a deadline that ends after `fn`'s last statement neither discards what `fn` wrote nor leaves the commit's outcome unknown. On PostgreSQL and CockroachDB the `COMMIT` or `ROLLBACK` is bounded by the settle timeout (`settle_timeout`, default `10s`), and one still in flight when it runs out is `quarry.ErrCommitUnknown`; on SQLite it takes no deadline, and the busy timeout bounds its wait for a lock. A transaction from `Provider.Begin` settles the same way when the handler calls `Commit` or `Rollback` ([transactions](integrations.md#transactions)).
- When the database aborts the transaction to keep transactions serializable or to break a deadlock (`quarry.ErrSerialization`, SQLSTATE 40001 or 40P01), at any statement or at the commit, `Transact` runs `fn` again from its start in a new transaction, as far as the provider's `quarry.RetryPolicy` allows: CockroachDB's runs up to 5 attempts by default (`quarrycrdb.Retries`, `max_attempts`), PostgreSQL's one unless the application allows more (`quarrypgx.Retries`, `max_attempts`). `fn` must do nothing outside the transaction that another run would repeat. A commit whose outcome is unknown (`quarry.ErrCommitUnknown`) is never run again.
- `quarry.ErrCommitUnknown` is a `COMMIT` whose outcome the provider cannot know, a write's own or a transaction's, so what it wrote may have been applied: read the rows back before sending it again. On PostgreSQL it is a `COMMIT` still in flight when the connection failed or the settle timeout ran out (or, for a wrapped `Tx`, the context of its `Commit` ended), a `FATAL` that ended the session, or an answer of `40003` (statement completion unknown); a `COMMIT` PostgreSQL refused with any other `ERROR`, `57014` from a cancel request during its deferred triggers among them, rolled back and kept nothing. On CockroachDB it is any of those, `40003` being its ambiguous result, and `57014`, which CockroachDB answers whether or not the commit took when its `statement_timeout` or `transaction_timeout` cuts a `COMMIT` short ([server-side bounds](operations.md#server-side-bounds)). SQLite's commit always answers.
- PostgreSQL's transactions run at `READ COMMITTED` and are not aborted for serializability, so `Transact` runs `fn` once there; a read-modify-write takes `ForUpdate`. SQLite runs it once: its writer holds every other writer off.
