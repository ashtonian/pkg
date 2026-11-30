"""Every push to main runs one pipeline, release-please.yml: its release-please
job tags what the push released, one run's job at a time, then its ci job runs
ci.yml on the push. A commit's go.mod files can require the versions its
release tags, so no CI on main runs before the tags exist, and none knows a
release commit by its subject. ci.yml runs on pull requests itself, and every
run fetches the repository's own modules from their tags, since the module
proxy and checksum database may still answer a version requested before its
tag existed as not found. A push publishes the Quarry release tagged at its
commit; one no run can publish fails the push's run."""
from pathlib import Path
import posixpath
import re
import unittest

from ci_expressions import evaluate
from ci_workflows import job, jobs, needs
from test_ci_release_checks import scope_input

ROOT = Path(__file__).resolve().parents[1]
WORKFLOWS = ROOT / ".github/workflows"
CI = (WORKFLOWS / "ci.yml").read_text()
RELEASE = (WORKFLOWS / "release-please.yml").read_text()
RELEASE_PR = (WORKFLOWS / "release-pr.yml").read_text()
ACTIONLINT = (ROOT / ".github/actionlint.yaml").read_text()
RUNS = (ROOT / "tools/release-please/runs.mjs").read_text()


def workflow_run(workflow):
    """The workflow_run trigger's keys, each a list."""
    block = workflow.split("\n  workflow_run:\n", 1)[1].split("\n\n", 1)[0]
    return {key: [item.strip() for item in items.split(",")] for key, items in re.findall(r"^    ([a-z_]+): \[(.+)\]$", block, re.M)}


def workflow_env(workflow):
    """The workflow-level env block's lines."""
    return workflow.split("\nenv:\n", 1)[1].split("\njobs:\n", 1)[0]


def triggers(workflow):
    """The events a workflow's on: block names."""
    block = workflow.split("\non:\n", 1)[1].split("\n\n", 1)[0]
    return re.findall(r"^  ([a-z_]+):", block, re.M)


def workspace_modules():
    """The module path of each module go.work uses."""
    work = (ROOT / "go.work").read_text()
    dirs = re.findall(r"^\s+\./(\S+)$", work.split("use (", 1)[1].split(")", 1)[0], re.M)
    return [re.search(r"^module\s+(\S+)$", (ROOT / d / "go.mod").read_text(), re.M)[1] for d in dirs]


def permissions(text):
    """The permissions block directly under a workflow (indent 0) or a job (4)."""
    block = re.search(r"^( *)permissions:\n((?:\1  [a-z-]+: [a-z]+\n)+)", text, re.M)
    return dict(line.strip().split(": ") for line in block[2].splitlines())


def concurrency(text):
    """A job's concurrency block (indent 4), each key's value."""
    block = re.search(r"^    concurrency:\n((?:      [a-z-]+: .+\n)+)", text, re.M)
    return None if block is None else dict(line.strip().split(": ", 1) for line in block[1].splitlines())


def step(text, uses):
    """A job's step that uses an action, from its uses: line on."""
    return re.split(r"\n      - ", text.split(f"    uses: {uses}", 1)[1], maxsplit=1)[0]


class OnePushPipeline(unittest.TestCase):
    def test_ci_runs_on_pull_requests_and_main_only_through_the_pipeline(self):
        self.assertEqual(triggers(CI), ["pull_request", "workflow_dispatch", "workflow_call"])
        self.assertEqual(triggers(RELEASE), ["push", "workflow_dispatch"])
        self.assertIn("  push:\n    branches: [main]\n", RELEASE)

    def test_the_release_pr_is_rebuilt_once_each_run_of_the_pipeline_on_main_finishes(self):
        # workflow_run names a workflow by its name:, not its file, and fires
        # once the run has finished, whatever it concluded.
        self.assertEqual(triggers(RELEASE_PR), ["workflow_run"])
        name = re.search(r"^name: (.+)$", RELEASE, re.M)[1]
        self.assertEqual(workflow_run(RELEASE_PR), {"workflows": [name], "types": ["completed"], "branches": ["main"]})
        self.assertEqual(jobs(RELEASE_PR), ["release-pr"])
        release_pr = job(RELEASE_PR, "release-pr")
        self.assertEqual(permissions(RELEASE_PR), {"contents": "read"})
        self.assertEqual(permissions(release_pr), {"contents": "write", "pull-requests": "write"})
        # One at a time; a newer push's pending run replaces an older one's.
        self.assertEqual(concurrency(release_pr), {"group": "release-please-pr", "cancel-in-progress": "false"})
        self.assertIn("          fetch-depth: 0\n", release_pr)
        self.assertIn("      - uses: ./.github/actions/release-please-tool\n", release_pr)
        # It builds the release PR, then checks the build is release-please's
        # whenever it built one, with a token that reads and the account
        # release-please's commits are authored by.
        steps = re.split(r"\n      - ", release_pr.split("\n    steps:\n", 1)[1])
        build, check = steps[-2:]
        self.assertRegex(build, r"^id: release\n")
        self.assertIn("        run: node tools/release-please/run.mjs --skip-github-release\n", build)
        condition = re.search(r"^if: (.+)$", check, re.M)[1]
        for created, want in (("true", True), ("false", False), ("", False)):
            with self.subTest(prs_created=created):
                self.assertIs(evaluate(condition, {"steps": {"release": {"outputs": {"prs_created": created}}}}), want)
        self.assertIn("          GITHUB_TOKEN: ${{ github.token }}\n", check)
        self.assertIn("          RELEASE_PLEASE_AUTHOR: ${{ vars.RELEASE_PLEASE_AUTHOR }}\n", check)
        self.assertRegex(check, r"\n        run: node tools/release-please/check-release-sums\.mjs --pull-request --build-only\n?$")
        # The pipeline only tags.
        self.assertEqual(re.findall(r"run\.mjs (--\S+)", RELEASE), ["--skip-github-pull-request"])

    def test_every_push_runs_ci_once_its_releases_are_tagged(self):
        # The release job creates the tags; a go.work.sum release-sums finds
        # wrong would fail every build on its checksum; sdk-release says
        # whether publish waits for this run. test_ci_job_gates.py runs the
        # gate and the publishes input.
        self.assertEqual(needs(RELEASE, "ci"), ["release-please", "release-sums", "sdk-release"])
        ci = job(RELEASE, "ci")
        self.assertIn("    uses: ./.github/workflows/ci.yml\n", ci)
        self.assertEqual(permissions(ci), permissions(CI))
        declared = re.findall(r"^      ([A-Z_]+):\n        required: true$", CI, re.M)
        self.assertTrue(declared)
        for secret in declared:
            with self.subTest(secret=secret):
                self.assertIn(f"      {secret}: ${{{{ secrets.{secret} }}}}\n", ci)

    def test_no_workflow_knows_a_release_commit_by_its_subject(self):
        for path in sorted(WORKFLOWS.glob("*.yml")):
            with self.subTest(workflow=path.name):
                self.assertNotIn("head_commit", path.read_text())

    def test_release_please_jobs_run_one_at_a_time_and_none_is_cancelled(self):
        # Job level: a run's other jobs, ci among them, never wait on another
        # run's. queue: max keeps every waiting job, where single would
        # cancel one, and with it its push's ci and publication.
        self.assertNotIn("\nconcurrency:", RELEASE)
        self.assertEqual(concurrency(job(RELEASE, "release-please")), {"group": "release-please-tags", "cancel-in-progress": "false", "queue": "max"})
        self.assertEqual(needs(RELEASE, "release-please"), [])
        # The ignore is for that key in that file alone.
        ignore = "paths:\n  .github/workflows/release-please.yml:\n    ignore:\n      - 'unexpected key \"queue\" for \"concurrency\" section'\n"
        self.assertTrue(ACTIONLINT.endswith(ignore))
        self.assertEqual(ACTIONLINT.count("ignore:"), 1)
        self.assertIn("https://github.com/rhysd/actionlint/pull/654", ACTIONLINT)
        for path in sorted(WORKFLOWS.glob("*.yml")):
            with self.subTest(workflow=path.name):
                self.assertEqual("queue:" in path.read_text(), path.name == "release-please.yml")

    def test_a_publishing_pushs_ci_is_never_replaced_by_a_newer_one(self):
        group = re.search(r"^  group: (.+)$", CI, re.M)[1]
        self.assertEqual(group, "ci-${{ github.event_name }}-${{ (github.event_name == 'workflow_dispatch' || inputs.publishes) && github.run_id || github.ref }}")
        self.assertEqual(re.search(r"^  cancel-in-progress: (.+)$", CI, re.M)[1], "${{ github.event_name == 'pull_request' }}")
        publishes = CI.split("\n      publishes:\n", 1)[1].split("\n    secrets:\n", 1)[0]
        self.assertIn("type: boolean", publishes)
        self.assertIn("default: false", publishes)

    def test_a_newer_push_replaces_no_job_of_the_pipeline_but_a_non_publishing_ci(self):
        # A replaced job leaves its run cancelled, no base for later pushes.
        # Every job-level group keeps its waiting jobs, and ci's, the called
        # workflow's group, replaces only a push's ci that publishes nothing.
        for name in jobs(RELEASE):
            with self.subTest(job=name):
                group = concurrency(job(RELEASE, name))
                self.assertTrue(group is None or group.get("queue") == "max", group)
        self.assertEqual([name for name in jobs(RELEASE) if "uses: ./.github/workflows/" in job(RELEASE, name)], ["ci"])

    def test_a_push_is_measured_from_the_pipelines_last_green_run(self):
        # The scope's base and acceptance's green base are release-please.yml
        # runs whose every job passed; the jobs and the receipts are ci.yml's.
        self.assertEqual(scope_input("workflow"), "release-please.yml")
        self.assertEqual(scope_input("jobs-workflow"), "ci.yml")
        verify = step(job(CI, "scope"), "ashtonian/go-ci-actions/acceptance@")
        self.assertIn("          mode: verify\n", verify)
        self.assertIn("          workflow: ci.yml\n", verify)
        self.assertIn("          history-workflow: release-please.yml\n", verify)

    def test_release_please_checks_the_release_commits_go_work_sum_after_tagging(self):
        # After the tags, so a wrong go.work.sum never holds them back, and
        # whatever release-please's result: on every push, by what the push
        # changed rather than its subject, and on what release-please tagged.
        sums = job(RELEASE, "release-sums")
        self.assertEqual(needs(RELEASE, "release-sums"), ["release-please"])
        self.assertEqual(permissions(sums), {"contents": "read"})
        self.assertIn("      release_shas: ${{ steps.release.outputs.release_shas }}\n", job(RELEASE, "release-please"))
        self.assertIn("          fetch-depth: 0\n", sums)
        # Node.js and git alone: release-sums.test.mjs runs the checks from
        # the tool's files without its dependencies.
        self.assertNotIn("release-please-tool", sums)
        self.assertIn("      - uses: actions/setup-node@", sums)
        self.assertIn("          PUSHED: ${{ github.event.before }}..${{ github.sha }}\n", sums)
        self.assertIn("          RELEASE_SHAS: ${{ needs.release-please.outputs.release_shas }}\n", sums)
        self.assertIn('        run: node tools/release-please/check-release-sums.mjs --pushed "$PUSHED" --release-shas "$RELEASE_SHAS"\n', sums)

    def test_a_push_selects_the_quarry_release_tagged_at_its_commit(self):
        release = job(RELEASE, "sdk-release")
        self.assertEqual(needs(RELEASE, "sdk-release"), ["release-please"])
        # actions: read for the runs on the commits of releases an earlier
        # push brought, which the run's release-please job tagged.
        self.assertEqual(permissions(release), {"actions": "read", "contents": "read"})
        # A checkout after the tagging, with every tag; Node.js alone, as
        # publication.test.mjs runs it.
        self.assertIn("          fetch-depth: 0\n", release)
        self.assertNotIn("release-please-tool", release)
        self.assertIn("          PUSHED: ${{ github.event.before }}..${{ github.sha }}\n", release)
        self.assertIn("          RELEASE_SHAS: ${{ needs.release-please.outputs.release_shas }}\n", release)
        self.assertIn("          GITHUB_TOKEN: ${{ github.token }}\n", release)
        self.assertIn(
            '        run: node tools/release-please/select-publication.mjs --path quarry --pushed "$PUSHED" '
            '--release-shas "$RELEASE_SHAS" --workflow release-please.yml\n', release)
        for output in ("tag", "refusals"):
            with self.subTest(output=output):
                self.assertIn(f"      {output}: ${{{{ steps.select.outputs.{output} }}}}\n", release)

    def test_the_run_state_lookup_reads_this_workflows_jobs_by_their_api_names(self):
        # runs.mjs finds a run's jobs by the names the jobs API gives them:
        # the job's id when it sets no name.
        names = dict(re.findall(r"(\w+): '([a-z-]+)'", re.search(r"^export const JOBS = \{(.+)\};$", RUNS, re.M)[1]))
        self.assertEqual(names, {"release": "release-please", "sums": "release-sums", "select": "sdk-release", "publish": "publish"})
        for name in names.values():
            with self.subTest(job=name):
                self.assertIn(name, jobs(RELEASE))
                self.assertNotRegex(job(RELEASE, name), r"(?m)^    name:")
        # And whether sdk-release selected a release by its marker step,
        # which runs after the selection exactly when it output a tag.
        marker = re.search(r"^export const SELECTED_STEP = '(.+)';$", RUNS, re.M)[1]
        release = job(RELEASE, "sdk-release")
        steps = re.split(r"\n      - ", release.split("\n    steps:\n", 1)[1])
        named = [index for index, text in enumerate(steps) if re.match(rf"(- )?name: {re.escape(marker)}\n", text)]
        self.assertEqual(len(named), 1, marker)
        self.assertEqual(named[0], len(steps) - 1)
        self.assertRegex(steps[named[0] - 1], r"^id: select\n")
        condition = re.search(r"^        if: (.+)$", steps[named[0]], re.M)[1]
        for tag, want in (("quarry/v1.2.3", True), ("", False)):
            with self.subTest(tag=tag):
                self.assertIs(evaluate(condition, {"steps": {"select": {"outputs": {"tag": tag}}}}), want)

    def test_a_quarry_release_no_run_publishes_fails_the_push(self):
        refused = job(RELEASE, "unpublished")
        self.assertEqual(needs(RELEASE, "unpublished"), ["sdk-release"])
        self.assertIn("          REFUSALS: ${{ needs.sdk-release.outputs.refusals }}\n", refused)
        self.assertIn("          exit 1\n", refused)

    def test_a_push_publishes_the_sdk_only_after_its_ci_passed(self):
        self.assertEqual(needs(RELEASE, "publish"), ["sdk-release", "ci"])
        self.assertIn("      RELEASE_TAG: ${{ inputs.tag || needs.sdk-release.outputs.tag }}\n", job(RELEASE, "publish"))
        self.assertEqual(set(jobs(RELEASE)), {"release-please", "release-sums", "sdk-release", "ci", "publish", "unpublished", "published"})

    def test_every_push_checks_the_release_at_its_commit_is_published(self):
        published = job(RELEASE, "published")
        self.assertEqual(permissions(published), {"contents": "read"})
        # The tooling at the push's commit and Node.js alone: the tags come
        # from the remote, the version from the registry.
        self.assertNotIn("fetch-depth", published)
        self.assertNotIn("release-please-tool", published)
        self.assertIn("      - uses: actions/setup-node@", published)
        self.assertIn("          PUBLISH_RESULT: ${{ needs.publish.result }}\n", published)
        command = re.search(r"^        run: (node tools/release-please/check-published\.mjs .+)$", published, re.M)[1]
        self.assertEqual(command, 'node tools/release-please/check-published.mjs --path quarry --package @ashtonian/quarry '
                                  '--commit "$GITHUB_SHA" --publish-result "$PUBLISH_RESULT"')
        # The package publish checks its identity against.
        identity = re.search(r"assert\.equal\(pkg\.name, '(.+)'\);", job(RELEASE, "publish"))[1]
        self.assertIn(f" --package {identity} ", command)

    def test_publications_run_one_at_a_time_each_under_the_dist_tag_it_chose(self):
        # Each publication chooses its dist-tag from the registry's latest, so
        # none may read it while another publishes, and none is cancelled.
        publish = job(RELEASE, "publish")
        self.assertEqual(concurrency(publish), {"group": "quarry-sdk-publish", "cancel-in-progress": "false", "queue": "max"})
        self.assertIn(
            "        run: node tooling/tools/check-quarry-sdk-registry.mjs dist-tag artifacts/pack.json >> \"$GITHUB_OUTPUT\"\n", publish)
        self.assertIn("          DIST_TAG: ${{ steps.dist-tag.outputs.tag }}\n", publish)
        publishes = re.findall(r"^ *pnpm publish .*$", publish, re.M)
        self.assertEqual(len(publishes), 1, publishes)
        self.assertIn(' --tag "$DIST_TAG" ', publishes[0])
        # The tag is chosen under the same condition as the publication, so a
        # publication never runs without one.
        guard = "        if: steps.registry.outputs.publish == 'true' && (github.event_name == 'push' || inputs.publish)\n"
        chosen = publish.split("        id: dist-tag\n", 1)[1].split("\n      - ", 1)[0]
        published = publish.split("      - name: Publish with npm trusted publishing\n", 1)[1].split("\n      - ", 1)[0]
        self.assertIn(guard, chosen)
        self.assertIn(guard, published)

    def test_every_publication_runs_cis_sdk_checks_at_the_release_first(self):
        # One composite action holds the checks: CI's quarry-sdk job and the
        # publish job, at the release's own checkout, run the same steps.
        action = (ROOT / ".github/actions/quarry-sdk-checks/action.yml").read_text()
        self.assertRegex(job(CI, "quarry-sdk"), r"(?m)^      - uses: \./\.github/actions/quarry-sdk-checks$")
        publish = job(RELEASE, "publish")
        checks = publish.index("        uses: ./tooling/.github/actions/quarry-sdk-checks\n        with:\n          root: source\n")
        self.assertLess(publish.index("      - name: Check out the immutable release\n"), checks)
        self.assertLess(checks, publish.index("      - name: Pack and verify the released SDK\n"))
        # Both Node.js legs, in order, and nothing that needs Go.
        floor, lts = action.split("        node-version: 'lts/*'\n", 1)
        self.assertIn("        node-version: '22.13.0'\n", floor)
        for goal in ("test-quarry-sdk", "quarry-sdk-registry-check", "quarry-sdk-release-check"):
            with self.subTest(leg="floor", goal=goal):
                self.assertIn(f'make -C "${{{{ inputs.root }}}}" {goal}\n', floor)
        self.assertIn("      run: pnpm test\n", lts)
        self.assertIn('make -C "${{ inputs.root }}" quarry-sdk-release-check\n', lts)
        self.assertNotRegex(action, r"\bgo (test|build|vet|run)\b|setup-go")
        # The SDK's steps live in the action alone.
        for workflow in (CI, RELEASE):
            self.assertNotIn("test-quarry-sdk", workflow)

    def test_every_run_fetches_the_repositorys_own_modules_from_their_tags(self):
        # GOPRIVATE implies GONOPROXY and GONOSUMDB. It is the path every
        # module of the repository's workspace is below, and nothing else, so
        # every other module still goes through the module proxy and checksum
        # database.
        self.assertEqual(posixpath.commonpath(workspace_modules()), "github.com/ashtonian/pkg")
        self.assertIn("  GOPRIVATE: github.com/ashtonian/pkg\n", workflow_env(CI))
        # Every job inherits the workflow's env. Nothing sets it again, for a
        # job, a step or a later step's environment, in a workflow or an
        # action a job uses; nothing sets what it implies, which would take
        # precedence over it; and nothing changes where the go command
        # fetches modules from or how it verifies them.
        settings = r"\bGO(?:PRIVATE|NOPROXY|NOSUMDB|SUMDB|PROXY|INSECURE|FLAGS)\b[:=]"
        found = {
            str(path.relative_to(ROOT)): re.findall(settings, path.read_text())
            for path in sorted([*WORKFLOWS.glob("*.yml"), *(ROOT / ".github/actions").glob("**/*.yml")])
        }
        self.assertEqual({path: names for path, names in found.items() if names}, {".github/workflows/ci.yml": ["GOPRIVATE:"]})


if __name__ == "__main__":
    unittest.main()
