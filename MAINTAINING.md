# Maintaining

CI, dependency updates, releases and the tool configuration in the root.
[CONTRIBUTING.md](CONTRIBUTING.md) covers the development loop, tests, lint, commits and
documentation checks.

## CI

### Who can run it

GitHub Actions runs workflows here only for the repository owner. The repository's Actions policy "Owner-only workflow execution" (Settings, Actions, Policies; `gh api repos/ashtonian/pkg/actions/policies`) enforces it: its only allowed actor is the owner, and its allowed events are `push`, `pull_request`, `workflow_dispatch`, `schedule`, `release`, `workflow_call` and `workflow_run`. A run another actor starts ends in `startup_failure` with `Actor is not allowed to trigger Actions workflows`; a workflow on any other event ends in `startup_failure` with `Event '<event>' is not allowed to trigger Actions workflows`, so a workflow change that adds an event adds it to the policy first. A pull request a bot opens, such as Dependabot's or the release PR, therefore runs nothing by itself. The owner runs a Dependabot pull request's checks by pushing to it ([Dependency updates](#dependency-updates)), and `make release-merge` runs CI on the release PR's merge commit by pushing it to a staging branch ([Merging a release](#merging-a-release)). `gh workflow run ci.yml -R ashtonian/pkg --ref <branch>` checks any branch in full.

A ruleset on `main` requires one check, `Preserve complete validation coverage`, from GitHub Actions, and has no bypass actors: `main` takes only a commit or a pull request whose check passed, the owner's included (`gh api repos/ashtonian/pkg/rules/branches/main` prints the rule). `ci.yml`'s `accepted` job reports it on every pull request, dispatch and staged release merge. It runs whatever the other jobs did, because GitHub counts a required check whose job was skipped as passed, and fails unless the change scope passed and no other job failed or was cancelled. A job the scope left out counts as passed, and so does `test-darwin` under `MACOS_CI=off`.

- **`Preserve complete validation coverage` stays `Expected` on a pull request**: no run that counts has started on its head. GitHub counts no dispatched run's checks toward a pull request's required check. On a bot's pull request, or after another account's push, the owner pushes to the branch.
- **It fails with `A job this run needs failed, was cancelled or did not run`**: open the run. When a job failed, fix it or rerun it. When `CI change scope` was skipped, its gate does not admit the pull request: it takes only a branch of this repository that the owner or Dependabot opened. Once an outside contribution is reviewed, push its commits to a branch here and open a pull request from that.
- **A push to `main` is refused with `Required status check "Preserve complete validation coverage" is expected`**: the commit has no passing check. Open a pull request.

### What a change runs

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
  file outside its directory that `go-owners` does not name or `go-ignore` lists, since an
  ignored file reaches no package, declared or not.
- The jobs whose packages or paths the change reaches: the Ubuntu suites and lint for any
  package, macOS for the platform modules, PostgreSQL for the cookbook's settings-store
  recipe when the recipe, its database fixture or the cookbook's dependencies change or a
  change reaches the config package, and Go 1.26 for httpx and slogx.
  Their test and lint targets cover only the reached packages (`PACKAGES`), and of those
  only the ones with a file under the target's build tags, as a `path/...` pattern does: go
  refuses a package named explicitly whose files the tags all exclude.
- The release checks of the module trees the change touches (`tools/ci_release_checks.py`,
  below); the modules job runs only when one is selected.

`go-ignore` lists what no workspace Go code reads: `CONTRIBUTING.md`, `MAINTAINING.md`, the root `README.md`,
changelogs, the Markdown guides in `config/docs`, `gowalker/docs` and `httpx/docs` (but
`config/docs/schema.md` and `httpx/docs/observability.md`, whose lists of credential
words a test compares with the code), the
release-please manifest and configuration, the release scripts, the script that starts a
test server's container (`tools/service-up.sh`, which `tools/test_ci_service_up.py` checks), the lint toolchain's inputs, and
the modules outside the workspace (the cookbook, httpx's Gin and tracing examples and its benchmarks),
whose own checks read them.
Changes to the lint overlay, release pin or installer run lint over every package. A module manifest
(`go.mod`, `go.sum`), `go.work`, `go.work.sum` or any other file no package owns reaches
every package; workflows, the Makefile and the CI scripts run every job. So do explicit
workflow dispatch, a staged release merge, whose branch has no green run to measure from, the `full-ci` label on a pull request (it applies from the next push or
run), a delta the scope cannot compute, and a package `go list` cannot load. Renames
include both paths. When a job you expected is skipped, or ran unexpectedly, read the scope
step's log: each job's line names the file or package that selected it, and `reason` and
`go-reason` say what the change was measured from and why the Go scope widened.

### Jobs

Release checks run per module: each reads only its module's tree, its own script and the
archive tooling, so a change runs the checks of the modules it touches (the cookbook's with
either config module; a nested module such as `config/kongprovider` is its own module, not
part of its parent's archive), and shared build files, workflow, tooling, manifests and
unknown paths run all of them. The documentation check reads every module and the
root documentation. A change to either runs it. The suites run once each:

- Ubuntu runs the reached packages' race tests on the newest
  Go 1.27 patch release; macOS runs only the modules with platform code (config, process,
  state, 1Password). The repository variable `MACOS_CI=off` skips the macOS job, as when
  GitHub-hosted minutes are unavailable; `gh variable list -R ashtonian/pkg` shows it. While it
  is off, nothing in CI tests macOS: run `make test-native-unit test-native-integration
  test-config` on a Mac before merging a change to those modules.
- Lint runs actionlint v1.7.12 over every workflow. A workflow that does not parse, or that
  reads a context, input or secret it does not have, fails on its pull request, including
  one that runs only on `main`, such as `release-please.yml`. `.github/actionlint.yaml`
  lists the self-hosted runner labels (`arc-pkg`): a job on a label neither listed there nor
  hosted by GitHub fails with `label "…" is unknown`, and a new self-hosted label goes in
  that file. Its shellcheck and pyflakes passes are off, so the result does
  not depend on what a host installed. Every workflow change runs the lint job, as
  `.github/**` is a shared input; `tools/test_ci_workflows.py` holds the pin and that
  wiring.
- `tools/test_ci_job_gates.py` evaluates every job's `if` with GitHub's own expression
  evaluator, through go-ci-actions' [`lib/expressions.py`](https://github.com/ashtonian/go-ci-actions/blob/main/docs/local-tools.md#expressions). A job without a
  status function runs only once every job it needs, directly or through others, succeeded.
  The jobs that call one (`always()`, `cancelled()`, `failure()`, `success()`) are listed
  there with the upstream results they run after: `accepted` whatever any job's result, and
  `release-sums` after `release-please` whatever its result. A status function in any other
  gate, or in a step of a workflow or a composite action, fails the test.
- Lint vets every reached package and test on Go 1.27.0, the declared floor, so it is also
  the floor's build check; the cookbook lints there whenever its check runs or lint covers
  every package. Staticcheck and golangci-lint run on Go 1.27.4, the first 1.27 release whose export data
  keeps generic methods in declaration order; on earlier ones its facts about methods are
  misattributed (golang/go#82106). httpx and slogx run their tests on Go 1.26, their floor.
- A run can name another Go release: `gh workflow run ci.yml --ref <branch> -f go-version=go1.28rc1`
  sets it up in the test, cookbook and module jobs in place of the release each names, so a
  branch is checked on a release candidate before `stable` moves to it. Lint and httpx's
  floor job, whose Go is their subject, are left out, and so is the required check: a merge
  reuses only jobs that ran on the releases they name. `tools/test_ci_job_gates.py` holds
  which jobs run.
- The cookbook's tests that need a server run in their own job (`cookbook-integration`): both
  database recipes on SQLite and PostgreSQL 19, the Vault recipe on a Vault dev server and
  the AWS recipe on moto. The recipes run on real servers without a service container in the
  modules job, which runs for every change that selects a release check.
- Unit tests replay passing results across runs and runners: setup gives every tracked file
  an mtime derived from its content, so `go test`'s cache key matches between checkouts and
  the shared build cache answers. A change reruns the packages it reaches and their importers;
  the rest report `(cached)`. Tests that start processes, run the installed git or reach
  servers or databases pass `-count=1` ([test cache](CONTRIBUTING.md#test-cache)).
- Release checks repeat the tests once, without the race detector, against each archive and
  the dependency versions its go.mod requires. Their fresh consumers build with `-trimpath`,
  which keeps the scratch module cache's random path out of build-cache keys, so the
  dependencies come from the shared build cache; the job logs a cache summary per go command.

### Reusing a passing run

A single merge onto `main` reuses the passing jobs of the run that checked it (go-ci-actions
`acceptance`). That run records a receipt naming the run, the commit it checked out, the
workflow and a digest of the repository variables: a pull request's run, a dispatched run
for the branch head, or a staged release merge's run for the merge commit itself. The push uses one only on its first attempt, when the merge sits on
`before`, the push's base has a green run, and the run's latest attempt passed within seven
days: for a release, the staged run on the very commit `main` takes, whose jobs cover the
push whole; otherwise the PR run on GitHub's merge of the head into `before` (a dispatched
run: on the head itself) with the push's tree. It then skips each job its
own scope selects that GitHub's jobs API shows passed in that run and whose PR selection
covers the push's: `tools/ci_release_checks.py` writes what each job checks, the modules
job's release checks and the cookbook lint included, for the push and again from the
merge's first parent, as the PR measured it. The rest run. When another merge landed
first, so the PR run checked the head merged into an older `main`, the scope rebuilds that
merge, and a job is reused only when what differs between the two trees reaches none of the
packages or release checks the push needs of it, and the PR run's selection, measured from
that older commit, covers the push's. Anything else, including a squash or rebase merge, a
direct push, a rerun, or missing evidence, runs the push's scoped jobs.

### Concurrency

A newer run of the same PR cancels the older one. A run on `main` is never cancelled once
it has started: each push is measured from the last green run, so a cancelled one would hold
the next push's base back. A push's run still waiting behind another's is replaced by the
next push's run, which covers both. A dispatched run has a concurrency group of its own and is
never replaced ([CI on main](#ci-on-main)).

### The release notes check

One check runs apart from `ci.yml`: the `release notes` workflow ([Commits](CONTRIBUTING.md#commits))
reads a pull request's commits and description rather than its tree. It runs on every pull
request and again on each edit of the description, which reruns nothing else; no push runs
it, so `ci.yml`'s scope never selects it and acceptance neither records nor requires it
(`tools/test_ci_release_notes.py` holds both).

### Nightly

The `nightly` workflow runs `ci.yml` on main's current commit once a day, and on
`gh workflow run nightly.yml -R ashtonian/pkg`: every suite and release check at full scope,
and every unit test rerun (`UNIT_TEST_COUNT=-count=1`)
rather than replayed from the [test cache](CONTRIBUTING.md#test-cache). Its `govulncheck`
job runs `make vulncheck` every night whether main moved or not: the change scope does not gate
it, since a vulnerability is published against code that has not changed. A failure names the
advisory and the call path to it, and the fix is the module bump its "Fixed in" line gives; a
standard-library advisory clears once the Go release that fixes it is out. The workflow's own
`egress-registries` job runs `make egress-registry-check` every night for the same reason: when
IANA changes a registry behind httpx's egress policy, run `make egress-registry-update`, give
`addressRules` in `httpx/transport/egress.go` the rows its tests name, and commit both. The
nightly is the test cache's backstop: a result a replay hid fails there, and it records no results of its own for
pull requests to replay. A scheduled run selects nothing when the last
green scheduled run was on the same commit; a dispatched one always runs everything. Its failure is a regression that scoping let through, or a
new toolchain release breaking a floating Go version: reproduce it with the failing
step's make target and fix it on a branch.
GitHub turns off a public repository's schedules after 60 days without activity; turn the
workflow back on from the Actions tab.

### Go's next release

The `go next` workflow (`go-next.yml`) runs `ci.yml` once a day, and on
`gh workflow run go-next.yml -R ashtonian/pkg`, on the newest beta or release candidate of
Go's next release: the run on another Go release described above, with the version from
go-ci-actions' `next-go`, which reads go.dev's release list. From the day a
release is out until the next one's first pre-release there is no candidate, and only the
`candidate` job runs. A scheduled run selects nothing when the last green scheduled run of
this workflow was on the same commit, so a newer candidate is checked once main moves; a
dispatched one always runs everything. When `candidate` fails, go.dev's list could not be read:
run the workflow again. When a job of `ci` fails, the next Go release breaks something here:
reproduce it with `GOTOOLCHAIN=<candidate>` and the failing step's make target, and fix it on
a branch before `stable` moves to that release.

### CI artifacts

Run `gh workflow run artifacts.yml` to verify runner storage after a configuration change. CI stores validation receipts through the shared [SeaweedFS artifact actions](https://github.com/ashtonian/go-ci-actions/blob/main/docs/artifacts.md). Configure the `CI_ARTIFACT_ENDPOINT` repository secret; jobs authenticate with GitHub OIDC, without storage keys. Retention and source/attempt checks remain in force. Unreadable acceptance evidence runs the selected checks. Run summaries give each receipt's S3 URI and digest; fetch one with the shared download action or authenticated S3 access.

## Dependency updates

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

Dependabot security updates stay off. They would add a pull request for a published advisory
outside the weekly group, and one for a vulnerability the code never reaches. The
[nightly](#nightly) `govulncheck` job covers advisories instead: it fails on one the code calls,
the standard library's included, and the fix is the bump it names.

A Dependabot pull request runs nothing by itself: the Actions policy refuses every run
Dependabot starts. That is deliberate: CI runs on self-hosted runners with the repository's
secrets, and a dependency update is code from outside the repository. The owner's push to its
branch is what runs CI, since `ci.yml` and `release-notes.yml` admit a pull request Dependabot
opened once the owner is the actor. A dispatched run on the branch is no substitute: its checks
can pass on the head commit while the pull request stays blocked. For each one:

1. Review the diff: the requirement and lockfile or `go.sum` changes, and the linked
   release notes. A new dependency, or a module path that changed, needs more care than a
   version bump.
2. Merge `main` into the branch with a signed merge commit and push it. The push runs CI and
   the commit check on the pull request, as on any of the owner's.

   ```bash
   gh pr checkout <number> -R ashtonian/pkg
   git fetch origin main
   git merge -S --no-edit origin/main
   git push
   ```

   When the branch already contains `main`, the merge makes no commit and there is nothing to
   push: wait for `main` to move, or push an empty signed commit,
   `git commit --allow-empty -S -m "chore: run CI on the dependency update"`.
3. Once `Preserve complete validation coverage` passes, merge with a signed merge commit:
   `gh pr merge <number> --merge --subject "<title> (#<number>)" --body ""`. The push reuses the
   pull request run's passing jobs as [Reusing a passing run](#reusing-a-passing-run)
   describes. Dependabot's `chore(deps): …` commits release nothing, as
   [Commits](CONTRIBUTING.md#commits) describes.

Dependabot stops rebasing a pull request once someone else has pushed to it, so keeping the
branch current is the owner's from then on. A push of Dependabot's, such as the one
`@dependabot recreate` makes, runs nothing: repeat step 2. An update to go-ci-actions moves every
pin of one of its actions together; the release targets then fetch the release tools at the new
pin.

## Releases

[release-please](https://github.com/googleapis/release-please) cuts the releases from [Conventional Commits](https://www.conventionalcommits.org) on main (`feat(config): …`, `fix(kongprovider): …`). It keeps one release pull request covering the modules with unreleased changes; merging it tags those modules, writes their changelogs and publishes a GitHub release per module. (One pull request per module is not possible here: a module below another, `config/kongprovider` below `config`, would need a release branch nested under the other's.) `feat` raises the minor version and `fix` the patch; a breaking change (`feat(config)!: …`) raises the minor version while the module is at `v0`. The workflows run release-please through go-ci-actions' `release-please` action, whose [guide](https://github.com/ashtonian/go-ci-actions/blob/main/docs/release-please/README.md) is the reference for how it reads history, every check it makes and every error it prints. The stock `release-please-action` cannot load its plugins and refuses this configuration.

### Release configuration

`release-please-config.json` lists every released module under `packages`, keyed by its directory, and `.release-please-manifest.json` holds their released versions. `make release-config-check` simulates a release and fails on a pinned version no release would move, an `extra-files` entry that holds no version, and a configuration that would open more than one release PR. CI runs it whenever either file changes, and with every shared change.

`last-release-sha` is the shared history floor after config `v0.6.0` and gowalker `v0.2.0`; each module's newer releases still set its own boundary. Leave it in place unless you mean to reset the release history. release-please finds a module's boundary by the files its release commit changed, so never fast-forward only the last commit of a release PR onto main: a commit that changes one module makes another's released changes look unreleased.

Every directory under `packages` holds its own `LICENSE`, a copy of the root file, and its own `CHANGELOG.md`, linked from the module's README. A new module commits an empty changelog and release-please fills it in. Without one, the first release adds a file that no README links, and `make docs-check` fails on the release commit. `tools/test_ci_module_files.py`, which the change-scope job runs, fails for a directory that lacks either file.

A new module uses `initial-version` to choose its first version; a `0.0.0` manifest entry is only a pre-release marker. A README that pins its module's version for `go run` or `go install` wraps each pinned block in `<!-- x-release-please-start-version -->` and `<!-- x-release-please-end -->` and lists the README as a `generic` extra file of its package, so each release moves the pin.

To see the release pull request the current main would produce:

```bash
GITHUB_TOKEN="$(gh auth token)" node "$(make -s release-tools)/release-please/run.mjs" --repo ashtonian/pkg --dry-run
```

When editing a release PR's description, preserve the standalone `---` lines around the component `<details>` blocks: release-please reads the versions to publish from them after the merge. To correct a released changelog, edit its section in a `docs` commit, which releases nothing, and the GitHub release's notes to match.

### Merging a release

Merge the release PR with `make release-merge`, never by hand. No CI runs on the release PR by itself, since release-please's token opened it, so the target runs CI on the merge commit it makes before `main` takes it:

1. It checks the release PR, as `make release-pr-check` does alone.
2. It makes and signs the merge of the head it checked onto the `main` it read, and pushes it to `release-merge/<number>`, the release PR's number.
3. That push runs `ci.yml`, in full, since the branch has no green run to measure from. The target waits up to an hour for the newest run on that very commit to pass, printing what it waits for as that changes.
4. It pushes the same commit to `main` and deletes the staging branch, in one push. The ruleset takes it because the commit carries its passing check, and the push's CI reuses the staged run's jobs ([CI](#ci)).

Run the target again to keep waiting, or once a failed job's rerun has passed: it lands the merge it staged while that is still the one to release, and stages a new one otherwise. When `release-pr` rebuilds the release PR, its head moves, and the next run stages the new merge. A run deletes the staging branch of a merge `main` or the release branch has moved past, and that of any release PR no longer open. go-ci-actions' `--skip-ci-check`, which pushes the merge unstaged, is not wired here: a release gets CI on its merge commit before its tags exist.

`make release-merge` merges only a head its own check passed. The check, which `make release-pr-check` runs alone, fetches main and `release-please--branches--main` as `origin` has them, and fails unless the branch is release-please's own build on main's current head, its commits made and signed by GitHub for release-please's account, changing a version in the manifest, with the `go.work.sum` lines its release requires.

Staging and landing are each one atomic push under a lease on `main`, the release branch and the staging branch: GitHub refuses the whole push if any has moved, so a release never merges with commits its notes do not name. The target needs push access, a git identity with a commit-signing key, and a `GITHUB_TOKEN` (`gh auth token`'s through make) that can read Actions runs, check runs, commit statuses and `main`'s rules, and open pull requests. `RELEASE_MERGE_DRY_RUN=1` prints the commands instead, and what CI shows on a merge already staged.

- **`release PR built from <X>, main is at <Y>; wait for release-pr to rebuild it`**: the `release-pr` workflow rebuilds it once the `release-please` run of main's newest push has finished, CI included. Run the target again then.
- **`release PR is not release-please's build: …`**: someone merged into, pushed to or edited the branch. Rerun the latest `release-pr` run, which rebuilds the branch, or push to main. Never merge such a branch.
- **`release PR's merge does not hold in go.work.sum …`**: main changed a released module's `go.mod` after the release PR was built, or someone edited it. Wait for the next `release-pr` run, or rerun the last one, which writes the lines; never edit the release PR's `go.work.sum`.

- **`CI failed on <commit>: …`**: a job of the staged run failed; the message links the run. Rerun the failed jobs if the code was not at fault, or fix it on `main` in a pull request, which rebuilds the release PR. Run the target again then.
- **`CI has not passed on <commit>, staged on release-merge/<number>, after 3600 s: …`**: the run is queued or still running. Run the target again to keep waiting. `no run of ci.yml on <commit> says anything yet` well after the push means the push started no run: check the Actions policy allows `push` and that `ci.yml`'s `push` trigger names `release-merge/**`.
- **`<commit>, staged on release-merge/<number>, is not the merge to release any more: …`**: `main` or the release branch moved while CI ran, and the target deleted the staging branch. Wait for `release-pr` to rebuild the release PR on main's head, then run the target again.

go-ci-actions' guide covers [the staged merge](https://github.com/ashtonian/go-ci-actions/blob/main/docs/release-please/releasing.md#ci-on-the-staged-merge), [every other refusal](https://github.com/ashtonian/go-ci-actions/blob/main/docs/release-please/operations.md#release-pr-check-and-merge) and a release PR GitHub [leaves unmerged](https://github.com/ashtonian/go-ci-actions/blob/main/docs/release-please/operations.md#release-pr-left-unmerged).

release-please runs with the job's `GITHUB_TOKEN`, as `github-actions[bot]`. To run it as another account, set the `RELEASE_PLEASE_TOKEN` secret and, in the same change, name the account in the `RELEASE_PLEASE_AUTHOR` repository variable, which the checks compare the release PR's commits with. Use a GitHub App's account (`<app-slug>[bot]`), which no one signs in as, rather than a user's. An installation token lasts an hour, so the `release-please` and `release-pr` jobs would mint it from the App's key in place of the secret.

### Module archives

Published modules contain no local replacements, and a module requires released versions of
the others ([Modules](CONTRIBUTING.md#modules)). Validate candidate archives with
`make release-check`, or one module's check: `native-release-check` (process, state and
onepassword), `gowalker-release-check`, `httpx-release-check`, and the standalone builds
`config-release-check`, `kongprovider-release-check`, `errcontract-release-check` and
`slogx-release-check`. Verify public-proxy installation after a release.

`httpx-release-check` builds separate archives for httpx and its five add-on modules (OAuth2,
MessagePack, protobuf, Brotli and Prometheus metrics), resolves them in fresh consumers through a local module
proxy with their own module cache, and builds the Gin and tracing examples and httpx's
comparison benchmarks against them. An add-on requires a released httpx version: when it needs a new
httpx API, release httpx first, then raise the add-on's requirement.

Candidate archives include tracked files and nonignored new files, respecting Git ignore rules. Deleted files and symlinked subtrees stay out. Source exports outside Git retain directory-based archive support; unexpected Git failures fail the check. The archive builder includes each module's MIT license and excludes nested modules from its parent ZIP. It rejects internal planning documents and references in published archives; retain only public API documentation, examples, tests and normal module files. References to HTTP standards remain valid. Candidate checks use isolated checksums and never write synthetic archive checksums into tracked `go.sum` files.

### CI on main

Every push to `main` runs one pipeline, the `release-please` workflow; `ci.yml` runs on
pull requests, on dispatch, and on a push to a `release-merge/<number>` branch, where
`make release-merge` stages a release's merge commit ([Merging a release](#merging-a-release)). CI follows the tagging, so a commit that requires a
version its own push releases finds that version's tag. Even then the module proxy may not
serve it: a version requested before its tag existed stays not found in proxy.golang.org and
sum.golang.org until their negative cache expires, roughly half an hour later, and any
checkout of main or local check can make that request between the merge and the tagging.

| Job | Needs | Does |
|---|---|---|
| `release-please` | nothing | Creates the releases every merged release PR describes, one run's job at a time |
| `release-sums` | `release-please`, whatever its result | Checks the `go.work.sum` of each release commit the push brought or release-please tagged ([Releases](#releases)) |
| `ci` | `release-please`, `release-sums` | Runs `ci.yml` on the push |

#### The release-pr workflow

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

#### Module proxy settings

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
does when any other job of the run ends cancelled. The nightly and
`go next` are each measured from their own scheduled runs.

`tools/test_ci_release_commit.py` holds the triggers, the call, the concurrency groups of
`release-please` and `ci` and that a newer push replaces no other job, the actionlint ignore, the `release-sums`
job, `release-pr.yml`'s trigger and job and its check of the build it made, the `GOPRIVATE` value and that no workflow or action
sets `GOPRIVATE`, `GONOPROXY`, `GONOSUMDB`, `GOSUMDB`, `GOPROXY`, `GOINSECURE` or `GOFLAGS`
besides, and that no workflow reads a commit's subject; `tools/test_ci_job_gates.py` holds
when each job runs.

#### Troubleshooting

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

## Tool configuration in the root

Five of the files tracked in the repository root configure a tool. They stay there, and
this is what fixes each one's place:

- **`.lint-toolchain.lock.json` and `.lint-overlay.json`.** The lint toolchain reads both
  from the top of the checkout, writes the configuration it composes from them beside
  them as `.lint-toolchain.generated.json`, which `.gitignore` names, and refuses to run
  golangci-lint with any other file. They can move only once a toolchain release takes a
  directory.
- **`release-please-config.json` and `.release-please-manifest.json`.** The release-please
  action and the release checks take both paths as arguments, so the names are this
  repository's to choose. The release tooling finds where each module's changes start
  from the two files' history, which it reads by path without following a rename. After a
  move it would see neither file before the commit that moved them, and what that does
  to a release pull request has not been tried.
- **`.doccheck.json`.** `make docs-check` passes its path, so nothing outside the
  repository holds it in the root. It stays so that tool configuration is in one place
  and not split between the root and a directory.

A directory for them would be a new one, such as `.config/`. Under `.github/` every
change to them would run every CI job, since `ci.yml` lists `.github/**` as shared, and
the manifest changes in every release pull request.
