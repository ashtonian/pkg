"""The release-notes workflow reads the commits a pull request brings to main,
and the commit override in its description, as release-please will: its
commits job for what the release notes would lose, its api job for a released
module's API or quarry's ledgers taken back without the release saying so. Both
read the pull request, so they run on pull requests alone, in a workflow of
their own: a push to main has no pull request to check, so ci.yml's scope never
selects them and a merge push neither reuses nor requires them; and an edit to
the description, which can change the override, reruns them without rerunning
or cancelling CI."""
from pathlib import Path
import re
import unittest

import ci_release_checks as ci

ROOT = Path(__file__).resolve().parents[1]
WORKFLOWS = ROOT / ".github/workflows"
CHECK = "tools/release-please/check-commits.mjs"
STABILITY = "tools/release-please/check-stability.mjs"
NOTES = (WORKFLOWS / "release-notes.yml").read_text()
CI = (WORKFLOWS / "ci.yml").read_text()


def gate(workflow, job):
    """A job's if, unquoted: a double-quoted one holds no escapes."""
    return re.search(r'^    if: "?(.+?)"?$', workflow.split(f"\n  {job}:\n", 1)[1], re.M)[1]


def job(name):
    """A release-notes job's text, up to the next job."""
    rest = NOTES.split(f"\n  {name}:\n", 1)[1]
    return re.split(r"\n  (?=[\w-]+:\n)", rest, maxsplit=1)[0]


class ReleaseNotesCheck(unittest.TestCase):
    def test_it_runs_on_pull_requests_and_description_edits_only(self):
        triggers = NOTES.split("\non:\n", 1)[1].split("\n\n", 1)[0]
        self.assertEqual(triggers, "  pull_request:\n    types: [opened, synchronize, reopened, edited]")

    def test_it_is_no_ci_job_acceptance_records(self):
        for path in sorted(WORKFLOWS.glob("*.yml")):
            for check in (CHECK, STABILITY):
                with self.subTest(workflow=path.name, check=check):
                    self.assertEqual(check in path.read_text(), path.name == "release-notes.yml")
        self.assertNotIn("commits", ci.JOBS)
        self.assertNotIn("api", ci.JOBS)
        self.assertNotIn("release-notes.yml", CI)

    def test_it_checks_the_pull_requests_whole_range_for_the_owner(self):
        # The pull requests ci's scope runs for.
        self.assertEqual(gate(NOTES, "commits"), gate(CI, "scope"))
        self.assertIn("fetch-depth: 0", NOTES)
        self.assertIn("uses: ./.github/actions/release-please-tool", NOTES)
        self.assertIn('--base "origin/$BASE_REF" --head "$HEAD_SHA" --body-file "$RUNNER_TEMP/description.md"', NOTES)
        for line in ("BASE_REF: ${{ github.base_ref }}", "HEAD_SHA: ${{ github.event.pull_request.head.sha }}",
                     "DESCRIPTION: ${{ github.event.pull_request.body }}"):
            with self.subTest(line=line):
                self.assertIn(line, NOTES)

    def test_its_tests_run_with_the_release_please_check(self):
        self.assertEqual(ci.release_checks(["tools/release-please/commit-messages.mjs"]), ["release-please-check"])
        self.assertEqual(ci.release_checks(["tools/release-please/check-commits.mjs"]), ["release-please-check"])
        self.assertEqual(ci.release_checks(["tools/release-please/stability.mjs"]), ["release-please-check"])
        self.assertEqual(ci.release_checks([STABILITY]), ["release-please-check"])

    def test_the_api_job_compares_against_the_release_tags_as_release_please_reads_the_pull_request(self):
        api = job("api")
        self.assertEqual(gate(NOTES, "api"), gate(CI, "scope"))
        # The merge base, the release tags and every commit the pull request brings.
        self.assertIn("fetch-depth: 0", api)
        self.assertIn("uses: ashtonian/go-ci-actions@", api)
        self.assertIn("uses: ./.github/actions/release-please-tool", api)
        self.assertIn('--base "origin/$BASE_REF" --head "$HEAD_SHA" --title "$TITLE" --number "$NUMBER" '
                      '--body-file "$RUNNER_TEMP/description.md"', api)
        for line in ("BASE_REF: ${{ github.base_ref }}", "HEAD_SHA: ${{ github.event.pull_request.head.sha }}",
                     "TITLE: ${{ github.event.pull_request.title }}", "NUMBER: ${{ github.event.pull_request.number }}",
                     "DESCRIPTION: ${{ github.event.pull_request.body }}"):
            with self.subTest(line=line):
                self.assertIn(line, api)
        # An expression in run: would put the title into the script itself.
        run = api.split("run: |", 1)[1]
        self.assertNotIn("${{", run)


if __name__ == "__main__":
    unittest.main()
