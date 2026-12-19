# Contributing

[Module index](README.md) · [Gowalker guides](gowalker/docs/README.md) · [httpx guides](httpx/docs/README.md) · [Config documentation](config/docs/README.md) · [Cookbook](config/examples/cookbook/README.md)

## Development

The repository's `go.work` ties the published modules together, so a change to one is tested against the others' working trees.

| Command | What it runs |
|---|---|
| `make test-native-unit` / `make test-native-integration` / `make native-release-check` | Process/state/1Password tagged race tests and fresh candidate-archive consumers |
| `make test` | Every published module's tests, race detector on, in every package; both httpx build tags. The unit targets replay unchanged packages' passing results ([test cache](#test-cache)); the rest pass `-count=1` |
| `make test-httpx-unit` / `make test-httpx-integration` | httpx unit or real HTTP integration lane |
| `make lint` / `make lint-cookbook` | actionlint over every workflow (`make lint-workflows` alone), gofmt over every tracked Go file, then `go vet`, [`go fix -diff`](#gofmt-and-go-fix), staticcheck and golangci-lint ([new issues only](#lint-baseline)) over the published modules, tagged ones in one pass with both tags / `go vet`, `go fix -diff`, staticcheck and golangci-lint ([every issue](#lint-baseline)) over the cookbook |
| `make fix` | Applies what `make lint`'s gofmt and `go fix -diff` report |
| `make release-check` | Every module as a consumer gets it, without the race detector: config and Kong provider standalone builds plus the module archive checks below. `RELEASE_CHECKS='httpx-release-check'` runs a subset |
| `make gowalker-release-check` | Gowalker archive downloaded into a fresh consumer, its tests, the README quick start and complete usage examples |
| `make httpx-release-check` | Five module ZIPs downloaded by fresh consumers, both tagged lanes, Gin integration and benchmark smoke tests |
| `make docs-check` | Every module's Markdown, in the workspace or kept out of it, held to its code: the Go identifiers its code spans name, its relative links and their anchors, its code-map entries ([doccheck](https://github.com/ashtonian/ci/tree/main/doccheck), at the release `DOCCHECK` pins) |
| `make release-config-check` | The release-please configuration against what a release needs of it: the tags, any linked group, every version a release moves, and one release PR for all of it ([Release configuration](#release-configuration)) |
| `make release-tools` | Fetches the release tools, go-ci-actions at the commit `release-please.yml` pins, into `RELEASE_TOOLS`; the release targets run it |
| `make release-pr-check` | The open release PR's merge into main, as `origin` has both now: release-please's build on main's head, its commits made by GitHub for release-please's account, releasing something, and holding the `go.work.sum` lines its release requires. It changes nothing: `make release-merge` runs the same check ([Merging a release](#merging-a-release)); it reads GitHub's API with `GITHUB_TOKEN`, else `gh auth token`'s |
| `make release-merge` | Merges the open release PR once CI has passed on it: `make release-pr-check`'s check, then a signed merge commit of the head it passed onto the main it read, pushed atomically under a lease on each ([Merging a release](#merging-a-release)) |
| `make cookbook-check` | The [config cookbook](config/examples/cookbook), a module of runnable recipes |
| `make cookbook-integration` | The cookbook's database tests: the settings-store recipe on SQLite, and on PostgreSQL through `COOKBOOK_POSTGRES_DSN` (`make cookbook-postgres-up` starts a server; see the [cookbook's README](config/examples/cookbook/README.md#build-run-and-test)) |
| `make vulncheck` | [govulncheck](https://go.dev/doc/security/vuln/) over every published module, in the workspace, and over each program kept out of it (the cookbook and the Gin example) on its own `go.mod`, against the vulnerability database as it stands: it fails on a vulnerability the code calls, in a dependency or in the standard library of the Go that runs it (the nightly job sets up the latest stable release), not on one in a package the code never reaches. The nightly workflow runs it |
| `make ci` | All of the above |

| Make variable | Default | Description |
|---|---|---|
| `PACKAGES` | `all` | The packages the `test-*` and `lint` targets cover: `all`, or space-separated import paths, as CI passes the packages a change reaches. `make test-httpx-unit PACKAGES='github.com/ashtonian/pkg/httpx github.com/ashtonian/pkg/httpx/oauth2'` tests those two packages; each target takes its own modules' paths, and one with none runs nothing |
| `RELEASE_CHECKS` | every module's release check | The checks `make release-check` runs |
| `LINT_TOOLCHAIN` | `$(CURDIR)/tools/lint-toolchain` | Path to the launcher that verifies the pinned release and composes the lint configuration |
| `LINT_ALL` | empty | Empty: golangci-lint in `make lint` reports only the issues on lines changed since the merge base with `origin/main`. `1`: every issue. The cookbook, kept out of the workspace, is held to every issue either way |
| `DOCCHECK` | `github.com/ashtonian/ci/doccheck@v0.1.0` | The [doccheck](https://github.com/ashtonian/ci/tree/main/doccheck) release `make docs-check` runs, as `module@version` |
| `MODARCHIVE` | `github.com/ashtonian/ci/modarchive@v0.1.0` | The [modarchive](https://github.com/ashtonian/ci/tree/main/modarchive) release the module archive checks run, as `module@version`; make exports it to their scripts, which refuse to run without it |
| `RELEASE_MERGE_DRY_RUN` | empty | Empty: `make release-merge` merges the release PR its check passes. `1`: it prints the `git commit-tree` and `git push` commands instead |
| `RELEASE_MERGE_SKIP_CI` | empty | `1`: `make release-merge` merges whatever CI's result on the release PR |
| `RELEASE_TOOLS` | `$(HOME)/.cache/go-ci-actions` | The checkout of go-ci-actions the release targets run, which every repository that uses them shares |
| `UNIT_TEST_COUNT` | empty | `go test`'s count flag for the unit targets: `test-native-unit`, `test-gowalker`, `test-config` and `test-httpx-unit`. Empty: a package replays its last passing result, shown `(cached)`, while its test binary and what its tests read are unchanged ([test cache](#test-cache)). `-count=1` reruns every test, as the nightly run does. Every other target passes `-count=1` itself |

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
  package, macOS for the platform modules, PostgreSQL for the cookbook's settings-store
  recipe when the recipe, its database fixture or the cookbook's dependencies change or a
  change reaches the config package, and Go 1.26 for httpx.
  Their test and lint targets cover only the reached packages (`PACKAGES`), and of those
  only the ones with a file under the target's build tags, as a `path/...` pattern does: go
  refuses a package named explicitly whose files the tags all exclude.
- The release checks of the module trees the change touches (`tools/ci_release_checks.py`,
  below); the modules job runs only when one is selected.

`go-ignore` lists what no workspace Go code reads: `CONTRIBUTING.md`, the root `README.md`,
changelogs, the Markdown guides in `config/docs`, `gowalker/docs` and `httpx/docs`, the
release-please manifest and configuration, the release scripts, the local database script
(`tools/db-up.sh`, which `tools/test_ci_db_up.py` checks), the lint toolchain's inputs, and
the modules outside the workspace (the cookbook, the Gin example and httpx's benchmarks),
whose own checks read them.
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
either config module; a nested module such as `config/kongprovider` is its own module, not
part of its parent's archive), and shared build files, workflow, tooling, manifests and
unknown paths run all of them. The documentation check reads every module, in the workspace
or not, so a change to any of them runs it. The suites run once each:

- Ubuntu runs the reached packages' race tests on the newest
  Go 1.27 patch release; macOS runs only the modules with platform code (config, process,
  state, 1Password).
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
  there with the upstream results they run after: `accepted` after jobs the scope skipped, and
  `release-sums` after `release-please` whatever its result. A status function in any other
  gate, or in a step of a workflow or a composite action, fails the test.
- Lint vets every reached package and test on Go 1.27.0, the declared floor, so it is also
  the floor's build check; the cookbook lints there whenever its check runs or lint covers
  every package. Staticcheck and golangci-lint run on Go 1.27.4, the first 1.27 release whose export data
  keeps generic methods in declaration order; on earlier ones its facts about methods are
  misattributed (golang/go#82106). httpx runs its tests on Go 1.26, its floor.
- The settings-store recipe's database tests run on SQLite and PostgreSQL 19, in their own
  job (`cookbook-postgres`), so the recipe's PostgreSQL behaviour runs on a real server
  without a service container in the modules job, which runs on every change.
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
evidence, runs the push's scoped jobs.

A newer run of the same PR cancels the older one. A run on `main` is never cancelled once
it has started: each push is measured from the last green run, so a cancelled one would hold
the next push's base back. A push's run still waiting behind another's is replaced by the
next push's run, which covers both. A dispatched run has a concurrency group of its own and is
never replaced ([CI on main](#ci-on-main)).

One check runs apart from `ci.yml`: the `release notes` workflow ([Releases](#releases))
reads a pull request's commits and description rather than its tree. It runs on every pull
request and again on each edit of the description, which reruns nothing else; no push runs
it, so `ci.yml`'s scope never selects it and acceptance neither records nor requires it
(`tools/test_ci_release_notes.py` holds both).

The `nightly` workflow runs `ci.yml` on main's current commit once a day, and on
`gh workflow run nightly.yml -R ashtonian/pkg`: every suite and release check at full scope,
and every unit test rerun (`UNIT_TEST_COUNT=-count=1`)
rather than replayed from the [test cache](#test-cache). Its `govulncheck`
job runs `make vulncheck` every night whether main moved or not: the change scope does not gate
it, since a vulnerability is published against code that has not changed. A failure names the
advisory and the call path to it, and the fix is the module bump its "Fixed in" line gives; a
standard-library advisory clears once the Go release that fixes it is out. It is the test
cache's backstop: a result a replay hid fails there, and it records no results of its own for
pull requests to replay. A scheduled run selects nothing when the last
green scheduled run was on the same commit; a dispatched one always runs everything. Its failure is a regression that scoping let through, or a
new toolchain release breaking a floating Go version: reproduce it with the failing
step's make target and fix it on a branch.
GitHub turns off a public repository's schedules after 60 days without activity; turn the
workflow back on from the Actions tab.

A module that requires another module of this repository requires a released version of it. When it needs an unreleased change, release the dependency first, then raise the requirement.

Workspace development requires Go 1.27. The release targets need Node.js 22 or later, npm, and
the GitHub CLI signed in (`gh auth login`) or a `GITHUB_TOKEN`.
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

### Dependency updates

Dependabot (`.github/dependabot.yml`) opens one grouped pull request a week per ecosystem,
for releases at least seven days old:

| Ecosystem | Directories | Commit prefix |
|---|---|---|
| Go modules | Every module in the repository, published or not: the modules `make docs-check` reads | `chore(deps)` |
| GitHub Actions | The workflows. The owner's own actions skip the cooldown | `ci` |

The configuration names every directory, and
`tools/test_ci_dependabot.py`, which the change-scope job runs, derives each list from the
tracked tree: it fails when a module or composite action is missing, or when a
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

A new push to the branch, from a rebase or Dependabot's next update, needs a new run. An update to
go-ci-actions moves every pin of one of its actions together; the release targets then fetch the
release tools at the new pin.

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
message. The overlay exempts those two type assertions from the wrapping check.
Map key validation checks reflexivity to reject NaN and composite keys containing NaN.
The overlay exempts its self-comparison from go-critic’s duplicate-operand check.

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

httpx tests require `-tags=unit` or `-tags=integration`; plain `go test ./...`
skips them. The Gin example and comparison benchmarks keep separate
development modules outside the default workspace. The archive check tests
them against candidate releases without local replacements.

Every module is tagged with its directory as the prefix, as Go expects for a module below a repository's root: `config/vX.Y.Z`, `config/kongprovider/vX.Y.Z`, `httpx/codec/msgpack/vX.Y.Z`. `release-please-config.json` lists every released module under `packages`, keyed by its directory. Versions follow [semantic versioning](https://semver.org); while a module is at `v0`, a minor version may change its API. Each module's `CHANGELOG.md` lists what changed.

## Releases

[release-please](https://github.com/googleapis/release-please) cuts the releases from [Conventional Commits](https://www.conventionalcommits.org) on main (`feat(config): …`, `fix(kongprovider): …`). It keeps one release pull request covering the modules with unreleased changes; merging it tags those modules, writes their changelogs and publishes a GitHub release per module. (One pull request per module is not possible here: a module below another, `config/kongprovider` below `config`, would need a release branch nested under the other's.) `feat` raises the minor version and `fix` the patch; a breaking change (`feat(config)!: …`) raises the minor version while the module is at `v0`. The workflows run release-please through go-ci-actions' `release-please` action, whose [guide](https://github.com/ashtonian/go-ci-actions/blob/main/docs/release-please.md) is the reference for how it reads history, every check it makes and every error it prints. The stock `release-please-action` cannot load its plugins and refuses this configuration.

### Commits

Land a pull request as a signed merge commit with main as its first parent, titled as the conventional summary of the whole change: `gh pr merge N --merge --subject "<title> (#N)" --body ""`, which the repository's merge settings default to. Release notes come from main's first-parent history, so each pull request is one entry, its merge's subject. Put `!` in it when the change breaks anything.

The conventional commits on the branch decide what the merge releases: the highest type among them, `BREAKING CHANGE` notes, `Release-As` and closed issues, counted per module by the files each commit touched. Mark the breaking branch commit itself (`feat(httpx)!: …` or a `BREAKING CHANGE:` footer). A pull request that breaks one module and only adds a test to another releases the first and not the second.

release-please drops a commit its parser cannot read, and with it the commit's type, notes and closed issues, and nothing fails. So every commit a pull request brings follows two rules:

- The subject is a conventional header (`type: description`, with an optional `(scope)` and `!`), and no body line starts with a word running straight into `(` with a second `(` or a line break before its `)`, such as `parse_decimal(CAST('10.50' AS BLOB))`: it reads as a footer and can fail the parser.
- A commit carries at most one `BREAKING CHANGE` footer or paragraph, since release-please keeps only the last. State every break in one.

The `release notes` workflow checks both on every pull request, and again when its description changes, naming each commit whose type, notes or references would be lost. A `BEGIN_COMMIT_OVERRIDE … END_COMMIT_OVERRIDE` block in the description replaces each of the pull request's commits, follows the same rules, and is the fix once the commits cannot be reworded. Run the check before pushing, after `make release-tools`:

```bash
node ~/.cache/go-ci-actions/release-please/check-commits.mjs --base origin/main
```

### Release configuration

`release-please-config.json` lists every released module under `packages`, keyed by its directory, and `.release-please-manifest.json` holds their released versions. `make release-config-check` simulates a release and fails on a pinned version no release would move, an `extra-files` entry that holds no version, and a configuration that would open more than one release PR. CI runs it whenever either file changes, and with every shared change.

`last-release-sha` is the shared history floor after config `v0.6.0` and gowalker `v0.2.0`; each module's newer releases still set its own boundary. Leave it in place unless you mean to reset the release history. release-please finds a module's boundary by the files its release commit changed, so never fast-forward only the last commit of a release PR onto main: a commit that changes one module makes another's released changes look unreleased.

A new module uses `initial-version` to choose its first version; a `0.0.0` manifest entry is only a pre-release marker. A README that pins its module's version for `go run` or `go install` wraps each pinned block in `<!-- x-release-please-start-version -->` and `<!-- x-release-please-end -->` and lists the README as a `generic` extra file of its package, so each release moves the pin.

To see the release pull request the current main would produce, after `make release-tools`:

```bash
GITHUB_TOKEN="$(gh auth token)" node ~/.cache/go-ci-actions/release-please/run.mjs --repo ashtonian/pkg --dry-run
```

When editing a release PR's description, preserve the standalone `---` lines around the component `<details>` blocks: release-please reads the versions to publish from them after the merge. To correct a released changelog, edit its section in a `docs` commit, which releases nothing, and the GitHub release's notes to match.

### Merging a release

Merge the release PR with `make release-merge`, never by hand, once CI has passed on its head. No CI runs there by itself, since release-please's token opened the pull request, so start it and wait for it:

```bash
gh workflow run ci.yml -R ashtonian/pkg --ref release-please--branches--main
gh run list -R ashtonian/pkg --workflow ci.yml --branch release-please--branches--main --event workflow_dispatch --limit 1
gh run watch <run-id> -R ashtonian/pkg --exit-status
```

The run checks every job in full, and the merge's push reuses its passing jobs ([Development](#development)). `make release-merge` refuses without it, unless CI passed on the commit the release PR is built on. `RELEASE_MERGE_SKIP_CI=1` merges anyway: the release then gets its first CI after its tags exist, and a failure there leaves it tagged. When `release-pr` rebuilds the release PR its head moves: run CI again on the new one.

`make release-merge` merges only a head its own check passed. The check, which `make release-pr-check` runs alone, fetches main and `release-please--branches--main` as `origin` has them, and fails unless the branch is release-please's own build on main's current head, its commits made and signed by GitHub for release-please's account, changing a version in the manifest, with the `go.work.sum` lines its release requires.

The merge is a commit `make release-merge` makes and signs itself and pushes in one atomic push, under a lease on both branches. GitHub refuses the whole push if either has moved, so a release never merges with commits its notes do not name. It needs push access to main, a git identity with a commit-signing key, and a `GITHUB_TOKEN` (`gh auth token`'s through make) that can read Actions runs and open pull requests. `RELEASE_MERGE_DRY_RUN=1` prints the commands instead.

- **`release PR built from <X>, main is at <Y>; wait for release-pr to rebuild it`**: the `release-pr` workflow rebuilds it once the `release-please` run of main's newest push has finished, CI included. Run the target again then.
- **`release PR is not release-please's build: …`**: someone merged into, pushed to or edited the branch. Rerun the latest `release-pr` run, which rebuilds the branch, or push to main. Never merge such a branch.
- **`release PR's merge does not hold in go.work.sum …`**: main changed a released module's `go.mod` after the release PR was built, or someone edited it. Wait for the next `release-pr` run, or rerun the last one, which writes the lines; never edit the release PR's `go.work.sum`.

go-ci-actions' guide covers [every other refusal](https://github.com/ashtonian/go-ci-actions/blob/main/docs/release-please.md#release-pr-check-and-merge) and a release PR GitHub [leaves unmerged](https://github.com/ashtonian/go-ci-actions/blob/main/docs/release-please.md#release-pr-left-unmerged).

release-please runs with the job's `GITHUB_TOKEN`, as `github-actions[bot]`. To run it as another account, set the `RELEASE_PLEASE_TOKEN` secret and, in the same change, name the account in the `RELEASE_PLEASE_AUTHOR` repository variable, which the checks compare the release PR's commits with. Use a GitHub App's account (`<app-slug>[bot]`), which no one signs in as, rather than a user's. An installation token lasts an hour, so the `release-please` and `release-pr` jobs would mint it from the App's key in place of the secret.

### Module archives

A module that requires another of this repository's modules requires a released version of it, so release a dependency before raising another module's requirement. Published modules contain no local replacements. Validate candidate archives with `make httpx-release-check`, and verify public-proxy installation after a release.

Candidate archives include tracked files and nonignored new files, respecting Git ignore rules. Deleted files and symlinked subtrees stay out. Source exports outside Git retain directory-based archive support; unexpected Git failures fail the check. The archive builder includes each module's MIT license and excludes nested modules from its parent ZIP. It rejects internal planning documents and references in published archives; retain only public API documentation, examples, tests and normal module files. References to HTTP standards remain valid. Candidate checks use isolated checksums and never write synthetic archive checksums into tracked `go.sum` files.

### CI on main

Every push to `main` runs one pipeline, the `release-please` workflow; `ci.yml` runs on
pull requests and dispatches itself. CI follows the tagging, so a commit that requires a
version its own push releases finds that version's tag. Even then the module proxy may not
serve it: a version requested before its tag existed stays not found in proxy.golang.org and
sum.golang.org until their negative cache expires, roughly half an hour later, and any
checkout of main or local check can make that request between the merge and the tagging.

| Job | Needs | Does |
|---|---|---|
| `release-please` | nothing | Creates the releases every merged release PR describes, one run's job at a time |
| `release-sums` | `release-please`, whatever its result | Checks the `go.work.sum` of each release commit the push brought or release-please tagged ([Releases](#releases)) |
| `ci` | `release-please`, `release-sums` | Runs `ci.yml` on the push |

Once a push's `release-please` run has completed, whatever it concluded, the `release-pr`
workflow (`.github/workflows/release-pr.yml`, `on: workflow_run`) opens or rebuilds the
release PR on main's head ([Merging a release](#merging-a-release)),
for a push by the repository's owner only (the Actions policy above must allow `workflow_run`, or every `release-pr` run ends in `startup_failure` and the release PR stays as it was last built). It follows the run's tagging, since release-please
opens no release PR while a merged one is untagged. Its runs wait one at a time
(`concurrency: release-please-pr`), a newer push's pending run replacing an older one's so the
last push writes the release PR last, and it is a workflow of its own so that a replaced run
never cancels the `release-please` run later pushes are measured from (below). `workflow_run`
names `release-please` by the workflow's `name:`, which `tools/test_ci_release_commit.py`
holds equal, and runs only the default branch's copy of `release-pr.yml`: a change to it takes
effect, and can be seen working, only once it is on main. Whenever it built a release PR, its
action checks the build is release-please's, against the account `${{ vars.RELEASE_PLEASE_AUTHOR }}`
names, and fails the run otherwise.

The `release-please` job runs one run's job at a time and never cancels one
(`concurrency: release-please-tags`, `cancel-in-progress: false`, `queue: max`). Up to 100
jobs wait for the group, and GitHub starts them first in, first out by when each started
waiting, an order it does not guarantee
([`jobs.<job_id>.concurrency`](https://docs.github.com/en/actions/reference/workflows-and-actions/workflow-syntax#jobsjob_idconcurrency));
the default, `queue: single`, cancels a waiting job when another arrives, and with it that
push's `ci`. Nothing here needs the order: once a job ends, every release PR
merged before its push is tagged, by that run or another, so each push's `ci` starts after
the tags its commit can require, whatever the commit's subject. Two jobs at once would both try to create the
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
whole conclusion is success.
A run any job of which failed or was cancelled is no base, so the next push checks its
changes again; acceptance reads its green base from the same runs (`history-workflow:
release-please.yml`) and its receipts from `ci.yml`'s pull request runs. A push's `ci`
waiting behind another's is replaced by the next push's, and its run shows cancelled. A replaced job leaves `cancelled()` false in
the rest of its run (probed 2026-11-28, runs 46199840458 and 46199840477 of this
repository), so a gate that calls `always()` or `!cancelled()`
runs after it unless the gate reads that job's result. `tools/test_ci_job_gates.py` holds what every job
does when any other job of the run ends cancelled. The nightly is measured from its own
scheduled runs.

`tools/test_ci_release_commit.py` holds the triggers, the call, the concurrency groups of
`release-please` and `ci` and that a newer push replaces no other job, the actionlint ignore, the `release-sums`
job, `release-pr.yml`'s trigger and job and its check of the build it made, the `GOPRIVATE` value and that no workflow or action
sets `GOPRIVATE`, `GONOPROXY`, `GONOSUMDB`, `GOSUMDB`, `GOPROXY`, `GOINSECURE` or `GOFLAGS`
besides, and that no workflow reads a commit's subject; `tools/test_ci_job_gates.py` holds
when each job runs.

- **The `release-please` run shows `ci` skipped**: the `release-please` or `release-sums`
  job failed. For `release-please`, fix the cause and rerun the run's failed jobs; `ci`
  follows. For `release-sums`, commit the `go.work.sum` lines its log names; the fix's own
  push runs CI.
- **`ci` cancelled, with `Canceling since a higher priority waiting request for
  ci-push-refs/heads/main exists`**: a later push's `ci` replaced it while it waited; that
  push measures from the same base and checks its changes. Nothing to do.
- **A run's `release-please` job waits for a long time**: an earlier run's job holds
  `release-please-tags`. Check that job; its `timeout-minutes: 15` ends it, and the next
  waiting job starts.
- **A run cancelled before its `release-please` job ran** (by hand, or the 101st job waiting
  for the group): a later run tags its release. Nothing to do.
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
describe code outside it generically ("a downstream consumer", "any service
built on httpx") and cite only this repository's files; an "Imported by" line
lists this repository's packages. CI's change-scope job runs
go-ci-actions' [`private-references`](https://github.com/ashtonian/go-ci-actions#private-references),
which fails on any tracked text line or path matching a pattern in the `PRIVATE_REFERENCE_PATTERNS` Actions secret: one POSIX
extended regular expression per line, matched case-insensitively, `#` lines
ignored. The patterns stay in the secret because they name what they guard,
and the check reports only `path:line`, or `tracked path #N` for a path. Without the secret the check fails.
Run it locally with a file of the same patterns:

```bash
make release-tools
python3 ~/.cache/go-ci-actions/lib/private_references.py ~/path/to/private-patterns
```

To change the patterns, replace the secret
(`gh secret set PRIVATE_REFERENCE_PATTERNS -R ashtonian/pkg < patterns`).
