# tools/apicompat

`apicompat` compares the exported API of one Go module in two checkouts
and prints what changed as JSON, each change classed compatible or
incompatible by [`golang.org/x/exp/apidiff`](https://pkg.go.dev/golang.org/x/exp/apidiff).
The release-notes workflow's `api` job runs it, through
[`tools/release-please/check-stability.mjs`](../release-please/README.md),
to hold each released module's API to its latest release.

It exists because `apidiff -m` loads `<module>/...`, which in a workspace
also matches the packages of every nested module (`quarry/...` would hold
`quarry/quarrysql`'s), and in module mode those of any required module
below the path. `apicompat` loads the module's directory instead, keeps
the packages of that module alone, and decides per checkout whether to load
through its workspace.

It is a development tool: a module of its own, outside the workspace, never
published.

## Usage

```sh
cd tools/apicompat
GOWORK=off go build -o /tmp/apicompat .
/tmp/apicompat -old ../../.worktrees/release/httpx -new ../../httpx
```

Each directory is the module's root, the directory holding its `go.mod`,
in a checkout of the repository.

## Configuration

| Flag | Type | Default | Description |
|---|---|---|---|
| `-old` | path | — (required) | The module's directory in the earlier checkout, such as a worktree at its release tag |
| `-new` | path | — (required) | The module's directory in the later checkout |
| `-timeout` | duration | `10m` | How long loading both sides may take, module downloads included; the go command is stopped at the deadline |

The tool ignores `GOWORK` in its environment: a workspace the caller names
would serve one checkout's modules to both sides. For each side it asks
`go env GOWORK` in the module's directory and loads through that go.work
when its `use` list names the directory, and with `GOWORK=off` otherwise.
Every other variable (`GOFLAGS`, `GOPROXY`, `GOTOOLCHAIN`, `CGO_ENABLED`)
reaches the go command unchanged.

## Behaviour

- **Packages compared.** Those the directory pattern `./...` lists in the
  module's directory whose module is the one its `go.mod` names: a nested
  module's packages are its own API. Test packages are not loaded.
- **Internal packages** are left out: a package with an `internal` element
  in its import path is importable only from the tree above it, across
  module boundaries too, so a module whose own path has one
  (`quarry/internal/pgxconn`) compares no packages.
- **A package that does not type-check** fails the comparison; apidiff
  cannot read an API it cannot type.
- **Changes** are apidiff's messages, as `apidiff -m` prints them: a package
  of the module by its path relative to the module
  (`./filter.Document.Root: removed`, `B: removed` for the root package), a
  package added or removed by its import path (`package
  example.com/m/x: removed`).

## Output

On standard output, one JSON object:

| Field | Content |
|---|---|
| `old`, `new` | Each side as loaded: `module` (its go.mod's path), `dir` (absolute, symlinks resolved), `workspace` (the go.work it loaded through, `""` for `GOWORK=off`) and `packages` (the import paths compared, sorted) |
| `incompatible` | apidiff's incompatible changes, an empty list for none |
| `compatible` | apidiff's compatible changes, an empty list for none |

Exit status: 0 when every change is compatible, 1 when one is not (the
report is printed either way), 2 when it could not compare. On 2 it prints
`apicompat: <error>` to standard error and nothing to standard output.

## API / Interfaces

A command-line interface only; the package is `main`. The JSON object above
is the interface `tools/release-please/stability.mjs` reads.

## Build / Run / Test

From the repository root, `make tool-check` runs, with `GOWORK=off`,
`go mod tidy -diff`, `go vet`, `go fix -diff`, the race-enabled tests and
staticcheck. From this directory:

```sh
GOWORK=off go test -race ./...
```

The tests are untagged. They write fixture checkouts under `t.TempDir()`, a
workspace with a nested module and an internal package among them, and run
the go command on them; the fixtures need no downloads.

## Operations

A one-shot command: no service, health endpoint or metrics. SIGINT and
SIGTERM cancel its context, which stops the go command it is running.
Memory is that of type-checking both sides' packages from source, the same
order as `go vet` on the module.

| Error | Cause | Fix |
|---|---|---|
| `loading the module in <dir>: … go.mod: no such file or directory` | The directory is not a module root | Pass the directory that holds the module's `go.mod` |
| `loading <module> in <dir>: <package>: …` | A package of that side does not type-check, or a dependency could not be downloaded | Build the side with `go build ./...` in its directory; check `GOPROXY` and network access for a download |
| `go env GOWORK: …` | The go command is not on `PATH`, or refuses the checkout's go.work | Check `go version`; run `go env GOWORK` in the directory |
| `reading the workspace: …` | The go.work the go command names cannot be read or parsed | Fix the go.work, or remove it |
| `context deadline exceeded` | Loading took longer than `-timeout`, usually module downloads | Raise `-timeout`, or warm the module cache |

## Security

The tool reads the two module directories and their checkouts' go.work
files, and runs the go command there, which may download the modules their
go.mod files require through `GOPROXY`, verified against `GOSUMDB` as any
build is. It writes nothing but its report; the go command may add sums to
a checkout's `go.work.sum` or `go.sum`, which is why its caller passes
scratch worktrees.

## External Dependencies

- `golang.org/x/exp/apidiff`: the compatibility rules. `golang.org/x/exp`
  has no tagged releases, so `go.mod` pins a pseudo-version; Dependabot
  moves it with the module's other requirements.
- `golang.org/x/tools/go/packages`: loading and type-checking each side.
- `golang.org/x/mod/modfile`: the module path and the go.work `use` list.
- The go command on `PATH`.

## Code Map

| File | Responsibility |
|---|---|
| `main.go` | Flags, signals and the deadline, the report on standard output, exit status |
| `compare.go` | Loading each side by its directory and workspace, the module and internal filters, apidiff's comparison |
| `compare_test.go` | Fixture-checkout tests: nested modules and internal packages left out, a module its workspace omits, the caller's `GOWORK` ignored, type errors and a missing module |
