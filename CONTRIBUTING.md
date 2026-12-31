# Contributing

[Modules](README.md) · [Maintaining: CI, dependency updates and releases](MAINTAINING.md) · [Reporting a vulnerability](SECURITY.md)

## Development

The repository's `go.work` ties the published modules together, so a change to one is tested against the others' working trees.

| Command | What it runs |
|---|---|
| `make test-native-unit` / `make test-native-integration` / `make native-release-check` | Process/state/1Password tagged race tests and fresh candidate-archive consumers |
| `make test` | Every published module's tests, race detector on, in every package; both httpx build tags. The unit targets replay unchanged packages' passing results ([test cache](#test-cache)); the rest pass `-count=1` |
| `make test-httpx-unit` / `make test-httpx-integration` | httpx unit or real HTTP integration lane |
| `make lint` / `make lint-cookbook` | actionlint over every workflow (`make lint-workflows` alone), gofmt over every tracked Go file, then `go vet`, [`go fix -diff`](#gofmt-and-go-fix), staticcheck and golangci-lint ([new issues only](#lint-baseline)) over the published modules, tagged ones in one pass with both tags, and `go vet` of `process`, `state` and `onepassword` for Windows, which no CI runner builds / `go vet`, `go fix -diff`, staticcheck and golangci-lint ([every issue](#lint-baseline)) over the cookbook |
| `make fix` | Applies what `make lint`'s gofmt and `go fix -diff` report |
| `make release-check` | Every module as a consumer gets it, without the race detector: config and Kong provider standalone builds plus the module archive checks in this table. `RELEASE_CHECKS='httpx-release-check'` runs a subset |
| `make gowalker-release-check` | Gowalker archive downloaded into a fresh consumer, its tests, the README quick start and complete usage examples |
| `make msgpackjson-release-check` | msgpackjson's archive downloaded into a fresh consumer, its tests (the allocation test runs only here, since the race detector changes the count) and the README quick start |
| `make httpx-release-check` | Six module ZIPs downloaded by fresh consumers, both tagged lanes, the Gin and tracing examples' tests and benchmark smoke tests |
| `make docs-check` | Root links and page reachability, then every module's Markdown held to its code: the Go identifiers its code spans name, its relative links and their anchors, its code-map entries, and its Go blocks ([doccheck](https://github.com/ashtonian/ci/tree/main/doccheck), at the release `DOCCHECK` pins, with the allow list `.doccheck.json`) |
| `make release-config-check` | The release-please configuration against what a release needs of it: the tags, any linked group, every version a release moves, and one release PR for all of it ([Release configuration](MAINTAINING.md#release-configuration)) |
| `make release-tools` | Installs go-ci-actions at the commit `release-please.yml` pins, once per commit, and prints the install's directory; the release targets and `make test-ci` run from it ([local tools](https://github.com/ashtonian/go-ci-actions/blob/main/docs/local-tools.md)) |
| `make test-ci` | The CI configuration's self-tests (`tools/test_ci_*.py`): the change scope, the workflows' gates and the release tooling. CI's change-scope job runs them before anything else |
| `make release-pr-check` | The open release PR's merge into main, as `origin` has both now: release-please's build on main's head, its commits made by GitHub for release-please's account, releasing something, and holding the `go.work.sum` lines its release requires. It changes nothing: `make release-merge` runs the same check ([Merging a release](MAINTAINING.md#merging-a-release)); it reads GitHub's API with `GITHUB_TOKEN`, else `gh auth token`'s |
| `make release-merge` | Merges the open release PR: `make release-pr-check`'s check, then a signed merge commit of the head it passed onto the main it read, staged on `release-merge/<number>`, where `ci.yml` runs on it, and once that run passes pushed to main; each push atomic under a lease on each branch ([Merging a release](MAINTAINING.md#merging-a-release)) |
| `make cookbook-check` | The [config cookbook](config/examples/cookbook), a module of runnable recipes |
| `make cookbook-integration` | The cookbook's tests that run against servers: the database recipes on SQLite and PostgreSQL, the Vault recipe on Vault, the AWS recipe on moto (`make cookbook-services-up` starts them; see the [cookbook's README](config/examples/cookbook/README.md#build-and-test)) |
| `make vulncheck` | [govulncheck](https://go.dev/doc/security/vuln/) over every published module, in the workspace, and over each example kept out of it (the cookbook and httpx's Gin and tracing examples) on its own `go.mod`, against the vulnerability database as it stands: it fails on a vulnerability the code calls, in a dependency or in the standard library of the Go that runs it (the nightly job sets up the latest stable release), not on one in a package the code never reaches. The nightly workflow runs it |
| `make egress-registry-check` | The snapshots of IANA's special-purpose address registries that httpx's egress policy follows (`httpx/transport/testdata`), against what IANA publishes now. The nightly workflow runs it. `make egress-registry-update` writes what IANA publishes over them |
| `make ci` | `test-ci`, `lint`, `lint-cookbook`, `test`, `release-check`, `cookbook-check`, `release-config-check`, `docs-check` and `vulncheck`: everything above except `fix`, `cookbook-integration`, `release-tools`, `release-pr-check`, `release-merge` and the two `egress-registry` goals |

| Make variable | Default | Description |
|---|---|---|
| `PACKAGES` | `all` | The packages the `test-*` and `lint` targets cover: `all`, or space-separated import paths, as CI passes the packages a change reaches. `make test-httpx-unit PACKAGES='github.com/ashtonian/pkg/httpx github.com/ashtonian/pkg/httpx/oauth2'` tests those two packages; each target takes its own modules' paths, and one with none runs nothing |
| `RELEASE_CHECKS` | every module's release check | The checks `make release-check` runs |
| `LINT_TOOLCHAIN` | `$(CURDIR)/tools/lint-toolchain` | Path to the launcher that verifies the pinned release and composes the lint configuration |
| `LINT_ALL` | empty | Empty: golangci-lint in `make lint` reports only the issues on lines changed since the merge base with `origin/main`. `1`: every issue. The cookbook, kept out of the workspace, is held to every issue either way |
| `DOCCHECK` | `github.com/ashtonian/ci/doccheck@v0.2.0` | The [doccheck](https://github.com/ashtonian/ci/tree/main/doccheck) release `make docs-check` runs, as `module@version` |
| `MODARCHIVE` | `github.com/ashtonian/ci/modarchive@v0.2.1` | The [modarchive](https://github.com/ashtonian/ci/tree/main/modarchive) release the module archive checks run, as `module@version`; make exports it to their scripts, which refuse to run without it |
| `RELEASE_MERGE_DRY_RUN` | empty | Empty: `make release-merge` stages the merge of the release PR its check passes and lands it once CI passes on it. `1`: it prints the `git commit-tree` and `git push` commands instead, and what CI shows on a merge already staged |
| `UNIT_TEST_COUNT` | empty | `go test`'s count flag for the unit targets: `test-native-unit`, `test-gowalker`, `test-msgpackjson`, `test-config` and `test-httpx-unit`. Empty: a package replays its last passing result, shown `(cached)`, while its test binary and what its tests read are unchanged ([test cache](#test-cache)). `-count=1` reruns every test, as the nightly run does. Every other target passes `-count=1` itself |

Workspace development requires Go 1.27. The release targets and `make test-ci` need
Node.js 24 or later with npm, `curl` and `git`; `make release-pr-check` and `make release-merge`
also need the GitHub CLI signed in (`gh auth login`) or a `GITHUB_TOKEN`.

Run `make ci` from the repository root before opening a pull request.

## Tests

Most tests carry a build tag: those of the httpx family and of process, state and onepassword
need `-tags=unit` or `-tags=integration`, so a plain `go test ./...` runs none of them; use the
make targets. Examples (`example_test.go`, `example_*_test.go`) carry no tag, so they run in
every lane and pkg.go.dev shows them; one that needs a platform takes a platform constraint
(`//go:build linux || darwin`) in its own file. httpx's Gin and tracing examples, its comparison benchmarks and the config cookbook
are development modules outside the workspace; their own checks test them against candidate
releases without local replacements.

### Test cache

`go test` replays a package's last passing result, shown `(cached)`, when its test binary
and its tests' inputs are unchanged. The binary's key covers the package, every package it
links across the workspace, the build flags and tags (`-race` included) and the toolchain.
The inputs are what the test process itself read: the environment variables it looked up,
and the files and directories it opened or stat'ed inside its module, keyed by path, size and
modification time (a directory by every entry's name and stat). Nothing else is seen: not
files outside the module, not what a subprocess such as `go list` or `git` reads, not the
network, a database or the clock.

The unit targets take `UNIT_TEST_COUNT` and replay; every other `go test` passes `-count=1`:
the integration targets (processes and servers),
the release checks and module ZIP consumers (archives and the dependency versions their
go.mod requires), and the cookbook, example and tooling checks. `tools/test_ci_test_cache.py`
fails the change-scope job when a `go test` in the Makefile passes neither, when a release
check or a workflow step's `go test` omits `-count=1`, and when the nightly run would not
rerun the unit targets.

A unit test therefore depends only on what it reads itself, inside its module. A test that
needs more reads those inputs in-process or moves to an integration target.

Across checkouts the key matches because setup (go-ci-actions `test-input-mtimes: content`)
gives every tracked file an mtime derived from its bytes and every directory holding one a
fixed mtime. Without it, each checkout stamps files with the checkout time, and a test that
reads a file misses; it never replays a stale result. The self-hosted runners keep results in
the shared remote build cache, where a pull request reads `main`'s results and writes its own;
the macOS job keeps them in the GitHub cache. A local working tree replays from the local
`GOCACHE`.

| Symptom | Cause | Fix |
|---|---|---|
| A `(cached)` pass you suspect is stale | The test reads something the key does not cover | Rerun: `make <target> UNIT_TEST_COUNT=-count=1`. If it now fails, move what the test reads inside its module and the test process, or the test to an integration target |
| A package reruns on every run | Its tests read a file written during the job, or one newer than two seconds (untracked files keep their times), or an environment variable that differs per run. `t.TempDir` reads `GOTMPDIR`, so a wrapper that sets a fresh `GOTMPDIR` per run defeats replay for every test that uses it | Read the fixture from the tracked tree; leave `GOTMPDIR` unset or fixed; `GODEBUG=gocachetest=1 go test …` prints why each result missed |
| `go clean -testcache` in a job did not rerun a package | `go clean -testcache` expires results older than its stamp by the time the cache reports for each; the remote cache reports when it copied the result into the job | Pass `UNIT_TEST_COUNT=-count=1` |

## Modules

A module that requires another module of this repository requires a released version of it.
When it needs an unreleased change, release the dependency first, then raise the requirement:
the release checks build each module against the released versions it requires, so a change
that uses a sibling's unreleased API passes in the workspace and fails there.

Public modules contain source, tests, licenses and user documentation; project plans, reviews
and audits stay outside the public repository.

## CI

CI runs what a change reaches, and runs only for the repository owner. The `full-ci` label on
a pull request runs everything; [Maintaining](MAINTAINING.md#ci) covers the scope, each job and
how to run CI on a branch it skipped.

## Lint

### Lint baseline

CI and `make lint` use the native lint release pinned by version and manifest SHA-256 in
`.lint-toolchain.lock.json`. The release includes stmtlint, ruleguard and the shared
configuration. Repository options live in `.lint-overlay.json`. Inspect the composed
policy with `tools/lint-toolchain effective-config`. CI's lint
job installs it with the `ashtonian/golangci-lint` action pinned to the same release's
tagged commit, so an upgrade changes the lock and the pin together;
`tools/test_ci_release_checks.py` fails while the pin names another release than the lock. Dependabot leaves that action alone: it
cannot read a `toolchain-v*` tag as a version and would pin the action's default branch.

HTTP log redaction walks every branch of an error tree and checks each node directly
for a URL. Config redaction checks a decoder’s immediate cause before including its
message. Each does so with a type assertion on the error, which the overlay exempts
from errorlint's check for wrapped errors.
Map key validation checks reflexivity to reject NaN and composite keys containing NaN.
The overlay exempts its self-comparisons from go-critic’s duplicate-operand and
duplicate-argument checks.
gowalker's tests declare malformed and repeated struct tags on purpose, each under a
`//lint:ignore SA5008` that staticcheck honours and golangci-lint's copy of it does not.
The overlay leaves that check in gowalker's tests to staticcheck.
httpx's typed helpers and `Delete` return a response whose body they have closed, which
`bodyclose` cannot see. The overlay exempts their calls in httpx's tests and examples.
The overlay enables go vet's `shadow` pass in golangci-lint: a name keeps one meaning
in its scope, so an inner `err :=` that hides an outer `err` is reported. Name the
inner value for its operation (`readErr`, `parseErr`) or assign to the outer one.

The lint target uses the same packages and build tags as vet and staticcheck. It reports
findings introduced since the merge base with `origin/main`. Run `make lint LINT_ALL=1`
to include existing findings. CI fetches full history for this comparison.

The cookbook, kept out of the workspace, has no baseline. `make lint-cookbook` runs
golangci-lint over every issue in it (`GOLANGCI_LINT_EVERY`). A change to `.lint-overlay.json`,
`.lint-toolchain.lock.json` or `tools/lint-toolchain` runs it, as it runs `make lint` over every
package. To reproduce or fix one of its findings, run the launcher from the cookbook's directory
outside the workspace:
`GOWORK=off GOTOOLCHAIN=go1.27.4 <repository>/tools/lint-toolchain run --new-from-merge-base= ./...`,
adding `--fix` to apply stmtlint's rewrites. Read each rewrite before keeping it: `--fix` names a
value it extracts after the call that made it (`getenv`, `uString`), so rename it to say what the
value is.

### gofmt and go fix

`make lint` fails on any tracked Go file `gofmt -l` lists, and on any rewrite `go fix -diff`
proposes for the packages and tags it vets. Unlike the baseline's linters, both judge all
code, not only changed lines. `make lint-cookbook` runs
`go fix -diff` over the cookbook too. Both tools
come from Go 1.27.4, the release staticcheck and golangci-lint run on, so a newer
toolchain's fixers reach the code only when the Makefile's `GOFIX` moves to it.

`GOFIX` turns off three fixers:

| Fixer | Why it is off |
|---|---|
| `embedlit` | It flattens composite literals of embedded structs; the tests of promoted fields spell the embedding out on purpose |
| `omitzero` | It deletes `omitempty` from struct-typed fields, where only `encoding/json` ignores it. config's JSON Schema reads it, and its tests declare it on struct fields to pin that |
| `stditerators` | It turns `Value.Field(i)` walks into `Value.Fields()`, which also builds each field's `StructField`: about ten times the cost of the walk it replaces |

Read a fixer's rewrite before keeping it: `make fix` applies them as `go fix` writes them.

| Failure | Cause | Fix |
|---|---|---|
| `gofmt: run make fix` and a list of files | Those files are not gofmt-formatted | `make fix`, or `gofmt -w` the files |
| `make lint` stops on gofmt's `<file>:<line>:<col>: expected …` | gofmt cannot parse a tracked Go file, including one no build tag compiles | Fix the syntax; a deliberately malformed fixture belongs in a file without the `.go` extension |
| `make lint` prints a diff and fails after `go vet` | A `go fix` fixer has a rewrite for that code | `make fix`, review the result, commit it |
| A fixer's rewrite is wrong for the code | The fixer does not know a constraint the code has | Restructure the code so it states the constraint (in place of a loop `slices.Contains` would replace, `slices.ContainsFunc` compares a `[]byte` without copying it), or turn the fixer off in `GOFIX` and add it to the table above |

## Versioning

Every module is tagged with its directory as the prefix, as Go expects for a module below a repository's root: `config/vX.Y.Z`, `config/kongprovider/vX.Y.Z`, `httpx/codec/msgpack/vX.Y.Z`. `release-please-config.json` lists every released module under `packages`, keyed by its directory. Versions follow [semantic versioning](https://semver.org); while a module is at `v0`, a minor version may change its API. Each module's `CHANGELOG.md` lists what changed.

`config/internal/deepcopy` is internal to config by path, but kongprovider, a module of its own, imports it from the config release it requires. Its exported API is therefore a contract between two modules: a change must stay source-compatible with the kongprovider of every config release still in use, or land with a kongprovider release that adopts it.

## Commits

[release-please](https://github.com/googleapis/release-please) releases each module from the
Conventional Commits that touch it: `feat` raises the minor version, `fix` the patch, and a
breaking change (`!` or a `BREAKING CHANGE:` paragraph) the minor version while the module is
at `v0`. `docs`, `test`, `build`, `chore` and `refactor` commits release nothing.
[Releases](MAINTAINING.md#releases) covers the rest.

Land a pull request as a signed merge commit with main as its first parent, titled as the conventional summary of the whole change: `gh pr merge N --merge --subject "<title> (#N)" --body ""`, which the repository's merge settings default to. Release notes come from main's first-parent history, so each pull request is one entry, its merge's subject. Put `!` in it when the change breaks anything.

The conventional commits on the branch decide what the merge releases: the highest type among them, `BREAKING CHANGE` notes, `Release-As` and closed issues, counted per module by the files each commit touched. Mark the breaking branch commit itself (`feat(httpx)!: …` or a `BREAKING CHANGE:` footer). A pull request that breaks one module and only adds a test to another releases the first and not the second.

release-please drops a commit its parser cannot read, and with it the commit's type, notes and closed issues, and nothing fails. A `Release-As` footer it cannot read fails the release run instead. So every commit a pull request brings follows three rules:

- The subject is a conventional header (`type: description`, with an optional `(scope)` and `!`), and no body line starts with a word running straight into `(` with a second `(` or a line break before its `)`, such as `parse_decimal(CAST('10.50' AS BLOB))`: it reads as a footer and can fail the parser.
- A commit carries at most one `BREAKING CHANGE` footer or paragraph, since release-please keeps only the last. State every break in one.
- A `Release-As` footer holds a SemVer version and nothing else, as `Release-As: 1.2.3` or `Release-As: 1.2.3-rc.1`.

The `release notes` workflow checks them on every pull request, and again when its description changes, naming each commit whose type, notes or references would be lost, or whose `Release-As` footer release-please refuses. A `BEGIN_COMMIT_OVERRIDE … END_COMMIT_OVERRIDE` block in the description replaces each of the pull request's commits, follows the same rules, and is the fix once the commits cannot be reworded. Run the check before pushing:

```bash
node "$(make -s release-tools)/release-please/check-commits.mjs" --base origin/main
```

## Documentation checks

Every module README is a front page with the same shape: what the module is for, how to
install it, a quick start that compiles and prints what its text block shows, then a map to
the rest. For httpx, config and gowalker that map is a table of packages and guides; for the
small modules and the add-ons it is a usage tour with a short snippet per feature.
Configuration, operations, security, dependencies, build and test and a code map close it.

A topic has one home. A guide explains it once, and READMEs and other guides link there
rather than restate it. A guide's title is its label in the README's guide table, and its
first line links back to the README and to that table. An example program kept as files
of the repository is documented on a page beside its code, as the cookbook's recipes and
the Kong provider's examples are.

These checks hold the documentation to the code:

- `make docs-check` follows relative inline links from the root README to every tracked
  Markdown page outside `.github`, including each module's changelog. It checks root
  links and heading anchors. Link a new page from the guide or index that leads to it.
- Inside modules, the same target resolves Go identifiers in code spans, relative links
  and anchors, and code-map entries.
- `make docs-check` also holds every Go block of every module's Markdown to the code, as
  `.doccheck.json` opts each module in. A block that opens on `package` is one of the
  module's Go files verbatim: the httpx and config quick starts are their
  `examples/quickstart/main.go`, and the Kong provider's programs its `examples/*/main.go`.
  Any other block is a run of whole lines of one of the module's Go files at one
  indentation: snippets quote an example in a package's `example_test.go`,
  whose `// Output:` the tests check and pkg.go.dev shows, and a type declaration quotes the
  package source. A block below an `<!-- excerpt: <file> -->` comment quotes that file,
  relative to the Markdown file, as the config guides quote the cookbook. Edit the example,
  then copy its lines into the Markdown.
- The release checks run programs from the candidate archive: the first Go block of the
  process, state, onepassword and msgpackjson READMEs against its text block, gowalker's quick start and
  usage programs, the httpx quick starts with real HTTP, and the Gin client against its
  server. The native, msgpackjson and gowalker programs are no file of their module, so `.doccheck.json`
  names them, with that reason, and `make docs-check` leaves them to the release checks.

Keep the user guides about present behaviour; contributor and release material
belongs here or in [MAINTAINING.md](MAINTAINING.md).

## Private references

This repository is public. Docs, comments, tests, fixtures and tooling
describe code outside it generically ("a downstream consumer", "any service
built on httpx") and cite only this repository's files; an "Imported by" line
lists this repository's packages. CI's change-scope job runs
go-ci-actions' [`private-references`](https://github.com/ashtonian/go-ci-actions/blob/main/docs/private-references.md),
which fails on any tracked text line or path matching a pattern in the `PRIVATE_REFERENCE_PATTERNS` Actions secret: one POSIX
extended regular expression per line, matched case-insensitively, `#` lines
ignored. The patterns stay in the secret because they name what they guard,
and the check reports only `path:line`, or `tracked path #N` for a path. Without the secret the check fails.
Run it locally with a file of the same patterns:

```bash
python3 "$(make -s release-tools)/lib/private_references.py" ~/path/to/private-patterns
```

To change the patterns, replace the secret
(`gh secret set PRIVATE_REFERENCE_PATTERNS -R ashtonian/pkg < patterns`).
