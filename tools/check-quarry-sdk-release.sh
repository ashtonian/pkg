#!/usr/bin/env bash
# Exercise the public SDK outside its source tree and dependency graph.
set -euo pipefail
repo_root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
sdk=$(cd -- "${QUARRY_SDK_DIR:-$repo_root/quarry/sdk/ts}" && pwd)
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
if [[ $# == 2 && $1 == --registry && $2 =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
    expected_version=$2
    package="@ashtonian/quarry@$expected_version"
    registry=true
elif [[ $# -le 1 ]]; then
    expected_version=$(node -p 'JSON.parse(require("node:fs").readFileSync(process.argv[1], "utf8")).version' "$sdk/package.json")
    registry=false
else
    echo 'usage: check-quarry-sdk-release.sh [tarball | --registry version]' >&2
    exit 2
fi
if [[ $registry == false && ! -f "$sdk/dist/index.js" ]]; then
    echo 'quarry-sdk-release-check: run make test-quarry-sdk to build the SDK first' >&2
    exit 1
fi
if [[ $registry == false && $# == 1 ]]; then
    package=$(cd -- "$(dirname -- "$1")" && pwd)/$(basename -- "$1")
elif [[ $registry == false ]]; then
    pnpm --dir "$sdk" pack --pack-destination "$scratch" > /dev/null
    package="$scratch/ashtonian-quarry-$expected_version.tgz"
fi
# A fresh project, store and metadata cache. A registry version npm has not shown pnpm yet
# is retried for up to QUARRY_SDK_REGISTRY_RETRY_SECONDS, and npm's version document must
# name the bytes pnpm locked.
consumer=$(node "$repo_root/tools/check-quarry-sdk-registry.mjs" install "$scratch" "$package")
cd "$consumer"
cat > tsconfig.json <<'JSON'
{
  "compilerOptions": {
    "target": "ES2023", "module": "Node16", "moduleResolution": "Node16",
    "strict": true, "noUncheckedIndexedAccess": true,
    "exactOptionalPropertyTypes": true, "types": [],
    "lib": ["ES2023", "DOM"], "outDir": "dist"
  },
  "include": ["index.ts"]
}
JSON
cat > index.ts <<'TS'
import { filter, or, sort, SCHEMA_VERSION } from "@ashtonian/quarry";
import { ApiError, Code } from "@ashtonian/quarry/core";
import type { CreateInput, ExpandableField, FieldCapability, FilterExpression, FilterField, FilterValue, ListOptions, ListResult, ReplaceInput, ResourceCapabilities, WriteCapability } from "@ashtonian/quarry/filter";
import { validatePatch } from "@ashtonian/quarry/patch";

type Product = { id: string; price: number };
const query = filter<Product>().where("price", { $lt: 20 }).build();
if (JSON.stringify(query) !== '{"price":{"$lt":20}}') throw new Error("filter wire contract");
if (JSON.stringify(or<Product>(query, { id: "a" })) !== '{"$or":[{"price":{"$lt":20}},{"id":"a"}]}') throw new Error("or wire contract");
if (sort<Product>().desc("price").toString() !== "-price") throw new Error("sort wire contract");
// Declarations made outside the package type the same builders and list
// options, an expanded relation's mask by its target's declaration.
interface Reviews extends ResourceCapabilities {
  filter: { id: FieldCapability<string, "eq" | "in">; stars: FieldCapability<number, "gte"> };
  sort: never;
  include: never;
  facet: never;
  mask: "id" | "stars";
  expand: never;
}
interface Products extends ResourceCapabilities {
  filter: {
    id: FieldCapability<string, "eq" | "in">;
    price: FieldCapability<number, "lt" | "gte">;
    reviews: FieldCapability<string, "some", Reviews>;
  };
  sort: "price";
  include: never;
  facet: never;
  mask: "id" | "price";
  expand: "reviews";
}
const typed: ListOptions<Products> = {
  filter: filter<Products>().where("price", { $lt: 20 }).build(), sort: "-price", fields: ["id"],
  expand: ["reviews"], expandFields: { reviews: ["stars"] },
};
if (JSON.stringify(typed.filter) !== '{"price":{"$lt":20}}') throw new Error("typed filter wire contract");
// @ts-expect-error price is no expandable relation
const unexpandable: ListOptions<Products> = { expand: ["price"] };
// @ts-expect-error name is no field Reviews masks
const unmaskable: ListOptions<Products> = { expand: ["reviews"], expandFields: { reviews: ["name"] } };
// @ts-expect-error price declares no eq, so it takes no bare value
filter<Products>().where("price", 20);
// @ts-expect-error id is not sortable
sort<Products>().asc("id");
// Code generic over X: an expression taken whole, and a builder whose
// operand is typed as the field takes it, for a row type and a declaration.
function scoped<X>(expr: FilterExpression<X>): FilterExpression<X> {
  return expr;
}
function byField<X, K extends FilterField<X>>(field: K, value: FilterValue<X, K>): FilterExpression<X> {
  return filter<X>().where(field, value).build();
}
function expanding<X>(relation: ExpandableField<X>, opts: ListOptions<X>): ListOptions<X> {
  return { ...opts, expand: [...(opts.expand ?? []), relation] };
}
if (JSON.stringify(scoped<Product>({ price: { $lt: 20 } })) !== '{"price":{"$lt":20}}') throw new Error("generic row filter");
if (JSON.stringify(scoped<Products>({ price: { $gte: 1 } })) !== '{"price":{"$gte":1}}') throw new Error("generic typed filter");
if (JSON.stringify(byField<Product, "id">("id", "a")) !== '{"id":"a"}') throw new Error("generic row builder");
if (JSON.stringify(byField<Products, "price">("price", { $lt: 20 })) !== '{"price":{"$lt":20}}') throw new Error("generic typed builder");
if (JSON.stringify(expanding<Products>("reviews", { fields: ["id"] }).expand) !== '["reviews"]') throw new Error("generic typed expansion");
if (JSON.stringify(expanding<Product>("anything", {}).expand) !== '["anything"]') throw new Error("generic row expansion");
// @ts-expect-error price declares no eq, in generic code too
scoped<Products>({ price: 20 });
// A declaration's create and replace sections type the bodies; without
// them a body is any part of the row, and the row whole.
interface Priced extends ResourceCapabilities {
  filter: { id: FieldCapability<string, "eq"> };
  sort: never;
  include: never;
  facet: never;
  mask: never;
  expand: never;
  create: { fields: { id: WriteCapability<string, true>; price: WriteCapability<number> }; refused: "version" };
  replace: { fields: { price: WriteCapability<number, true> }; refused: never; held: "id" | "version" };
}
const createBody: CreateInput<Priced, Product> = { id: "a" };
const replaceBody: ReplaceInput<Priced, Product> = { id: "a", price: 2 };
const untypedCreate: CreateInput<Products, Product> = { price: 1 };
if (JSON.stringify([createBody, replaceBody, untypedCreate]) !== '[{"id":"a"},{"id":"a","price":2},{"price":1}]') throw new Error("typed write bodies");
// @ts-expect-error id is required
const keyless: CreateInput<Priced, Product> = { price: 1 };
// @ts-expect-error version is quarry's to write
const versioned: CreateInput<Priced, Product> = { id: "a", version: 1 };
// @ts-expect-error price is required
const priceless: ReplaceInput<Priced, Product> = { id: "a" };
if (Code.PreconditionFailed !== "E2094" || Code.NotFound !== "E2101") throw new Error("error codes");
const page: ListResult<Product> = {
  items: [], page_info: { has_next_page: false, has_prev_page: false },
};
if (page.items.length || SCHEMA_VERSION !== 2) throw new Error("schema/page contract");
if (typeof ApiError !== "function" || typeof validatePatch !== "function") throw new Error("public subpath exports");
TS
node "$sdk/node_modules/typescript/bin/tsc6" -p tsconfig.json --noEmit
node "$sdk/node_modules/@typescript/native/bin/tsc" -p tsconfig.json
node dist/index.js
# The exports' default condition serves require, which loads the ES module
# on every Node the package's engines admit.
node -e 'const p = require("@ashtonian/quarry"); if (typeof p.or !== "function" || typeof require("@ashtonian/quarry/filter").and !== "function") throw new Error("require entry points"); if (require("@ashtonian/quarry/package.json").name !== "@ashtonian/quarry") throw new Error("package.json export")'
# Every map resolves within the installed package, including declaration maps.
node --input-type=module - "$expected_version" "$registry" <<'JS'
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
const root = path.resolve('node_modules/@ashtonian/quarry');
const pkg = JSON.parse(fs.readFileSync(path.join(root, 'package.json'), 'utf8'));
assert.equal(pkg.name, '@ashtonian/quarry');
assert.equal(pkg.version, process.argv[2]);
assert.equal(Object.keys(pkg.dependencies ?? {}).length, 0);
for (const entry of fs.readdirSync(root, { recursive: true })) {
  assert.ok(!entry.endsWith('.test.ts') && !entry.endsWith('.testing.ts'), `test source in package: ${entry}`);
}
for (const entry of fs.readdirSync(path.join(root, 'dist'), { recursive: true })) {
  if (!entry.endsWith('.map')) continue;
  const mapPath = path.join(root, 'dist', entry);
  const map = JSON.parse(fs.readFileSync(mapPath, 'utf8'));
  for (let i = 0; i < map.sources.length; i++) {
    if (map.sourcesContent?.[i] != null) continue;
    const source = path.resolve(path.dirname(mapPath), map.sourceRoot ?? '', map.sources[i]);
    assert.ok(source.startsWith(root + path.sep) && fs.existsSync(source), `missing packaged source in ${entry}`);
  }
}
console.log(`SDK ${pkg.version}: native and TypeScript 6 consumers, runtime subpaths and sourcemaps passed (${process.argv[3] === 'true' ? 'public registry' : 'tarball'}).`);
JS
