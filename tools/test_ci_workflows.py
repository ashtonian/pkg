"""The workflows pass actionlint. make lint runs it over .github/workflows at
the version the Makefile pins, and CI's lint job, which runs make lint, runs on
every workflow change. A workflow that runs only on main, which no pull request
starts, is checked on the pull request that changes it."""
from pathlib import Path
import re
import unittest

import make_dry_run
from test_ci_release_checks import SCOPE_JOBS, job, scope_input

ROOT = Path(__file__).resolve().parents[1]
MAKEFILE = (ROOT / "Makefile").read_text()
PIN = re.compile(r"^ACTIONLINT := go run github\.com/rhysd/actionlint/cmd/actionlint@v\d+\.\d+\.\d+ -shellcheck= -pyflakes=$", re.M)


class Actionlint(unittest.TestCase):
    def test_it_is_pinned_with_the_hosts_linters_off(self):
        self.assertRegex(MAKEFILE, PIN)

    def test_make_lint_runs_it_over_every_workflow(self):
        command = PIN.search(MAKEFILE)[0].split(" := ", 1)[1]
        commands = make_dry_run.dry_run("lint").splitlines()
        # No file arguments: actionlint reads every workflow in .github/workflows.
        self.assertIn(command, commands)
        self.assertEqual(make_dry_run.dry_run("lint-workflows").splitlines(), [command])

    def test_the_lint_job_runs_it_on_every_workflow_change(self):
        self.assertIn("make lint\n", job("lint"))
        self.assertIn("lint", SCOPE_JOBS)
        self.assertIn(".github/**", scope_input("shared").split("\n"))


if __name__ == "__main__":
    unittest.main()
