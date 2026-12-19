"""Every push to main runs one pipeline, release-please.yml: its release-please
job tags what the push released, one run's job at a time, then its ci job runs
ci.yml on the push. A commit's go.mod files can require the versions its
release tags, so no CI on main runs before the tags exist, and none knows a
release commit by its subject. ci.yml runs on pull requests itself, and every
run fetches the repository's own modules from their tags, since the module
proxy and checksum database may still answer a version requested before its
tag existed as not found."""
from pathlib import Path
import posixpath
import re
import unittest

from ci_workflows import job, jobs, needs
from test_ci_release_checks import scope_input

ROOT = Path(__file__).resolve().parents[1]
WORKFLOWS = ROOT / ".github/workflows"
CI = (WORKFLOWS / "ci.yml").read_text()
RELEASE = (WORKFLOWS / "release-please.yml").read_text()
RELEASE_PR = (WORKFLOWS / "release-pr.yml").read_text()
ACTIONLINT = (ROOT / ".github/actionlint.yaml").read_text()
ACTION = re.compile(r"uses: ashtonian/go-ci-actions/release-please@(\S+ # v\S+)\n        with:\n((?:          .+\n?)+)")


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


def release_tool(text):
    """The inputs of a job's one release-please action step."""
    found = ACTION.findall(text)
    if len(found) != 1:
        raise AssertionError(f"{len(found)} release-please steps; one is expected")
    return dict(line.strip().split(": ", 1) for line in found[0][1].splitlines())


class ReleaseTools(unittest.TestCase):
    """The release-please action's steps, in every workflow."""

    def test_every_workflow_pins_one_commit(self):
        # make release-tools takes the commit from release-please.yml, so the
        # checks run locally are the workflows'.
        pins = {pin for path in WORKFLOWS.glob("*.yml") for pin, _ in ACTION.findall(path.read_text())}
        self.assertEqual(len(pins), 1, pins)
        self.assertRegex(pins.pop(), r"^[0-9a-f]{40} # v\d+\.\d+\.\d+$")

    def test_no_release_tool_runs_on_a_checkout_that_kept_its_credentials(self):
        for path in sorted(WORKFLOWS.glob("*.yml")):
            text = path.read_text()
            with self.subTest(workflow=path.name):
                self.assertEqual(text.count("uses: actions/checkout@"), text.count("persist-credentials: false"))


class OnePushPipeline(unittest.TestCase):
    def test_ci_runs_on_pull_requests_and_main_only_through_the_pipeline(self):
        self.assertEqual(triggers(CI), ["pull_request", "workflow_dispatch", "workflow_call"])
        self.assertEqual(triggers(RELEASE), ["push"])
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
        # It builds the release PR, then checks the build is release-please's,
        # with the account release-please's commits are authored by.
        self.assertEqual(release_tool(release_pr), {
            "command": "release-pr",
            "token": "${{ secrets.RELEASE_PLEASE_TOKEN || github.token }}",
            "release-please-author": "${{ vars.RELEASE_PLEASE_AUTHOR }}",
        })
        # The pipeline only tags, with the same token.
        self.assertEqual(release_tool(job(RELEASE, "release-please")),
                         {"command": "release", "token": "${{ secrets.RELEASE_PLEASE_TOKEN || github.token }}"})

    def test_every_push_runs_ci_once_its_releases_are_tagged(self):
        # The release job creates the tags; a go.work.sum release-sums finds
        # wrong would fail every build on its checksum. test_ci_job_gates.py
        # runs the gate.
        self.assertEqual(set(jobs(RELEASE)), {"release-please", "release-sums", "ci"})
        self.assertEqual(needs(RELEASE, "ci"), ["release-please", "release-sums"])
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
        # cancel one, and with it its push's ci.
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

    def test_a_dispatched_ci_is_never_replaced_by_a_newer_one(self):
        group = re.search(r"^  group: (.+)$", CI, re.M)[1]
        self.assertEqual(group, "ci-${{ github.event_name }}-${{ github.event_name == 'workflow_dispatch' && github.run_id || github.ref }}")
        self.assertEqual(re.search(r"^  cancel-in-progress: (.+)$", CI, re.M)[1], "${{ github.event_name == 'pull_request' }}")

    def test_a_newer_push_replaces_no_job_of_the_pipeline_but_ci(self):
        # A replaced job leaves its run cancelled, no base for later pushes.
        # Every job-level group keeps its waiting jobs, and ci's, the called
        # workflow's group, replaces a push's ci that is still waiting.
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
        self.assertIn("      release-shas: ${{ steps.release.outputs.release-shas }}\n", job(RELEASE, "release-please"))
        self.assertIn("          fetch-depth: 0\n", sums)
        self.assertEqual(release_tool(sums), {
            "command": "check-release-sums",
            "release-shas": "${{ needs.release-please.outputs.release-shas }}",
        })

    def test_the_sdk_checks_live_in_the_composite_action(self):
        action = (ROOT / ".github/actions/quarry-sdk-checks/action.yml").read_text()
        self.assertRegex(job(CI, "quarry-sdk"), r"(?m)^      - uses: \./\.github/actions/quarry-sdk-checks$")
        # Both Node.js legs, in order, and nothing that needs Go.
        floor, lts = action.split("        node-version: 'lts/*'\n", 1)
        self.assertIn("        node-version: '22.13.0'\n", floor)
        for goal in ("test-quarry-sdk", "quarry-sdk-registry-check", "quarry-sdk-release-check"):
            with self.subTest(leg="floor", goal=goal):
                self.assertIn(f'make -C "${{{{ inputs.root }}}}" {goal}\n', floor)
        self.assertIn("      run: pnpm test\n", lts)
        self.assertIn('make -C "${{ inputs.root }}" quarry-sdk-release-check\n', lts)
        self.assertNotRegex(action, r"\bgo (test|build|vet|run)\b|setup-go")
        self.assertNotIn("test-quarry-sdk", CI)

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
