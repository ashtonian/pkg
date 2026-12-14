"""Every quarry test that runs code concurrently runs under race on pull requests.

Quarry's one goroutine of its own is the catalog check's read, whose tests carry
the tag; another test that starts a read waits for it as one caller does, so
beyond a race in the read, which the tagged tests exercise, only tests that
start goroutines or call t.Parallel can fail under the race detector. Pull
requests run quarry's unit tests without race, then `make test-quarry-race`:
race over the files the concurrency build tag selects. The integration lane always runs under race.
A unit-only file with concurrent tests and no concurrency tag would be raced
only by the nightly run. quarry's provider modules (QUARRY_MODULES) run in those
targets beside quarry. The other modules nested in quarry (the client and the
server example) are not part of that build: their own targets always run under
race.
"""
from pathlib import Path
import re
import subprocess
import unittest

import make_dry_run
from test_ci_release_checks import make_list

ROOT = Path(__file__).resolve().parents[1]
RACE_LANE_TAG = "concurrency"
# Tags of the lanes pull requests run under race.
RACED_LANES = ({RACE_LANE_TAG}, {"integration"})
CONCURRENT = re.compile(r"\.Parallel\(\)|\.Go\(|\bgo\s+(?:func\b|[A-Za-z_][\w.]*\()")
BUILD_LINE = re.compile(r"^//go:build (.+)$", re.M)
TOKEN = re.compile(r"\s*(\(|\)|&&|\|\||!|[A-Za-z_][\w.]*)")
OPERATORS = {"(": "(", ")": ")", "&&": " and ", "||": " or ", "!": " not "}


def selected(constraint, tags):
    """Whether a //go:build expression holds for tags; other tags are unset."""
    words, rest = [], constraint.strip()
    while rest:
        match = TOKEN.match(rest)
        if not match:
            raise ValueError(f"unparsed build constraint: {constraint!r}")
        token = match.group(1)
        words.append(OPERATORS.get(token) or str(token in tags))
        rest = rest[match.end():].strip()
    # Only True, False, and, or, not and parentheses reach eval.
    return eval("".join(words), {"__builtins__": {}})


def runs_concurrently(source):
    code = (line for line in source.splitlines() if not line.lstrip().startswith("//"))
    return any(CONCURRENT.search(line) for line in code)


def raced_on_pull_requests(source):
    build = BUILD_LINE.search(source)
    return build is None or any(selected(build.group(1), tags) for tags in RACED_LANES)


def tracked(pattern):
    out = subprocess.check_output(["git", "-C", str(ROOT), "ls-files", "-z", "--", pattern], timeout=30)
    return [ROOT / name for name in out.decode().split("\0") if name]


def nested_modules():
    """The directories of the modules nested in quarry's."""
    return [path.parent for path in tracked("quarry/*/go.mod")]


def quarry_test_files():
    """The test files quarry's targets build: quarry's and its provider modules'."""
    lane = {ROOT / module for module in make_list("QUARRY_MODULES")}
    apart = [m for m in nested_modules() if m not in lane]
    return [path for path in tracked("quarry/*_test.go") if not any(path.is_relative_to(m) for m in apart)]


class ParseRaceLane(unittest.TestCase):
    def test_concurrent_unit_tests_carry_the_race_lane_tag(self):
        files = quarry_test_files()
        self.assertTrue(files)
        missing = [str(path.relative_to(ROOT)) for path in files
                   if runs_concurrently(path.read_text()) and not raced_on_pull_requests(path.read_text())]
        self.assertEqual(missing, [], f"add `|| {RACE_LANE_TAG}` to their //go:build lines")

    def test_nested_modules_race_every_test(self):
        targets = {"quarry/client": "test-quarry-client", "quarry/client/quarryclient": "test-quarry-client",
                   "quarry/examples/server": "quarry-server-example-check", "quarry/examples/sqlc": "quarry-sqlc-example-check"}
        targets |= {module: "test-quarry-race-all" for module in make_list("QUARRY_MODULES") if module != "quarry"}
        nested = sorted(str(path.relative_to(ROOT)) for path in nested_modules())
        self.assertEqual(nested, sorted(targets), "name the target that tests each nested module")
        for module, target in targets.items():
            with self.subTest(module=module):
                self.assertIn("-race", make_dry_run.dry_run(target, timeout=30, PACKAGES="all").split())

    def test_the_race_target_builds_the_tagged_files(self):
        recipe = make_dry_run.dry_run("test-quarry-race", timeout=30, PACKAGES="all").split()
        self.assertIn("-race", recipe)
        self.assertIn(f"-tags={RACE_LANE_TAG}", recipe)

    def test_concurrency_is_found_in_code_not_comments(self):
        for source, want in {
            "wg.Go(func() {": True,
            "\tgo func() { done <- run() }()": True,
            "\tgo worker(ctx)": True,
            "\tt.Parallel()": True,
            "\t// wg.Go and t.Parallel() are not used here": False,
            "\tcategory := \"go fish\"": False,
        }.items():
            with self.subTest(source=source):
                self.assertEqual(runs_concurrently(source), want)

    def test_build_constraints(self):
        for constraint, tags, want in (
            ("unit", {"concurrency"}, False),
            ("unit || concurrency", {"concurrency"}, True),
            ("unit || integration", {"integration"}, True),
            ("unit && !race", {"unit"}, True),
            ("(unit || concurrency) && linux", {"concurrency"}, False),
        ):
            with self.subTest(constraint=constraint, tags=tags):
                self.assertEqual(selected(constraint, tags), want)
        self.assertTrue(raced_on_pull_requests("package quarry_test\n"))
        self.assertFalse(raced_on_pull_requests("//go:build unit\n\npackage quarry_test\n"))
        with self.assertRaises(ValueError):
            selected("unit + concurrency", {"unit"})


if __name__ == "__main__":
    unittest.main()
