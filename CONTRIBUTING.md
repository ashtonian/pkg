# Contributing

[Module index](README.md) · [Gowalker guides](gowalker/docs/README.md) · [httpx guides](httpx/docs/README.md) · [Config documentation](config/docs/README.md) · [Cookbook](config/examples/cookbook/README.md)

## Development

The repository's `go.work` ties the published modules together, so a change to one is tested against the others' working trees.

| Command | What it runs |
|---|---|
| `make test-native-unit` / `make test-native-integration` / `make native-release-check` | Process/state/1Password tagged race tests and fresh candidate-archive consumers |
| `make test-jsonvalue` / `make jsonvalue-release-check` | JSON replacement race tests / fresh module-archive consumer and README example |
| `make test` | Every published module's tests, race detector on, in every package; both httpx build tags. The unit targets replay unchanged packages' passing results ([test cache](#test-cache)); the rest pass `-count=1` |
| `make test-httpx-unit` / `make test-httpx-integration` | httpx unit or real HTTP integration lane |
| `make test-quarry-unit` / `make test-quarry-race` / `make test-quarry-race-all` | Quarry unit tests without the race detector / under it, only the tests that run quarry code on several goroutines (files tagged `concurrency`) / every unit test under it |
| `make test-quarry-integration` | Quarry integration race tests; SQLite always runs, PostgreSQL/PostGIS through explicit DSNs |
| `make test-quarry-cockroach` | The CockroachDB provider's integration race tests, its corpus and workload among them, on the server `QUARRY_COCKROACH_DSN` names (`make quarry-cockroach-up` starts one) |
| `make test-quarry-cross-server` | The pgx providers' tests that need both servers, each provider's `New` refusing the other's, on `QUARRY_POSTGRES_DSN` and `QUARRY_COCKROACH_DSN` |
| `make test-quarry-sdk` | The repository's pnpm contract, then TypeScript checks, lint, shared corpora and production build |
| `make quarry-release-check` | Fresh module-archive consumer of quarry and its providers against quarry/client archived beside them at their shared version: tagged tests, README program and dependency audit |
| `make test-quarry-client` / `make quarry-client-release-check` | quarry/client and quarry/client/quarryclient race tests against quarry's recorded wire and corpora / fresh module-archive consumer whose module graph holds the client alone, standard-library imports and no `net/http`, and the README program |
| `make quarryclient-release-check` | Fresh module-archive consumer of quarry/client/quarryclient against quarry/client archived beside it at their shared version, and the released httpx it requires: tests, no module beyond those and httpx's dependencies linked, no quarry server module in the graph, and the README program |
| `make quarry-sdk-release-check` | Packed SDK consumer, TypeScript declarations, runtime subpaths and sourcemaps |
| `make quarry-sdk-registry-check` | Registry readiness and retries: a version that appears late, never appears, or fails otherwise, through scripted pnpm and through the real pnpm against a loopback registry; integrity checks and the bounds' configuration |
| `make lint` / `make lint-cookbook` | actionlint over every workflow (`make lint-workflows` alone), gofmt over every tracked Go file, then `go vet`, [`go fix -diff`](#gofmt-and-go-fix), staticcheck and golangci-lint ([new issues only](#lint-baseline)) over the published modules, tagged ones in one pass with both tags / `go vet`, `go fix -diff`, staticcheck and golangci-lint ([every issue](#lint-baseline)) over the cookbook |
| `make fix` | Applies what `make lint`'s gofmt and `go fix -diff` report |
| `make release-check` | Every module as a consumer gets it, without the race detector: config and Kong provider standalone builds plus the module archive checks below. `RELEASE_CHECKS='quarry-release-check'` runs a subset |
| `make gowalker-release-check` | Gowalker archive downloaded into a fresh consumer, its tests, the README quick start and complete usage examples |
| `make httpx-release-check` | Five module ZIPs downloaded by fresh consumers, both tagged lanes, Gin integration and benchmark smoke tests |
| `make docs-check` | Every module's Markdown, in the workspace or kept out of it, held to its code: the Go identifiers its code spans name, its relative links and their anchors, its code-map entries; for a module that opts in, every Go file in a code map, every export named and every option in a table row ([doccheck](https://github.com/ashtonian/ci/tree/main/doccheck), at the release `DOCCHECK` pins, with the allow list `.doccheck.json`); and quarry's guide tables rendered from its code, its capability matrix included, against the code (`TestDocTables`, `TestCapabilityMatrix`) |
| `make release-please-check` | The release workflow's release-please runner: first-parent release notes and their release-please wiring, the [release-notes check](#releases) of a pull request's commits ([tools/release-please](tools/release-please/README.md)), and the repository's pnpm contract |
| `make release-pr-check` | The open release PR's merge into main, as `origin` has both now: release-please's build on main's head, its commits made by GitHub for release-please's account, releasing something, and holding the `go.work.sum` lines its release requires. It changes nothing: `make release-merge` runs the same check ([Releases](#releases)); it reads GitHub's API with `GITHUB_TOKEN`, else `gh auth token`'s |
| `make release-merge` | Merges the open release PR: `make release-pr-check`'s check, then a signed merge commit of the head it passed onto the main it read, pushed atomically under a lease on each, once GitHub shows the release PR at that head and no workflow run that rebuilds it is to come; it waits for GitHub to show the release PR merged, and lands the release itself should GitHub close the release PR unmerged or follow a rebuild that releases the same ([Releases](#releases)) |
| `make cookbook-check` | The [config cookbook](config/examples/cookbook), a module of runnable recipes |
| `make cookbook-integration` | The cookbook's database tests: the settings-store recipe on SQLite, and on PostgreSQL through `COOKBOOK_POSTGRES_DSN` (`make cookbook-postgres-up` starts a server; see the [cookbook's README](config/examples/cookbook/README.md#build-run-and-test)) |
| `make quarry-example-check` | Both Quarry examples, modules of their own, against the quarry working tree, on SQLite and on the servers `QUARRY_POSTGRES_DSN` and `QUARRY_COCKROACH_DSN` name (`make quarry-postgres-up` and `make quarry-cockroach-up` start them): `make quarry-server-example-check` and `make quarry-sqlc-example-check` |
| `make quarry-server-example-check` | The [Quarry server example](quarry/examples/server): its generated query catalogs regenerated and compared (`make quarry-catalog-check`), its OpenAPI client regenerated from its `openapi.json` and compared (`make quarry-openapi-client-check`), tidy, vet, `go fix -diff`, staticcheck, golangci-lint ([every issue](#lint-baseline)) and its tagged tests under race, the README's walkthrough among them, on SQLite, and on PostgreSQL and CockroachDB |
| `make quarry-sqlc-example-check` | The [Quarry sqlc example](quarry/examples/sqlc): tidy, vet, `go fix -diff`, staticcheck, golangci-lint ([every issue](#lint-baseline)) and its integration tests under race, quarry and sqlc in one transaction on SQLite and on PostgreSQL |
| `make quarry-sqlc-generate` | Regenerates the sqlc example's committed query code from its `sqlc.yaml` and SQL with the pinned sqlc (`SQLC`); sqlc's PostgreSQL parser is cgo, so it needs a C compiler |
| `make quarry-sqlc-generate-check` | Fails when the sqlc example's committed code differs from what the pinned sqlc generates (`sqlc diff`), as CI's `quarry-sqlc` job runs it; `make quarry-sqlc-generate` fixes it |
| `make vulncheck` | [govulncheck](https://go.dev/doc/security/vuln/) over every published module, in the workspace, and over each program kept out of it (the cookbook, the Quarry server, sqlc and Gin examples) on its own `go.mod`, against the vulnerability database as it stands: it fails on a vulnerability the code calls, in a dependency or in the standard library of the Go that runs it (the nightly job sets up the latest stable release), not on one in a package the code never reaches. The nightly workflow runs it |
| `make ci` | All of the above |

| Make variable | Default | Description |
|---|---|---|
| `PACKAGES` | `all` | The packages the `test-*` and `lint` targets cover: `all`, or space-separated import paths, as CI passes the packages a change reaches. `make test-quarry-unit PACKAGES='github.com/ashtonian/pkg/quarry github.com/ashtonian/pkg/quarry/filter'` tests those two packages; each target takes its own modules' paths, and one with none runs nothing |
| `RELEASE_CHECKS` | every module's release check | The checks `make release-check` runs |
| `LINT_TOOLCHAIN` | `$(CURDIR)/tools/lint-toolchain` | Path to the launcher that verifies the pinned release and composes the lint configuration |
| `LINT_ALL` | empty | Empty: golangci-lint in `make lint` reports only the issues on lines changed since the merge base with `origin/main`. `1`: every issue. The modules kept out of the workspace are held to every issue either way |
| `DOCCHECK` | `github.com/ashtonian/ci/doccheck@v0.1.0` | The [doccheck](https://github.com/ashtonian/ci/tree/main/doccheck) release `make docs-check` runs, as `module@version` |
| `MODARCHIVE` | `github.com/ashtonian/ci/modarchive@v0.1.0` | The [modarchive](https://github.com/ashtonian/ci/tree/main/modarchive) release the module archive checks run, as `module@version`; make exports it to their scripts, which refuse to run without it |
| `RELEASE_MERGE_DRY_RUN` | empty | Empty: `make release-merge` merges the release PR its check passes. `1`: it prints the `git commit-tree` and `git push` commands instead |
| `UNIT_TEST_COUNT` | empty | `go test`'s count flag for the unit targets: `test-native-unit`, `test-jsonvalue`, `test-gowalker`, `test-config`, `test-httpx-unit`, `test-quarry-unit`, `test-quarry-race` and `test-quarry-race-all`. Empty: a package replays its last passing result, shown `(cached)`, while its test binary and what its tests read are unchanged ([test cache](#test-cache)). `-count=1` reruns every test, as the nightly run does. Every other target passes `-count=1` itself |

GitHub Actions runs workflows here only for the repository owner. The repository's Actions policy "Owner-only workflow execution" (Settings, Actions, Policies; `gh api repos/ashtonian/pkg/actions/policies`) enforces it: its only allowed actor is the owner, and its allowed events are `push`, `pull_request`, `workflow_dispatch`, `schedule`, `release`, `workflow_call` and `workflow_run`. A run another actor starts ends in `startup_failure` with `Actor is not allowed to trigger Actions workflows`; a workflow on any other event ends in `startup_failure` with `Event '<event>' is not allowed to trigger Actions workflows`, so a workflow change that adds an event adds it to the policy first. Pull requests opened by a bot, such as Dependabot updates or a release PR opened without the `RELEASE_PLEASE_TOKEN` secret, therefore get no checks: run CI on the branch with `gh workflow run ci.yml -R ashtonian/pkg --ref <branch>`, and the pull request shows the results. [Dependency updates](#dependency-updates) gives the procedure for Dependabot's.

CI runs what a change reaches. Its change-scope job runs go-ci-actions `scope`, configured
in `ci.yml`. A pull request is measured from the base its merge commit merges into, and a
push to `main` from the newest `release-please` workflow run on `main` whose every job passed
([CI on main](#ci-on-main)), so a failed, cancelled or superseded run leaves no change
unvalidated. The scope lists the workspace's packages with
`go list -test` and selects:

- The packages a change reaches: each package holding a changed file (its directory, its
  `testdata` tree, or an embedded file), and every workspace package whose build or tests
  depend on one. A file a test reads from outside its package, such as a README program
  under `examples/`, is declared in the scope's `go-owners`, so a change to it reaches the
  package that reads it; `tools/test_ci_release_checks.py` fails when a test reads a tracked
  file outside its directory that `go-owners` does not name.
- The jobs whose packages or paths the change reaches: the Ubuntu suites and lint for any
  package, macOS for the platform modules, the PostgreSQL legs for quarry, and for the
  cookbook's settings-store recipe when the recipe, its database fixture or the cookbook's
  dependencies change or a change reaches the config package, the server example's job for
  any file of quarry's but its Go client's, Go 1.26 for httpx, the SDK job for the
  SDK, the corpora in `quarry/testdata` or its check scripts.
  Their test and lint targets cover only the reached packages (`PACKAGES`), and of those
  only the ones with a file under the target's build tags, as a `path/...` pattern does: go
  refuses a package named explicitly whose files the tags all exclude, such as
  `quarry/internal/dbtest` under `-tags=concurrency`.
- The release checks of the module trees the change touches (`tools/ci_release_checks.py`,
  below); the modules job runs only when one is selected.

`go-ignore` lists what no workspace Go code reads: `CONTRIBUTING.md`, the root `README.md`,
changelogs, the Markdown guides in `config/docs`, `gowalker/docs` and `httpx/docs` (quarry's
are read by quarry's tests, which render their tables from the code), the SDK, the release-please manifest and configuration, the release, SDK and
benchmark scripts, the local database script (`tools/db-up.sh`, which `tools/test_ci_db_up.py` checks), the lint toolchain's inputs, doccheck's allow list (`.doccheck.json`), the release-please runner, and the modules outside the workspace (the cookbook, the Gin example, httpx's
benchmarks and the Quarry examples), whose own checks read them.
Changes to the lint overlay, release pin or installer run lint over every package. A module manifest
(`go.mod`, `go.sum`), `go.work`, `go.work.sum` or any other file no package owns reaches
every package; workflows, the Makefile and the CI scripts run every job. So do explicit
workflow dispatch, the `full-ci` label on a pull request (it applies from the next push or
run), a delta the scope cannot compute, and a package `go list` cannot load. Renames
include both paths. When a job you expected is skipped, or ran unexpectedly, read the scope
step's log: each job's line names the file or package that selected it, and `reason` and
`go-reason` say what the change was measured from and why the Go scope widened.

Release checks run per module: each reads only its module's tree, its own script and the
archive tooling, so a change runs the checks of the modules it touches (the cookbook's with
either config module; a nested module such as `quarry/client` or `quarry/client/quarryclient` is its
own module, not part of its parent's archive or replacement), and shared build files, workflow, tooling, manifests and unknown
paths run all of them. The Quarry examples' checks are not among them: they run in the
`quarry-example` job, which needs database servers, whenever a file of quarry's changes, its Go
client's and the resource client's included, since the examples replace them with the working tree too. The documentation check reads every module, in the workspace or not, so a change to any of them runs it. The suites run once each:

- Ubuntu runs the reached packages' race tests (quarry's unit tests as below) on the newest
  Go 1.27 patch release; macOS runs only the modules with platform code (config, process,
  state, 1Password).
- Quarry's unit tests run without the race detector, then under it only the tests that run
  quarry code on several goroutines: files tagged `concurrency`. Quarry's one goroutine of
  its own is the catalog check's read, whose tests carry the tag; another test that starts
  a read waits for it as one caller does, so it can fail under race only for a race in the
  read, which the tagged tests exercise. Racing the rest would add minutes of instrumented
  compiling and matrix suites to every pull request. A unit test file that
  starts goroutines or calls `t.Parallel` carries the tag; `tools/test_ci_quarry_race.py`
  fails the change-scope job when one does not. The nightly run races every quarry test.
- Lint runs actionlint v1.7.12 over every workflow. A workflow that does not parse, or that
  reads a context, input or secret it does not have, fails on its pull request, including
  one that runs only on `main`, such as `release-please.yml`. `.github/actionlint.yaml`
  lists the self-hosted runner labels (`arc-pkg`): a job on a label neither listed there nor
  hosted by GitHub fails with `label "…" is unknown`, and a new self-hosted label goes in
  that file. Its shellcheck and pyflakes passes are off, so the result does
  not depend on what a host installed. Every workflow change runs the lint job, as
  `.github/**` is a shared input; `tools/test_ci_workflows.py` holds the pin and that
  wiring.
- `tools/test_ci_job_gates.py` evaluates every job's `if` as Actions does
  (`tools/ci_expressions.py`, following GitHub's expression reference). A job without a
  status function runs only once every job it needs, directly or through others, succeeded.
  The jobs that call one (`always()`, `cancelled()`, `failure()`, `success()`) are listed
  there with the upstream results they run after: `accepted` after jobs the scope skipped,
  `release-sums` after `release-please` whatever its result, `ci` after a failed
  `sdk-release`, `publish` on a dispatch, without the push's jobs, `unpublished` whatever
  else the run did once `sdk-release` refused a release, and `published` after everything,
  whatever happened. A step calls one in one form: `if: always()` on a step whose only
  command stops a database server its job started (`make quarry-postgres-down`,
  `make quarry-cockroach-down`), so no server outlives a failed job on the runner's docker;
  each such step is listed there by job and target. A status function anywhere else, in a
  workflow or a composite action, fails the test until it is listed with its cases.
- Lint vets every reached package and test on Go 1.27.0, the declared floor, so it is also
  the floor's build check; the cookbook lints there whenever its check runs or lint covers
  every package. Staticcheck and golangci-lint run on Go 1.27.4, the first 1.27 release whose export data
  keeps generic methods in declaration order; on earlier ones its facts about methods are
  misattributed (golang/go#82106). httpx runs its tests on Go 1.26, its floor.
- Quarry's SQLite integration runs beside PostgreSQL 17 and 18.
- The CockroachDB provider's integration tests, its corpus and workload among them, run in
  their own job (`quarry-cockroach`) under the race detector, on the single node
  `make quarry-cockroach-up` starts from the release the Makefile pins by digest, with
  `QUARRY_REQUIRE_COCKROACH=1`.
- The settings-store recipe's database tests run on SQLite and PostgreSQL 19, in their own
  job (`cookbook-postgres`), so the recipe's PostgreSQL behaviour runs on a real server
  without a service container in the modules job, which runs on every change.
- The Quarry examples' checks run in their own job (`quarry-example`), on PostgreSQL
  and CockroachDB servers the Makefile's up targets start, with `QUARRY_REQUIRE_PG=1` and
  `QUARRY_REQUIRE_COCKROACH=1`, so the server example's README walkthrough runs on all four
  providers and the sqlc example's tests on SQLite and PostgreSQL. With both servers up, the
  job also runs `make test-quarry-cross-server`, which the single-server jobs skip.
- The sqlc example's generated code is regenerated with the pinned sqlc and compared in its
  own job (`quarry-sqlc`), when its `sqlc.yaml`, SQL or generated code change.
- The SDK runs every check on its Node.js floor, then only its runtime tests and packed
  consumer on the newest LTS.
- Unit tests replay passing results across runs and runners: setup gives every tracked file
  an mtime derived from its content, so `go test`'s cache key matches between checkouts and
  the shared build cache answers. A change reruns the packages it reaches and their importers;
  the rest report `(cached)`. Tests that start processes, run the installed git or reach
  servers or databases pass `-count=1` ([test cache](#test-cache)).
- Release checks repeat the tests once, without the race detector, against each archive and
  the dependency versions its go.mod requires. Their fresh consumers build with `-trimpath`,
  which keeps the scratch module cache's random path out of build-cache keys, so the
  dependencies come from the shared build cache; the job logs a cache summary per go command.

A single merge onto `main` reuses its pull request's passing jobs (go-ci-actions
`acceptance`). The PR run records a receipt naming the run, the commit it checked out,
the workflow and a digest of the repository variables; a run dispatched on a bot's pull
request branch records one for the branch head. The push uses it only on its first
attempt, when the merge sits on `before`, the push's base has a green run, and the PR
run's latest attempt passed within seven days on GitHub's merge of the head into `before`
(a dispatched run: on the head itself) with the push's tree. It then skips each job its
own scope selects that GitHub's jobs API shows passed in that run and whose PR selection
covers the push's: `tools/ci_release_checks.py` writes what each job checks, the modules
job's release checks and the cookbook lint included, for the push and again from the
merge's first parent, as the PR measured it. The rest run. Anything else, including a
squash or rebase merge, a direct push, a rerun, a PR run on an older `main`, or missing
evidence, runs the push's scoped jobs. Benchmark artifacts come from pushes only: a push
records them, reused or not, when it reaches a quarry package with benchmarks or changes
`tools/bench-quarry.sh`, which runs them. The script finds those packages under the `unit`
tag (`tools/bench-quarry.sh --list`: today `quarry`, `quarry/core`, `quarry/filter`,
`quarry/internal/jsonkeys` and `quarry/quarryhttp`) and runs each one's benchmarks on its own, since `go test` profiles
a single package: the `quarry-benchmarks-<commit>` artifact holds, per package directory,
`benchmarks.txt` (`-count=3`, for `benchstat`), `cpu.pprof` and `allocs.pprof`. The
profiles carry their symbols, so `go tool pprof -top cpu.pprof` reads one without the test
binary. The scope's package list for the job is a literal like every job's;
`tools/test_ci_quarry_benchmarks.py` fails when it differs from the script's.
A newer run of the same PR cancels the older one. A run on `main` is never cancelled once
it has started: each push is measured from the last green run, so a cancelled one would hold
the next push's base back. A push's run still waiting behind another's is replaced by the
next push's run, which covers both. A dispatched run, and the run of a push that publishes a
Quarry release, which `publish` waits for, each have a concurrency group of their own and are
never replaced ([CI on main](#ci-on-main)).

One check runs apart from `ci.yml`: the `release notes` workflow ([Releases](#releases))
reads a pull request's commits and description rather than its tree. It runs on every pull
request and again on each edit of the description, which reruns nothing else; no push runs
it, so `ci.yml`'s scope never selects it and acceptance neither records nor requires it
(`tools/test_ci_release_notes.py` holds both).

The `nightly` workflow runs `ci.yml` on main's current commit once a day, and on
`gh workflow run nightly.yml -R ashtonian/pkg`: every suite and release check at full scope,
every quarry unit test under the race detector, every unit test rerun (`UNIT_TEST_COUNT=-count=1`)
rather than replayed from the [test cache](#test-cache), and the benchmarks. Its `govulncheck`
job runs `make vulncheck` every night whether main moved or not: the change scope does not gate
it, since a vulnerability is published against code that has not changed. A failure names the
advisory and the call path to it, and the fix is the module bump its "Fixed in" line gives; a
standard-library advisory clears once the Go release that fixes it is out. It is the test
cache's backstop: a result a replay hid fails there, and it records no results of its own for
pull requests to replay. A scheduled run selects nothing when the last
green scheduled run was on the same commit; a dispatched one always runs everything. Its failure is a regression that scoping or the targeted race run let through, or a
new toolchain release breaking a floating Go or Node.js version: reproduce it with the failing
step's make target (`make test-quarry-race-all` for a quarry race report) and fix it on a branch.
GitHub turns off a public repository's schedules after 60 days without activity; turn the
workflow back on from the Actions tab.

A module that requires another module of this repository requires a released version of it. When it needs an unreleased change, release the dependency first, then raise the requirement.

Workspace development requires Go 1.27. The TypeScript SDK's targets also need Node.js
22.13 or later (its `engines` floor, which CI runs exactly alongside the newest LTS) and pnpm 12; `make release-please-check` and `make release-pr-check` need both too. Every pnpm project here (`quarry/sdk/ts`,
`tools/release-please`) pins the same pnpm release in `packageManager`. Both targets start with
`tools/check-pnpm.mjs`, which refuses any other pnpm on `PATH` and names the command that installs the pinned one
(`npm install --global pnpm@X.Y.Z`). Raise the pin in every project together.
Gowalker is its own module at
`github.com/ashtonian/pkg/gowalker`, released with `gowalker/v…` tags. Public modules contain source, tests,
licenses and user documentation; project plans, reviews and audits stay outside
the public repository. Its archive check runs the README quick start and usage programs verbatim.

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
the integration targets (processes, servers, PostgreSQL), `test-quarry-client` (the
corpora in `quarry/testdata`, outside its modules),
the release checks and module ZIP consumers (archives and the dependency versions their
go.mod requires), and the cookbook, example and tooling checks. `tools/test_ci_test_cache.py`
fails the change-scope job when a `go test` in the Makefile passes neither, when a release
check or a workflow step's `go test` omits `-count=1`, and when the nightly run would not
rerun the unit targets.

A unit test therefore depends only on what it reads itself, inside its module. A test that
needs more reads those inputs in-process or moves to an integration target. Quarry's type-text
check is the example: it type-checks every package `go list ./...` finds, so it walks the
module's directories itself (`readModuleTree`), and a package added where no test imports it
reruns the check instead of replaying its last pass. `TestTransportFreePackages_ImportNoNetHTTP`
links every package it lists for `go list -deps`, so a change to what they import changes the
test binary.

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

### Dependency updates

Dependabot (`.github/dependabot.yml`) opens one grouped pull request a week per ecosystem,
for releases at least seven days old:

| Ecosystem | Directories | Commit prefix |
|---|---|---|
| Go modules | Every module in the repository, published or not: the modules `make docs-check` reads | `chore(deps)` |
| npm | The pnpm projects: the quarry TypeScript SDK and the release-please runner. A `package.json` range is raised, never widened | `chore(deps)`, or `chore(deps-dev)` for development dependencies |
| GitHub Actions | The workflows, and each composite action under `.github/actions`. The owner's own actions skip the cooldown | `ci` |

The configuration names every directory, and
`tools/test_ci_dependabot.py`, which the change-scope job runs, derives each list from the
tracked tree: it fails when a module, pnpm project or composite action is missing, or when a
listed directory holds none. A change that adds one adds its directory there.

A Dependabot pull request gets no checks of its own, and nothing runs its branch
automatically. That is deliberate: CI runs on self-hosted runners with the repository's
secrets, and a dependency update is code from outside the repository. For each one:

1. Review the diff: the requirement and lockfile or `go.sum` changes, and the linked
   release notes. A new dependency, or a module path that changed, needs more care than a
   version bump.
2. If the branch is behind `main`, comment `@dependabot rebase` on the pull request and wait
   for Dependabot's push.
3. Run CI on the branch: `gh workflow run ci.yml -R ashtonian/pkg --ref <head branch>` (the
   branch is `dependabot/…`). A dispatched run runs every job at full scope and reports on
   the head commit, so the pull request shows the checks.
4. Merge with a signed merge commit. The merge push reuses the dispatched run's passing jobs
   under the acceptance rules above, which for a dispatched run require the merge to have the
   head's tree: the branch already contained `main` (step 2). Otherwise the push runs its own
   scoped jobs. The merge subject decides the release as [Releases](#releases) describes:
   Dependabot's `chore(deps): …` releases nothing.

A new push to the branch, from a rebase or Dependabot's next update, needs a new run.

### Lint baseline

CI and `make lint` use the native lint release pinned by version and manifest SHA-256 in
`.lint-toolchain.lock.json`. The release includes stmtlint, ruleguard and the shared
configuration. Repository options live in `.lint-overlay.json`. Inspect the composed
policy with `tools/lint-toolchain effective-config`. CI's lint, modules and quarry-example
jobs install it with the `ashtonian/golangci-lint` action pinned to the same release's
tagged commit, so an upgrade changes the lock and the three pins together;
`tools/test_ci_release_checks.py` fails while the pins differ from one another or name
another release than the lock. Dependabot leaves that action alone: it
cannot read a `toolchain-v*` tag as a version and would pin the action's default branch.

The filter conformance package keeps its assignable `Now` clock and memoizes its two
100,000-operand test corpora. The overlay exempts those three declarations from
`gochecknoglobals`. HTTP log redaction walks every branch of an error tree and checks each node directly
for a URL. Config redaction checks a decoder’s immediate cause before including its
message. The overlay exempts those two type assertions from the wrapping check.
Map key validation checks reflexivity to reject NaN and composite keys containing NaN.
The overlay exempts its self-comparison from go-critic’s duplicate-operand check.

The lint target uses the same packages and build tags as vet and staticcheck. It reports
findings introduced since the merge base with `origin/main`. Run `make lint LINT_ALL=1`
to include existing findings. CI fetches full history for this comparison.

The modules kept out of the workspace have no baseline. `make lint-cookbook` and
`make quarry-example-check` (each example's build tags) run golangci-lint over every issue in
the cookbook and the Quarry server and sqlc examples (`GOLANGCI_LINT_EVERY`), so the jobs that
run them fetch no history. A change to `.lint-overlay.json`, `.lint-toolchain.lock.json` or
`tools/lint-toolchain` runs both, as it runs `make lint` over every package. To reproduce or fix one of their
findings, run the launcher from that module's directory outside the workspace:
`GOWORK=off GOTOOLCHAIN=go1.27.4 <repository>/tools/lint-toolchain run --new-from-merge-base= ./...`,
adding `--build-tags=unit,integration` for the server example, `--build-tags=integration` for the
sqlc example, and `--fix` to apply
stmtlint's rewrites. Read each rewrite before keeping it: `--fix` names a value it extracts
after the call that made it (`getenv`, `uString`), so rename it to say what the value is.

### gofmt and go fix

`make lint` fails on any tracked Go file `gofmt -l` lists, and on any rewrite `go fix -diff`
proposes for the packages and tags it vets. Unlike the baseline's linters, both judge all
code, not only changed lines. `make lint-cookbook` and `make quarry-example-check` run
`go fix -diff` over their modules too. Both tools
come from Go 1.27.4, the release staticcheck and golangci-lint run on, so a newer
toolchain's fixers reach the code only when the Makefile's `GOFIX` moves to it.

`GOFIX` turns off three fixers:

| Fixer | Why it is off |
|---|---|
| `embedlit` | It flattens composite literals of embedded structs; the tests of promoted fields spell the embedding out on purpose |
| `omitzero` | It deletes `omitempty` from struct-typed fields, where only `encoding/json` ignores it. config's JSON Schema and quarry's patch decoding read it, and their tests declare it on struct fields to pin that |
| `stditerators` | It turns `Value.Field(i)` walks into `Value.Fields()`, which also builds each field's `StructField`: about ten times the cost of the walk it replaces |

Read a fixer's rewrite before keeping it: `make fix` applies them as `go fix` writes them.

| Failure | Cause | Fix |
|---|---|---|
| `gofmt: run make fix` and a list of files | Those files are not gofmt-formatted | `make fix`, or `gofmt -w` the files |
| `make lint` stops on gofmt's `<file>:<line>:<col>: expected …` | gofmt cannot parse a tracked Go file, including one no build tag compiles | Fix the syntax; a deliberately malformed fixture belongs in a file without the `.go` extension |
| `make lint` prints a diff and fails after `go vet` | A `go fix` fixer has a rewrite for that code | `make fix`, review the result, commit it |
| A fixer's rewrite is wrong for the code | The fixer does not know a constraint the code has | Restructure the code so it states the constraint (in place of a loop `slices.Contains` would replace, `slices.ContainsFunc` compares a `[]byte` without copying it), or turn the fixer off in `GOFIX` and add it to the table above |

## Versioning

httpx tests require `-tags=unit` or `-tags=integration`; plain `go test ./...`
skips them. The Gin example and comparison benchmarks keep separate
development modules outside the default workspace. The archive check tests
them against candidate releases without local replacements.

Every module is tagged with its directory as the prefix, as Go expects for a module below a repository's root: `config/vX.Y.Z`, `config/kongprovider/vX.Y.Z`, `httpx/codec/msgpack/vX.Y.Z`. `release-please-config.json` lists every released module under `packages`, keyed by its directory. Versions follow [semantic versioning](https://semver.org); while a module is at `v0`, a minor version may change its API. Each module's `CHANGELOG.md` lists what changed.

## Releases

Releases are cut by [release-please](https://github.com/googleapis/release-please) from [Conventional Commits](https://www.conventionalcommits.org) (`feat(config): …`, `fix(kongprovider): …`). Each commit counts toward the modules whose files it touches. release-please keeps one combined release pull request covering the modules with unreleased changes; merging it tags those modules, writes their changelogs and publishes a GitHub release per module. (One pull request per module is not possible here: a module below another, `config/kongprovider` below `config`, would need a release branch nested under the other's.) `feat` raises the minor version and `fix` the patch; a breaking change (`feat(config)!: …`) raises the minor version while the module is at `v0`.

Land feature branches with main as the first parent of a signed merge commit and a conventional subject describing the change. The repository's merge settings default that subject to the pull request's title with its number (`feat(quarry)!: … (#381)`) and leave the message empty, so title the pull request as its conventional summary; `gh pr merge N --merge --subject "<title> (#N)" --body ""` writes the same. Its diff must contain the feature, rather than only a later main-to-feature synchronization. This preserves the module change and release classification when older feature commits precede the latest release boundary.

Release notes and versions come from main's first-parent history. The `release-please` workflow runs release-please through [`tools/release-please`](tools/release-please/README.md), whose `first-parent` plugin counts each pull request once, as its merge commit. The conventional commits on its branch hand that merge what they call for: the highest type (a `feat` merged as `fix(…)` still bumps the minor version), `BREAKING CHANGE` notes, `Release-As`, and closed issues. Each module counts only the branch commits that touched it, so a pull request that breaks one module and only adds a test to another releases the first and not the second: mark the breaking branch commit itself (`feat(httpx)!: …` or a `BREAKING CHANGE:` footer). The subject counts instead, as a floor, in every module the merge touched when no branch commit carries its type or `!`, and in one module when a branch commit touching it is older than its last release or not conventional. The merge subject is still the pull request's release-note entry, so make it the conventional summary of the whole change, with `!` when it breaks anything. The job warns when a branch commit raises a merge's type. Branch commits older than the last release, on a pull request merged after it, never reach release-please, so for such a pull request the merge subject alone decides its entry and bump. A merge whose message release-please cannot parse leaves its branch commits listed instead, so nothing is dropped. The stock `release-please-action` cannot load the plugin and refuses this repository's config. From a full clone, `pnpm -C tools/release-please install --frozen-lockfile`, then `GITHUB_TOKEN=… node tools/release-please/run.mjs --repo ashtonian/pkg --dry-run`, shows the release PR the current main would produce.

release-please drops a commit its parser cannot read, and with it the commit's type, `BREAKING CHANGE` notes and closed issues, and nothing fails. So every commit a pull request brings to main follows two rules:

- release-please must parse it. The subject is a conventional header (`type: description`, with an optional `(scope)` and `!`). A body line whose first word runs straight into `(`, with a second `(` or a line break before its `)`, reads as a footer token with a scope and fails the parser: `parse_decimal(CAST('10.50' AS BLOB)) was '10.5'` at the start of a line cost #287 its breaking note (#289). Since 17.12.0, release-please then indents each such line by a space and parses the message again, but it misses a line whose first word holds a thin, ideographic or other Unicode space the parser reads as part of a word, or that has a lone carriage return before the word or before its `)`, and then the whole message is lost. Write body text with plain spaces and line feeds.
- A commit, or each entry of a message that holds several, carries at most one `BREAKING CHANGE` (or `BREAKING-CHANGE`) footer or paragraph: release-please keeps only the last. State every break in one.

A pull request's `BEGIN_COMMIT_OVERRIDE … END_COMMIT_OVERRIDE` block, which release-please reads in place of each of its commits ([tools/release-please](tools/release-please/README.md)), follows the same rules, and one more: release-please starts a new entry only at a blank line followed by a header without `!` (`feat(…): `, `fix(…): `, or another of the standard types). A further `type(scope)!: ` header is read into the entry before it, which then loses its own breaking note or takes the next one's. Put each further breaking entry in its own `BEGIN_NESTED_COMMIT … END_NESTED_COMMIT` block, one entry per block.

The `release notes` workflow checks this on every pull request, and again when its description changes. It reads, with release-please's own parser, each commit the pull request brings and the override, and fails naming each commit or override entry whose type, notes or references release-please would lose. A merge carries no release note of its own, so merges are not read; nor are a commit and its revert on the same branch, which count for nothing. With an override, a commit's problems only warn: release-please reads the override in its place. Run the check before pushing: `pnpm -C tools/release-please install --frozen-lockfile`, then `node tools/release-please/check-commits.mjs --base origin/main`. On main, the release job warns naming each merge whose entry lacks what release-please could not read of one of its branch commits; before the release PR merges, give that pull request's description an override stating its whole change. Once the release is published, repair it by hand: add what release-please would have written (the entry under its type's section, the `BREAKING CHANGE` note, the references) to that version's section of the module's `CHANGELOG.md`, in a `docs` commit of a feature pull request, which releases nothing, never in a release commit, and edit the GitHub release's notes to match the section.

Merge a release PR with `make release-merge`, never by hand. The release PR
runs no CI (its author is release-please's token), so its check is the gate,
and `make release-merge` merges only the head that check passed. The check
fetches main and the release PR's branch,
`release-please--branches--main`, from `origin` as they are now, and fails
unless the branch is release-please's build on main's current head, changes a
version in `.release-please-manifest.json`, and holds in `go.work.sum` the
lines (below) that the released modules' `go.mod` files require. release-please
builds the branch on the target branch's head as one chain of commits, each
with the release PR's title as its message, up to 100 files a commit
(code-suggester's `getBranchHead` and `commitAndPush`, which release-please
vendors under `build/src/util/code-suggester`), so the chain's base is the
head of main it was built from. release-please passes no author, committer or
signature, so GitHub authors each of those commits as the token's account,
commits it itself as `web-flow` and signs it. The check reads each commit from
GitHub's API and requires the author to be the account the
`RELEASE_PLEASE_AUTHOR` repository variable names (`github-actions[bot]`, the
`GITHUB_TOKEN`'s, while it is unset), the committer `web-flow`, and a
signature GitHub verified; an answer it cannot read fails the check. GitHub
reports the author and committer accounts by the emails git recorded, so a
commit pushed from a clone under release-please's and GitHub's identities
reads as both: the evidence is the signature, which only a commit GitHub made
carries, and on a commit GitHub made as `web-flow` the author names the
account it made the commit for. The `release-pr` workflow runs the same check of
the build on the release PR it has just built (`--build-only`), so a build the
merge check would refuse fails that run. A release PR built from an earlier head fails,
`release PR built from <X>, main is at <Y>; wait for release-pr to rebuild it`:
the `release-pr` workflow rebuilds it only once the `release-please` run of
main's newest push has finished, CI included. A branch that is no such chain
(a merge of main into it, a commit pushed, amended or edited on GitHub by
hand, whatever its message or the identity it claims) fails as
`not release-please's build`.

On a current build the merge commit gets the
branch's tree, so that tree is what the check reads. `make release-merge` then
lists the open release PR through GitHub's API, refuses unless GitHub shows it
at the head the check read and it has the `autorelease: pending` label
release-please finds a merged release PR by to tag it, and merges that head
onto the main the check read, and nothing else. It makes the merge commit
itself, signed with your commit-signing key: `git commit-tree -S -p <main>
-p <head> -m "<title> (#<N>)" <head>^{tree}`, the title being the one
release-please gave the build. It refuses while a `release-pr` run, or a
`release-please` run of a push to main, has yet to complete, since that
`release-pr` run would rebuild the release PR as the merge lands. It then
pushes the merge in one atomic push that moves main to it and keeps the
release branch at the head, each under a lease on the commit the check read:
`git push --atomic --force-with-lease=refs/heads/main:<main>
--force-with-lease=refs/heads/release-please--branches--main:<head> origin
<merge>:refs/heads/main <head>:refs/heads/release-please--branches--main`.
GitHub refuses the whole push if main has moved since the check, or the
release branch had by the time the push read GitHub's refs, so a push to
main, or a rebuild of the release PR, in the seconds between merges nothing,
and the release is never merged with commits its notes do not name; run it
again once `release-pr` has rebuilt the release PR. A rebuild landing within
the push itself is not refused, since the push sends nothing for the branch;
the refusal while `release-pr` runs keeps its rebuilds out of that second or
two. GitHub marks the
release PR merged by the push, as that merge commit, a second or two after it
lands, then deletes the branch, as the repository deletes merged branches.
The push leaves the branch because GitHub takes in a push that merges a pull
request and deletes its branch in either order, and taking the deletion
first it closes the pull request unmerged for good (#588). `make
release-merge` waits for GitHub to show the release PR merged, up to two
minutes, and the `release-please` run the push starts waits for it too before
it creates releases, since release-please tags only a release PR GitHub shows
merged. Should GitHub still leave the release PR unmerged, closed (its branch
deleted by something else first) or following a rebuild that landed with the
push and holds the merge's tree, `make release-merge` lands the release on
the merge with nothing more in it, while main is still at the merge: a
second signed merge, onto the first, of a head main lacks with the first's
tree. For a closed release PR that head is a new release PR's, with the
closed one's title, description and labels, since GitHub reopens no pull
request whose head is in its base. Anything else it leaves for a person,
naming the merge. GitHub's own merge (`gh pr merge`, the web
interface) can do none of this: it takes a precondition on the release PR's
head alone, none on main, so it can merge the release PR onto a push that
landed after the check. Merging needs push access to main, a git identity
(`user.name`, `user.email`), a commit-signing key (`user.signingkey`, and
`gpg.format ssh` for an SSH key; GitHub shows the merge Verified once that key
is registered with your account as a signing key), and a `GITHUB_TOKEN`
(`gh auth token`'s through make) that can read Actions runs and, for a closed
release PR, open pull requests and label them. `RELEASE_MERGE_DRY_RUN=1`
prints the two commands instead, refusing as the merge does while a rebuild
is to come, and `make release-pr-check` runs the check alone. A release PR merged by hand behind a push to main is caught after
tagging by `release-sums` (below). The [release-please
README](tools/release-please/README.md#operations) lists what each of
`make release-merge`'s errors means and what to do.

The check leaves one gap: a commit made through GitHub's API or web
interface by the account `RELEASE_PLEASE_AUTHOR` names is committed and signed
by `web-flow` too, and passes. While the variable is unset that account is
`github-actions[bot]`, which no one signs in as, but every workflow job holding
`contents: write` can commit as it through the API: today the `release-please`
and `release-pr` jobs, and any job a workflow change adds, on runs only the
repository's owner starts. A `RELEASE_PLEASE_TOKEN` secret moves the gap to
whatever holds that token. Give release-please a GitHub App's token rather
than a user's: the App's account (`<app-slug>[bot]`) is no one's to sign in as
either, and GitHub signs the commits a bot makes through its API. A user's personal access
token leaves the gap open to that user. GitHub's commit signature
verification docs describe its signing of commits made in its web interface
and, under "Signature verification for bots", of API requests authenticated
as a GitHub App or bot; they say nothing of API commits made with a user's
token. Whatever the token, the `release-pr` run that first builds the release
PR with it checks that build (`--build-only`), so a token whose commits GitHub
does not commit as `web-flow` and verify fails that run. An
installation token lasts an hour, so a secret cannot hold one: the
`release-pr` and `release-please` jobs would mint it from the App's key
(`actions/create-github-app-token`) in place of the secret. Set
`RELEASE_PLEASE_AUTHOR` to the App's account in the same change.

If a changelog needs a follow-up edit, do not fast-forward
only that final commit onto main: release-please finds each module's boundary
by the files changed in its release commit. A final commit that changes only
one module can cause another module's old changes to appear unreleased.
The configured `last-release-sha` is the shared history floor after config
`v0.6.0` and gowalker `v0.2.0`; newer per-module releases still determine their
own boundaries. Leave this floor in place unless intentionally resetting the
release history.

When editing a release PR description, preserve the standalone `---` lines
around the component `<details>` blocks. Release-please parses those boundaries
to identify the versions to publish after merge.

New modules use `initial-version` in the release configuration to choose
an initial version; a `0.0.0` manifest entry is only a pre-release marker.
A README that pins its module's version for `go run` or `go install` wraps
each pinned block in `<!-- x-release-please-start-version -->` and
`<!-- x-release-please-end -->` and lists the README as a `generic` extra file
of its package, so each release moves the pin; `make release-please-check`
fails on a pin outside the markers.
A module that replaces in-repo modules with their working trees, such as
`quarry/examples/server` and `quarry/examples/sqlc`, builds against what those trees require, so `go mod
tidy` raises its requirement to theirs. Where a release moves the trees'
requirement (the provider modules' `quarry` line), the replacing module marks
its own requirement `// x-release-please-version` and is a `generic` extra file
of that package; `make release-please-check` simulates a release and fails on a
requirement left below what a replaced tree requires.
A release that raises a workspace module's requirement on a module it releases
(the provider modules' `quarry` line) also writes, in `go.work.sum`, the
checksum of that version's `go.mod`, which the go command checks in workspace
mode and would otherwise record in the first build after the release. The
release PR computes it from the `go.mod` it leaves, which its tag serves
([go.work.sum](tools/release-please/README.md#goworksum)). Merged behind a push
that changed a released module's `go.mod`, the tag serves another file, and
every workspace build fails with `verifying <module>@<version>/go.mod: checksum
mismatch`. The `release-please` workflow's `release-sums` job checks the
release commit after the `release-please` job, whatever that job's result: on
every push, each commit the push brought that changed a version in the
manifest to one no tag on its history already releases, and each commit
`release-please` tagged. On a mismatch it fails with
the lines to commit, keeps the tags, and the push's CI does not run.
Commit those lines to `go.work.sum` in a `chore` pull request.
Published modules contain no local replacements. Validate candidate archives
with `make httpx-release-check`, and verify public-proxy installation after
release. Release a dependency before raising another module's requirement.

Candidate archives include tracked files and nonignored new files, respecting Git ignore rules after SDK builds. Deleted files and symlinked subtrees stay out. Source exports outside Git retain directory-based archive support; unexpected Git failures fail the check. The archive builder includes each module's MIT license and excludes nested
modules from its parent ZIP. It rejects internal planning documents and
references in published archives; retain only public API documentation,
examples, tests and normal module files. References to HTTP standards remain
valid. Candidate checks use isolated checksums and never
write synthetic archive checksums into tracked `go.sum` files.

### CI on main

Every push to `main` runs one pipeline, the `release-please` workflow; `ci.yml` runs on
pull requests and dispatches itself. A release commit (the merge of release-please's
release pull request) raises the repository's requirements on its own modules to the
versions it releases, such as the provider modules' `quarry` line and
`quarry/examples/server`'s requirements, and every later commit keeps them. Those versions
exist only once the workflow's `release-please` job has tagged them, and even then the
module proxy may not serve them. A version requested before its tag existed stays not found
in proxy.golang.org and sum.golang.org until their negative cache expires, roughly half an
hour later. Any checkout of main or local check can make that request between the merge and
the tagging.

| Job | Needs | Does |
|---|---|---|
| `release-please` | nothing | Creates the releases every merged release PR describes, one run's job at a time |
| `release-sums` | `release-please`, whatever its result | Checks the `go.work.sum` of each release commit the push brought or release-please tagged ([Releases](#releases)) |
| `sdk-release` | `release-please` | Selects the Quarry release tagged at the push's commit, and the ones no run can publish, asking the Actions API about those its `release-please` job tagged for an earlier push ([Quarry SDK publication](#quarry-sdk-publication)) |
| `ci` | `release-please`, `release-sums`, `sdk-release`, whatever the last's result | Runs `ci.yml` on the push; after a failed `sdk-release`, as a push that publishes nothing |
| `publish` | `sdk-release`, `ci` | Publishes the selected Quarry release once `ci` has passed, one publication at a time, under the dist-tag it chooses ([Quarry SDK publication](#quarry-sdk-publication)) |
| `unpublished` | `sdk-release`, whatever else the run did | Fails the run, one error per Quarry release no run can publish |
| `published` | `release-sums`, `sdk-release`, `ci`, `publish`, whatever their results | Fails the run when a Quarry release is tagged at the push's commit, as the remote's tags are now, and neither this run's `publish` nor anything before it published it |

Once a push's `release-please` run has completed, whatever it concluded, the `release-pr`
workflow (`.github/workflows/release-pr.yml`, `on: workflow_run`) opens or rebuilds the
release PR on main's head ([tools/release-please](tools/release-please/README.md#operations)),
for a push by the repository's owner only (the Actions policy above must allow `workflow_run`, or every `release-pr` run ends in `startup_failure` and the release PR stays as it was last built). It follows the run's tagging, since release-please
opens no release PR while a merged one is untagged. Its runs wait one at a time
(`concurrency: release-please-pr`), a newer push's pending run replacing an older one's so the
last push writes the release PR last, and it is a workflow of its own so that a replaced run
never cancels the `release-please` run later pushes are measured from (below). `workflow_run`
names `release-please` by the workflow's `name:`, which `tools/test_ci_release_commit.py`
holds equal, and runs only the default branch's copy of `release-pr.yml`: a change to it takes
effect, and can be seen working, only once it is on main. Whenever it built a release PR, its
last step checks the build is release-please's (`check-release-sums.mjs --pull-request
--build-only`, with the job's token and `${{ vars.RELEASE_PLEASE_AUTHOR }}`) and fails the run
otherwise.

The `release-please` job runs one run's job at a time and never cancels one
(`concurrency: release-please-tags`, `cancel-in-progress: false`, `queue: max`). Up to 100
jobs wait for the group, and GitHub starts them first in, first out by when each started
waiting, an order it does not guarantee
([`jobs.<job_id>.concurrency`](https://docs.github.com/en/actions/reference/workflows-and-actions/workflow-syntax#jobsjob_idconcurrency));
the default, `queue: single`, cancels a waiting job when another arrives, and with it that
push's `ci` and publication. Nothing here needs the order: once a job ends, every release PR
merged before its push is tagged, by that run or another, so each push's `ci` starts after
the tags its commit can require, whatever the commit's subject, and a Quarry release a later
push's job tagged first is still its own push's run's to publish
([Quarry SDK publication](#quarry-sdk-publication)). Two jobs at once would both try to create the
same releases, and release-please fails the second (`DuplicateReleaseError`), skipping its
push's `ci`. actionlint does not know the `queue` key yet
([rhysd/actionlint#654](https://github.com/rhysd/actionlint/pull/654)):
`.github/actionlint.yaml` ignores that one message in `release-please.yml` alone.

Every `ci.yml` run sets `GOPRIVATE` to `github.com/ashtonian/pkg`, the path every module of
the repository is below. Its jobs therefore fetch the repository's own modules straight from
their tags on GitHub, with `git` over anonymous HTTPS (the runners' checkouts run the same
`git`). They skip the proxy and the checksum database for those modules (`GOPRIVATE`
implies `GONOPROXY` and `GONOSUMDB`). Every other module still goes through both. The go
command checks what it fetches against the `go.sum` and `go.work.sum` lines the repository
holds: for a release's `go.mod` files, the lines the release PR wrote and `release-sums`
verified. The checksum database first vouches for a release when a consumer outside the
repository fetches it, which the public-proxy check after a release ([Releases](#releases))
covers. The release checks set `GOPRIVATE` empty and serve the candidates they build from a
file proxy, so the setting changes nothing for them.

A push's `ci` run measures the push from the newest `release-please` run on `main` whose
whole conclusion is success: every job, `publish`, `unpublished` and `published` included.
A run any job of which failed or was cancelled is no base, so the next push checks its
changes again; acceptance reads its green base from the same runs (`history-workflow:
release-please.yml`) and its receipts from `ci.yml`'s pull request runs. A push's `ci`
waiting behind another's is replaced by the next push's, and its run shows cancelled, except
a push whose run publishes a Quarry release (`publishes: true`): its `ci` has a concurrency
group of its own, since `publish` waits for it. A replaced job leaves `cancelled()` false in
the rest of its run (probed 2026-11-28, runs 46199840458 and 46199840477 of this
repository), so a gate that calls `always()` or `!cancelled()`
runs after it unless the gate reads that job's result: `publish` requires `ci`'s and
`sdk-release`'s success, `unpublished` `sdk-release`'s, and `published` runs whatever they
did and reads `publish`'s result itself. `tools/test_ci_job_gates.py` holds what every job
does when any other job of the run ends cancelled. The nightly is measured from its own
scheduled runs.

`tools/test_ci_release_commit.py` holds the triggers, the call, the concurrency groups of
`release-please`, `ci` and `publish` and that a newer push replaces no other job, the actionlint ignore, the dist-tag `publish` passes,
the job and step names `tools/release-please/runs.mjs` reads, the `release-sums`,
`sdk-release` and `published` jobs, `release-pr.yml`'s trigger and job and its check of the build it made, the `GOPRIVATE` value and that no workflow or action
sets `GOPRIVATE`, `GONOPROXY`, `GONOSUMDB`, `GOSUMDB`, `GOPROXY`, `GOINSECURE` or `GOFLAGS`
besides, and that no workflow reads a commit's subject; `tools/test_ci_job_gates.py` holds
when each job runs, and what `ci` passes as `publishes`;
`tools/release-please/publication.test.mjs` and `runs.test.mjs` hold the Quarry release
selection and the `published` check.

- **The `release-please` run shows `ci` skipped**: the `release-please` or `release-sums`
  job failed. For `release-please`, fix the cause and rerun the run's failed jobs; `ci`
  follows. For `release-sums`, commit the `go.work.sum` lines its log names; the fix's own
  push runs CI. A failed `sdk-release` skips only `publish` and `unpublished`: `ci` runs as
  a push that publishes nothing, and rerunning the failed jobs selects the release again.
- **`Quarry release not published` from the `published` job**: a Quarry release is tagged at
  the push's commit and neither this run's `publish` nor a dispatch or earlier attempt
  published it. The error says what `publish` did. After a failed `ci` or `publish`, or a
  failed `sdk-release`, rerun the run's failed jobs. Otherwise, run the dispatch the error
  names: after a failed `release-sums` (a rerun fails it again, and the dispatch needs no
  Go), after a cancelled run, and when `publish` was skipped because another push's
  `release-please` job tagged the commit after this run's `sdk-release` read the tags. The
  check reads npm's version document; one the registry has not served yet fails it, and a
  rerun of the job passes once it does.
- **`ci` cancelled, with `Canceling since a higher priority waiting request for
  ci-push-refs/heads/main exists`**: a later push's `ci` replaced it while it waited; that
  push measures from the same base and checks its changes. Nothing to do.
- **A run's `release-please` job waits for a long time**: an earlier run's job holds
  `release-please-tags`. Check that job; its `timeout-minutes: 15` ends it, and the next
  waiting job starts.
- **A run cancelled before its `release-please` job ran** (by hand, or the 101st job waiting
  for the group): a later run tags its release, and that run's `sdk-release` finds no run on
  the commit that publishes a Quarry release tagged there, so its `unpublished` job names it
  ([Quarry SDK publication](#quarry-sdk-publication)). Rerun the cancelled run, or dispatch
  the tag as the error says.
- **A run cancelled after its `release-please` job tagged a Quarry release and before
  `publish`**: no later run tagged that release, so none asks about it, and the cancelled
  run's `published` job, which runs whatever the run did, fails naming it. Rerun the run,
  and its `sdk-release` selects the tag again and `publish` follows its `ci`, or dispatch
  the tag. A run cancelled after another run's `sdk-release` found it queued or in progress
  is the same case.
- **`unknown revision <dir>/vX.Y.Z` in a CI run**: git found no such tag. Check
  `git ls-remote --tags origin <dir>/vX.Y.Z`; if it is missing, the release is missing (see
  the `release-please` job's log).
- **`fatal: could not read Username for 'https://github.com'`**: anonymous `git` cannot
  fetch the repository, which happens only if it is no longer public. The direct fetch then
  needs git credentials for `https://github.com/ashtonian/pkg` in `ci.yml`'s jobs.

## Documentation checks

The httpx core and optional module quick starts are also checked against
compiled examples. The core quick start has real HTTP integration tests;
Gin tests build and run the client against the server. Keep the httpx README
focused on its quick start and guide links, with use cases and full options
in `httpx/docs/`.

The config and Kong provider quick starts match their compiled examples
verbatim. Cookbook excerpts are checked against their source files. Keep
examples and their documentation in sync, and run `make ci` from the
repository root before opening a pull request.

### Private references

This repository is public. Docs, comments, tests, fixtures and tooling
describe code outside it generically ("a downstream consumer", "any server
built on quarry") and cite only this repository's files; an "Imported by" line
lists this repository's packages. CI's change-scope job runs
`tools/private_references.py`, which fails on any tracked text line matching
a pattern in the `PRIVATE_REFERENCE_PATTERNS` Actions secret: one POSIX
extended regular expression per line, matched case-insensitively, `#` lines
ignored. The patterns stay in the secret because they name what they guard,
and the check reports only `path:line`. Without the secret the check fails.
Run it locally with a file of the same patterns:

```bash
python3 tools/private_references.py ~/path/to/private-patterns
```

To change the patterns, replace the secret
(`gh secret set PRIVATE_REFERENCE_PATTERNS -R ashtonian/pkg < patterns`).

## Quarry SQL matrix

Quarry requires Go 1.27 and publishes as `github.com/ashtonian/pkg/quarry`, with `quarry/v…` tags. CI runs unit tests (under the race detector nightly, and on pull requests only the tests tagged `concurrency`), SQLite integration beside PostgreSQL 17/18 with PostGIS 3.6 under the race detector, the CockroachDB provider's integration tests and corpus on a single CockroachDB node in a job of their own (`quarry-cockroach`), also under the race detector, and the TypeScript SDK's shared corpora. Every package builds with the race detector, modernc's SQLite included, though instrumenting it makes the SQLite-backed suites about five times slower: a package built without it leaves the linker uninstrumented copies of the generic code all packages share, `sync.Map`'s among them, and the detector then reports a correct publish through any `sync.Map` in the binary as a race ([golang/go#83598](https://github.com/golang/go/issues/83598)). The SDK release check installs its tarball in a fresh consumer and checks public declarations, runtime subpaths and self-contained JavaScript sourcemaps. The SDK package version follows the Quarry release component. CI stores the benchmark text, CPU profile and allocation profile of every quarry package with benchmarks, from main pushes that change the Go code they build and from the nightly run.

`eval "$(make -s quarry-postgres-up)"` starts PostGIS 3.6 on PostgreSQL 18 in Docker, the server CI provisions, and two PgBouncer servers in front of it, one in transaction and one in statement pool mode, as CI's `quarry-postgres` job runs them; it waits until each accepts connections, and exports `QUARRY_POSTGRES_DSN` and `QUARRY_POSTGIS_DSN` pointing at the server and `QUARRY_PGBOUNCER_TRANSACTION_DSN` and `QUARRY_PGBOUNCER_STATEMENT_DSN` at the PgBouncers. `make quarry-postgres-down` removes all three and their network. For an existing server, set the variables yourself; a PgBouncer must pool that same server and serve every database on it under its own name (a `*` entry in `[databases]`). Then run `make test-quarry-integration`. Each case gets a fresh schema, first on the search path of every connection it opens; a PgBouncer case gets a fresh database instead, since PgBouncer forwards `search_path` only where it tracks it (PostgreSQL 18 and later). A requested server that is unavailable fails; an unrequested PostgreSQL case skips, unless `QUARRY_REQUIRE_PG=1`, which CI's `quarry-postgres` job sets so that a missing variable fails the job rather than skipping its PostgreSQL coverage, and likewise a PgBouncer case unless `QUARRY_REQUIRE_PGBOUNCER=1`. The release check clears the DSN variables and both requirements. `make quarry-release-check` verifies a candidate archive independently of the workspace; publication additionally requires clean public-proxy installation of the immutable release.

| Variable | Default | Description |
|---|---|---|
| `QUARRY_POSTGRES_DSN` | unset | The PostgreSQL server the integration tests run against, in either form pgx reads: a URL (`postgres://quarry:quarry@127.0.0.1:55432/quarry?sslmode=disable`) or keyword/value pairs (`host=127.0.0.1 port=55432 user=quarry password=quarry dbname=quarry sslmode=disable`). Unset, its tests skip |
| `QUARRY_POSTGIS_DSN` | unset | The PostGIS server of the geo tests, in either form; the fixture enables the extension in its `public` schema |
| `QUARRY_REQUIRE_PG` | unset | `1` fails a test whose server's variable is unset instead of skipping it |
| `QUARRY_PGBOUNCER_TRANSACTION_DSN` | unset | A PgBouncer in `pool_mode = transaction` in front of `QUARRY_POSTGRES_DSN`'s server, in either form; the test replaces its database with the one it creates. Unset, its tests skip |
| `QUARRY_PGBOUNCER_STATEMENT_DSN` | unset | The same in `pool_mode = statement` |
| `QUARRY_REQUIRE_PGBOUNCER` | unset | `1` fails a PgBouncer test whose variable is unset instead of skipping it |
| `QUARRY_TEST_TIMEOUT` | `30s` | A Go duration bounding the fixture's statements, connecting included, and each `quarrypgx` PostgreSQL test; raise it on a contended host |
| `QUARRY_PG_IMAGE` | `postgis/postgis:18-3.6` | Make variable: the image `quarry-postgres-up` runs, as `linux/amd64`; postgis/postgis publishes no arm64 image, so arm64 hosts emulate it |
| `QUARRY_PG_NAME` | `quarry-postgres` | Make variable: the container's name, which `quarry-postgres-down` removes |
| `QUARRY_PG_PORT` | `55432` | Make variable: the server's port on 127.0.0.1 |
| `QUARRY_PG_READY_SECONDS` | `180` | Make variable: how many seconds from a container's start `quarry-postgres-up` waits for its server to accept connections, the PostgreSQL server's and each PgBouncer's. A server that stops before then, or is not ready by then, fails the target |
| `QUARRY_PGBOUNCER_IMAGE` | `edoburu/pgbouncer:v1.26.1-p0@sha256:488422e38cff912895d0d65d8963fcd306e6ac589a724398b6eb8e294e94d624` | Make variable: the PgBouncer image, pinned by digest to the one CI runs (PgBouncer 1.26.1); multi-arch |
| `QUARRY_PGBOUNCER_TRANSACTION_PORT` | `56432` | Make variable: the transaction-mode PgBouncer's port on 127.0.0.1; its container is `<QUARRY_PG_NAME>-pgbouncer-transaction` |
| `QUARRY_PGBOUNCER_STATEMENT_PORT` | `56433` | Make variable: the statement-mode PgBouncer's port on 127.0.0.1; its container is `<QUARRY_PG_NAME>-pgbouncer-statement` |

`quarry-postgres-up` runs [`tools/db-up.sh`](tools/db-up.sh), as `quarry-cockroach-up` and `cookbook-postgres-up` do, the last two without PgBouncer. It writes the exports alone to stdout and everything else to stderr. The PgBouncers reach the server over the docker network `<QUARRY_PG_NAME>-net`, as `DB_HOST=<QUARRY_PG_NAME>` with SCRAM authentication; a PgBouncer is ready once a query through it reaches the server. On a failure it prints the logs of the containers it created and removes them, so a rerun starts cleanly; it removes only a container it created.

- **`<name>: stopped while starting: exited (exit code N)`**, then the log: the server exited, and the log says why. Correct the cause and rerun.
- **`<name>: not ready after Ns`**, then the log: the server was still starting. An arm64 host emulates the image and starts it slower, more so under load: raise `QUARRY_PG_READY_SECONDS`.
- **`Conflict. The container name "/quarry-postgres" is already in use`**, then `<name>: docker run failed`: a server of that name is up, perhaps one other work shares, and the target leaves it running. Use it (with its exports), or choose another `QUARRY_PG_NAME` and `QUARRY_PG_PORT`; `make quarry-postgres-down` removes it. A server an earlier `quarry-postgres-up` started without PgBouncer is the same case: remove it and rerun for the PgBouncers.
- **`<name>-pgbouncer-<mode>: not ready after Ns`**, then its log: no query reached the server through it. `DNS lookup failed` in the log means the server container is not on `<QUARRY_PG_NAME>-net` (`docker network inspect <QUARRY_PG_NAME>-net`); `server login failed` means the server refused the user the target passes. Run `make quarry-postgres-down` and rerun.
- **`port is already allocated`**, then `<name>: docker run failed`: another process holds `QUARRY_PG_PORT`; choose another.

`eval "$(make -s quarry-cockroach-up)"` starts a single insecure CockroachDB node in Docker, the image and flags CI's `quarry-cockroach` job runs, waits until it serves SQL, creates the `quarry` database, and exports `QUARRY_COCKROACH_DSN` pointing at it; `make quarry-cockroach-down` removes it. Then run `make test-quarry-cockroach`, the CockroachDB provider's integration tests and the corpus on CockroachDB. Each case gets a fresh schema, as on PostgreSQL. An unrequested CockroachDB case skips, unless `QUARRY_REQUIRE_COCKROACH=1`, which the `quarry-cockroach` job sets. The container's memory is bounded, a quarter of it the node's cache and a quarter its SQL memory, so it fits a host whose Docker VM others share. The node starts with `COCKROACH_SKIP_ENABLING_DIAGNOSTIC_REPORTING=true`, so it sends no usage reports or update checks, and makes no cloud metadata requests (to `169.254.169.254`, `instance-data.ec2.internal` and `metadata.google.internal`) to fill them in; without it, a runner whose network blocks link-local metadata logs a dropped connection for each such request as the node starts. Its `diagnostics.reporting.enabled` setting reads `false`.

| Variable | Default | Description |
|---|---|---|
| `QUARRY_COCKROACH_DSN` | unset | The CockroachDB server of `quarrycrdb`'s integration tests, in either form pgx reads: a URL (`postgresql://root@127.0.0.1:56257/quarry?sslmode=disable`) or keyword/value pairs. Unset, its tests skip |
| `QUARRY_REQUIRE_COCKROACH` | unset | `1` fails a CockroachDB test when `QUARRY_COCKROACH_DSN` is unset instead of skipping it |
| `QUARRY_CRDB_IMAGE` | `cockroachdb/cockroach:v26.4.1@sha256:1333…` | Make variable: the image `quarry-cockroach-up` runs, pinned by the digest of its amd64 and arm64 index |
| `QUARRY_CRDB_NAME` | `quarry-cockroach` | Make variable: the container's name, which `quarry-cockroach-down` removes |
| `QUARRY_CRDB_PORT` | `56257` | Make variable: the node's SQL port on 127.0.0.1 |
| `QUARRY_CRDB_MEMORY` | `2g` | Make variable: the container's memory limit (docker's `--memory`) |
| `QUARRY_CRDB_READY_SECONDS` | `120` | Make variable: how many seconds from the container's start `quarry-cockroach-up` waits for the node to serve SQL and hold the database |
| `QUARRY_CRDB_GC_TTL_SECONDS` | `600` | Make variable: retention in seconds (integer, 1–2147483647) for dropped data and schema descriptors in the test database; applied before the server is reported ready |

- **`<name>: stopped while starting: exited (exit code 137)`**: the container ran out of memory; raise `QUARRY_CRDB_MEMORY`.
- **`<name>: not ready after Ns`**, then the log: the node was still starting, or `CREATE DATABASE` failed; the log says which. Raise `QUARRY_CRDB_READY_SECONDS` on a loaded host.
- A name or port already in use fails as for PostgreSQL above; choose another `QUARRY_CRDB_NAME` or `QUARRY_CRDB_PORT`.
- **`create schema` fails with SQLSTATE `53400`**: dropped schemas still hold descriptors until garbage collection, and repeated suites exhausted the node's approximate 20,000-descriptor cap. The fixture sets `gc.ttlseconds=600` on its database so descriptors become eligible after ten minutes, instead of the four-hour default. On a server started before that setting was applied, run `ALTER DATABASE quarry CONFIGURE ZONE USING gc.ttlseconds = 600`; if the cap is already reached, restart the disposable test container. To retain older follower-read snapshots, raise `QUARRY_CRDB_GC_TTL_SECONDS` before starting it.

## Quarry SDK publication

The `release-please` workflow builds `@ashtonian/quarry` from a published stable `quarry/vX.Y.Z` tag on main. At the tag it runs the checks CI's `quarry-sdk` job runs, from the same composite action (`.github/actions/quarry-sdk-checks`): on Node.js 22.13.0, the engines floor, `make test-quarry-sdk` (type checks, lint, tests and corpora, then the build), `make quarry-sdk-registry-check` and `make quarry-sdk-release-check`; on the newest LTS, `pnpm test` and `make quarry-sdk-release-check` again. None of them needs Go or the workspace, so a push's publication and a dispatch's check the same things, whatever CI did on the commit. It then requires the tag, release manifest and SDK package to agree on the version, verifies the packed consumer, and retains the exact tarball before publishing. Repeating a run accepts an existing registry version only when its package integrity matches: `tools/check-quarry-sdk-registry.mjs needs-publish` reads npm's version document (`/@ashtonian%2Fquarry/X.Y.Z`), with a 30-second request deadline.

`pnpm publish` moves the `latest` dist-tag to whatever it publishes unless told otherwise, so before publishing, `tools/check-quarry-sdk-registry.mjs dist-tag` reads the package's dist-tags (`/-/package/@ashtonian%2Fquarry/dist-tags`, which npm's CDN does not cache, with a 30-second request deadline) and chooses the tag the publication takes, by semver precedence, so that no dist-tag ever moves back to an older version:

| Version to publish | dist-tag |
|---|---|
| Above `latest`, including the release of a pre-release `latest` | `latest` |
| Below `latest`, and above its line's `release-<major>.<minor>` or with no such tag yet | `release-<major>.<minor>`, such as `release-0.19`. npm refuses a tag that reads as a semver range, such as `v0.19` |
| Below `latest` and below its line's tag (a lower patch published after a higher one) | `backfill`, a fixed name nothing installs by; it points at the last such publication and means nothing else |
| The version `latest` or its line's tag names | None: the step fails, since that version is published already |
| A pre-release | None: the step fails, `publication is stable-only: X.Y.Z-… is a pre-release` |

A registry that does not answer, or names no `latest`, fails the step and nothing is published; the first publication is the owner's (below). Publication is stable-only: `sdk-release` refuses a pre-release tag, which `unpublished` reports with `publication is stable-only` and no dispatch to try, `Validate release selection` refuses a pre-release tag or GitHub release before the build, and the dist-tag decision refuses a pre-release version as well. Publications run one at a time, none cancelled, in the job-level concurrency group `quarry-sdk-publish` with `queue: max`, so each reads `latest` after the one before it has published.

npm scans packages before making them installable, so successful publication can precede availability by several minutes, and availability is not one fact. Each client resolves a version from its own form of the package metadata, which npm's CDN caches per form (`cache-control: public, max-age=300`, `vary: accept`): pnpm 12 reads the abbreviated document (`Accept: application/vnd.npm.install-v1+json; q=1.0, application/json; q=0.8, */*`), npm 12 the full one (`Accept: application/json`), and the version document is not cached at all. A probe of one form says nothing about another, so readiness is the consumer's own installation. The `wait` step (`tools/check-quarry-sdk-registry.mjs wait`) runs the `pnpm add` the consumer check runs, from a new project, store and metadata cache each attempt, until it installs the exact version; then npm's version document must name the bytes pnpm locked, and those must be the retained package's. The consumer check (`tools/check-quarry-sdk-release.sh --registry X.Y.Z`) installs through the same code and retries as well, since a cached copy can still lag the one the wait read.

Both retry only pnpm's reports that the registry view it read lacks the version: `ERR_PNPM_NO_MATCHING_VERSION` (npm's `ETARGET`), a 404 for the package metadata or the tarball (npm's `E404`), and a version document not found after pnpm installed. The pause starts at 5 seconds and doubles to 30; no attempt starts after the bound, so a version that never appears fails once the attempt running at the bound ends. Every other failure stops at once: authentication and other HTTP errors, malformed metadata, integrity mismatches, consumer failures, and a `pnpm add` still running after 5 minutes. Neither step republishes the package.

| Variable | Default | Description |
|---|---|---|
| `QUARRY_SDK_REGISTRY_WAIT_SECONDS` | `900` | Whole seconds the `wait` step retries installing the published version before it fails; npm's processing time. In the workflow, the step's `timeout-minutes: 16` stops it beyond that |
| `QUARRY_SDK_REGISTRY_RETRY_SECONDS` | `300` | Whole seconds `check-quarry-sdk-release.sh --registry` retries a version not yet visible; the metadata cache's lifetime. `0` tries once. In the workflow, the step's `timeout-minutes: 10` stops it beyond that |
| `QUARRY_SDK_DIR` | `quarry/sdk/ts` | The SDK whose tarball the release check packs and whose TypeScript compilers it runs |

Each install passes pnpm `--ignore-scripts`, the public registry, `--config.fetch-timeout=30000`, `--config.fetch-retries=1` and `--config.minimum-release-age=0`, which admits the version however recently it was published.

Configure npm trusted publishing for repository `ashtonian/pkg` and workflow filename `release-please.yml` in the package's npm settings. The workflow uses a GitHub-hosted runner, and `pnpm publish` exchanges the job's OIDC token with npm; it does not require a stored npm token. Creating the package for the first time requires an authenticated package owner. Dispatch the immutable tag with `publish=false`, download its retained tarball, publish those exact bytes with `pnpm publish <tarball> --access public --registry=https://registry.npmjs.org/`, then configure the trusted publisher for subsequent releases. Follow [npm's trusted publisher requirements](https://docs.npmjs.com/trusted-publishers/).

The repository owner can prepare an already published tag without registry writes (the dispatch default):

```bash
gh workflow run release-please.yml -R ashtonian/pkg -f tag=quarry/vX.Y.Z
```

Add `--ref quarry/vX.Y.Z -f publish=true` to publish through the configured trusted publisher and verify registry consumption. Publication requires the workflow's commit to equal the selected release commit so npm provenance identifies the actual package source. A build-only run verifies registry consumption when that exact package already exists; an absent version leaves publication and registry acceptance unexecuted. A push publishes the Quarry release tagged at its commit once the push's `ci` run has passed, whichever run's `release-please` job created the tag, including with `GITHUB_TOKEN`: the `sdk-release` job selects it from the tags ([CI on main](#ci-on-main)). A push whose `sdk-release` or `ci` failed or was skipped publishes nothing; fix the cause, then rerun the run's failed jobs, or dispatch the tag. Every push run ends with its `published` job, whatever else happened: it reads the remote's tags as they are then, so a release another push's `release-please` job tagged at this commit after this run's selection counts too, and it fails the run, `Quarry release not published`, naming the dispatch, unless this run's `publish` succeeded or the registry holds the version already (`tools/release-please/check-published.mjs`). npm provenance attests the run's own commit, so a Quarry release tagged at a release commit the push brought before its head (two release commits pushed together, or one pushed with a later commit) has no run that publishes it. The `unpublished` job fails the push's run with an error per such release, `Quarry release not published`, naming the dispatch that publishes it, whose `publish` job runs the SDK checks at the tag first; that publication takes `release-<major>.<minor>` when a newer version is published already, so `latest` stays on the newer one. A run's `release-please` job can also tag a Quarry release at a commit an earlier push brought, when that push's run was cancelled before its own `release-please` job ran or runs it later. That release is the earlier push's run's to publish, so `sdk-release` asks the Actions API (`actions: read`) for that commit's push runs of `release-please.yml`, matched by the workflow's path, and their latest jobs. It refuses the release, with an `unpublished` error naming why, unless one run published it or is queued or in progress. A completed run that did not publish it counts as not publishing: one that failed before selecting the release ran its `published` job before the tag existed, so only this refusal names the release. A run does not count once its `release-please` job concluded anything but success, its `release-sums` job failed (a rerun fails it again), or its `sdk-release` job selected nothing (it read the tags before this one existed, and a rerun keeps its outputs). The jobs API shows a job's steps but not its outputs, so a later run reads the selection from the `Selected a release to publish` step, which runs only when `sdk-release` selected a release. A commit with no such run, and runs that cannot be read, refuse it too ([tools/release-please](tools/release-please/README.md#operations) lists the states). A release tagged at a commit after the push's head is that push's run's own. Manual dispatch supports artifact preparation and retries; it does not create a release PR or a GitHub release. For tags that predate this workflow's publication support, use the authenticated first-publication procedure above. A tag whose SDK has a `package-lock.json` and no `packageManager` field is built with npm: dispatch it with `--ref <tag>`, which runs that tag's own workflow, because this workflow sets pnpm up from the release's `packageManager` field. On authentication failure, verify the npm publisher's repository and workflow filename. On an integrity mismatch, inspect the retained artifact and registry version; do not change an existing tag or overwrite a published version.

The registry steps log each retry as `@ashtonian/quarry@X.Y.Z: not installable from https://registry.npmjs.org/ yet (pnpm add exited with status 1 (ERR_PNPM_…)); retrying in N s`, with pnpm's own output above it.

- **`… not installable from https://registry.npmjs.org/ within 900 s (N attempts; last: …); inspect npm processing/review status before retrying acceptance`** (the `wait` step): npm has not made the version installable. Check the package's page and the publisher's npm notifications for a held or rejected version. Once a fresh `pnpm add @ashtonian/quarry@X.Y.Z` installs it, rerun the failed jobs or dispatch the tag (`publish=false` accepts the existing version).
- **`… within 300 s …`** (the consumer step, after `wait` passed): a cached copy of the metadata or tarball lagged past its lifetime. Rerun the failed jobs; the `wait` step passes at once and the consumer retries again.
- **`installing @ashtonian/quarry@X.Y.Z from …: pnpm add exited with status 1 (ERR_PNPM_…)`**: a failure that is not a missing version, such as `HTTP status client error (403 Forbidden)` or a 5xx from the registry; pnpm's output above it says which. Nothing was retried. Rerun once the registry answers.
- **`… published version has different bytes`**: the registry's version is not the retained tarball. Treat it as the integrity mismatch above.
- **`TS2305: Module '"@ashtonian/quarry"' has no exported member …`** from `check-quarry-sdk-release.sh --registry` on an older release: the consumer program exercises the current SDK's API. Run that release tag's own `tools/check-quarry-sdk-release.sh` against its SDK instead.
