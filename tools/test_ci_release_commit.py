"""A release commit's CI runs once its release is tagged. The commit raises the
repository's requirements on its own modules to the versions its release
tags, so ci.yml skips the commit's push, and release-please.yml runs ci.yml on
it after tagging. That run fetches the repository's own modules from their
tags, since the module proxy and checksum database may still answer a version
requested before its tag existed as not found."""
import json
from pathlib import Path
import posixpath
import re
import unittest

from ci_workflows import gate, job, jobs, needs

ROOT = Path(__file__).resolve().parents[1]
WORKFLOWS = ROOT / ".github/workflows"
CI = (WORKFLOWS / "ci.yml").read_text()
RELEASE = (WORKFLOWS / "release-please.yml").read_text()
CONFIG = json.loads((ROOT / "release-please-config.json").read_text())


def workflow_env(workflow):
    """The workflow-level env block's lines."""
    return workflow.split("\nenv:\n", 1)[1].split("\njobs:\n", 1)[0]


def workspace_modules():
    """The module path of each module go.work uses."""
    work = (ROOT / "go.work").read_text()
    dirs = re.findall(r"^\s+\./(\S+)$", work.split("use (", 1)[1].split(")", 1)[0], re.M)
    return [re.search(r"^module\s+(\S+)$", (ROOT / d / "go.mod").read_text(), re.M)[1] for d in dirs]


def permissions(text):
    """The permissions block directly under a workflow (indent 0) or a job (4)."""
    block = re.search(r"^( *)permissions:\n((?:\1  [a-z-]+: [a-z]+\n)+)", text, re.M)
    return dict(line.strip().split(": ") for line in block[2].splitlines())


RELEASE_COMMIT = "startsWith(github.event.head_commit.message, 'chore: release main')"


class ReleaseCommitCI(unittest.TestCase):
    def test_ci_skips_a_release_commits_push_and_nothing_else(self):
        skip = f" && (inputs.release || github.event_name != 'push' || !{RELEASE_COMMIT})"
        self.assertTrue(gate(CI, "scope").endswith(skip))
        # Skipping the scope skips the run: every other job needs it.
        for name in jobs(CI):
            if name != "scope":
                with self.subTest(job=name):
                    self.assertIn("scope", needs(CI, name))
        release = CI.split("\n      release:\n", 1)[1].split("\n    secrets:\n", 1)[0]
        self.assertIn("type: boolean", release)
        self.assertIn("default: false", release)

    def test_the_release_commits_run_is_never_replaced_by_a_newer_push(self):
        group = re.search(r"^  group: (.+)$", CI, re.M)[1]
        self.assertEqual(group, "ci-${{ github.event_name }}-${{ (github.event_name == 'workflow_dispatch' || inputs.release) && github.run_id || github.ref }}")

    def test_release_please_runs_ci_on_the_release_commit_once_it_is_tagged(self):
        on_release_commit = f"github.actor_id == '4212452' && github.event_name == 'push' && {RELEASE_COMMIT}"
        self.assertEqual(gate(RELEASE, "ci"), on_release_commit)
        # The release job creates the tags; they exist once it ends. A
        # go.work.sum release-sums finds wrong would fail ci on its checksum.
        self.assertEqual(needs(RELEASE, "ci"), ["release-please", "release-sums"])

        ci = job(RELEASE, "ci")
        self.assertIn("uses: ./.github/workflows/ci.yml", ci)
        self.assertIn("      release: true\n", ci)
        self.assertEqual(permissions(ci), permissions(CI))
        declared = re.findall(r"^      ([A-Z_]+):\n        required: true$", CI, re.M)
        self.assertTrue(declared)
        for secret in declared:
            with self.subTest(secret=secret):
                self.assertIn(f"      {secret}: ${{{{ secrets.{secret} }}}}\n", ci)

    def test_release_please_checks_the_release_commits_go_work_sum_after_tagging(self):
        # After the tags, so a wrong go.work.sum never holds them back, and
        # whatever release-please's result: on every push, by what the push
        # changed rather than its subject, and on what release-please tagged.
        self.assertEqual(gate(RELEASE, "release-sums"), "${{ !cancelled() && github.actor_id == '4212452' && github.event_name == 'push' }}")
        self.assertEqual(needs(RELEASE, "release-sums"), ["release-please"])
        sums = job(RELEASE, "release-sums")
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

    def test_a_push_publishes_the_sdk_only_after_the_release_commits_ci_passed(self):
        self.assertEqual(needs(RELEASE, "publish"), ["release-please", "ci"])
        self.assertEqual(
            gate(RELEASE, "publish"),
            "${{ !cancelled() && github.actor_id == '4212452' && (github.event_name == 'workflow_dispatch' || "
            "(needs.release-please.result == 'success' && needs.ci.result == 'success' && needs.release-please.outputs.parse_tag != '')) }}",
        )

    def test_the_release_run_fetches_the_repositorys_own_modules_from_their_tags(self):
        # GOPRIVATE implies GONOPROXY and GONOSUMDB. In the release run it is
        # the path every module of the repository's workspace is below, and
        # nothing else, so every other module still goes through the module
        # proxy and checksum database; in any other run it is empty.
        self.assertEqual(posixpath.commonpath(workspace_modules()), "github.com/ashtonian/pkg")
        self.assertIn("  GOPRIVATE: ${{ inputs.release && 'github.com/ashtonian/pkg' || '' }}\n", workflow_env(CI))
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

    def test_a_release_commit_is_the_merge_of_the_release_pull_request(self):
        # The merge's subject starts with the release pull request's title,
        # which release-please renders from its default pattern for the
        # branch the workflows run on; release-commit.test.mjs renders it.
        self.assertFalse(CONFIG["separate-pull-requests"])
        self.assertNotIn("group-pull-request-title-pattern", CONFIG)
        self.assertIn("branches: [main]", RELEASE.split("\njobs:\n", 1)[0])


if __name__ == "__main__":
    unittest.main()
