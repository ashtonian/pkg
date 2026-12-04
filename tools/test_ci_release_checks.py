"""Release checks follow the module trees a change touches, and the scope's
configuration in ci.yml stays in step with the Makefile and the tests."""
import contextlib
import io
import json
import os
from pathlib import Path, PurePosixPath
import re
import subprocess
import tempfile
import unittest
from unittest.mock import patch

import ci_release_checks as ci
import make_dry_run

ROOT = Path(__file__).resolve().parents[1]
WORKFLOW = (ROOT / ".github/workflows/ci.yml").read_text()
NIGHTLY = (ROOT / ".github/workflows/nightly.yml").read_text()
MAKEFILE = (ROOT / "Makefile").read_text()
MODULE_PATH = "github.com/ashtonian/pkg"


def job(name):
    """The text of one ci.yml job."""
    return re.split(r"\n  (?=[a-z-]+:\n)", WORKFLOW.split(f"\n  {name}:\n", 1)[1], maxsplit=1)[0]


def scope_input(name):
    """A scope step input: a block scalar's lines, or a plain scalar."""
    step = job("scope").split("uses: ashtonian/go-ci-actions/scope@", 1)[1]
    match = re.search(rf"^          {name}: (.*)$", step, re.M)
    if match[1] != "|":
        return match[1]
    lines = []
    for line in step[match.end() + 1:].split("\n"):
        if not line.startswith("            "):
            break
        lines.append(line.strip())
    return "\n".join(lines)


def make_list(name):
    words = MAKEFILE.split(f"\n{name} := ", 1)[1].split("\n", 1)[0].split()
    return [w for v in words for w in (make_list(v[2:-1]) if v.startswith("$(") else [v])]


def glob(pattern):
    """go-ci-actions scope's glob: ** as a whole segment spans directories."""
    parts = pattern.split("/")
    source = "".join(("(?:[^/]+/)*" if i < len(parts) - 1 else ".*") if part == "**"
                     else re.escape(part).replace(r"\*", "[^/]*").replace(r"\?", "[^/]") + ("/" if i < len(parts) - 1 else "")
                     for i, part in enumerate(parts))
    return re.compile(f"^{source}$")


def selects(globs, path):
    """Whether a scope path list selects path: a glob matches it and no "!" glob does."""
    excluded = [g[1:] for g in globs if g.startswith("!")]
    included = [g for g in globs if not g.startswith("!")]
    return any(glob(g).match(path) for g in included) and not any(glob(g).match(path) for g in excluded)


def ignored(path):
    return any(glob(pattern).match(path) for pattern in scope_input("go-ignore").split("\n"))


def tracked_dirs(name):
    """The directories holding a tracked file of this name, outside those
    doccheck's walk skips (tools/doccheck/check.go skipDir): test fixtures,
    vendored code, node_modules, and hidden or _-prefixed directories."""
    tracked = subprocess.check_output(["git", "ls-files", "-z", "--", f"*{name}"], cwd=ROOT).decode().split("\0")
    dirs = [PurePosixPath(p).parent for p in tracked if PurePosixPath(p).name == name]
    skipped = ("testdata", "vendor", "node_modules")
    return [d for d in dirs if not any(part in skipped or part[0] in "._" for part in d.parts)]


SCOPE_JOBS = json.loads(scope_input("jobs"))
OWNERS = json.loads(scope_input("go-owners"))


class ReleaseChecks(unittest.TestCase):
    def test_archive_examples_remain_required_for_prose(self):
        self.assertEqual(ci.release_checks(["quarry/docs/queries.md"]), ["quarry-release-check", "docs-check"])
        modules = job("modules")
        self.assertIn("contains(needs.scope.outputs.jobs, '\"modules\"')", modules)
        self.assertIn("needs.scope.outputs.checks", modules)
        self.assertIn('make "${checks[@]}"', modules)
        for check in ci.CHECKS:
            with self.subTest(check=check):
                self.assertIn(f"\n{check}:", MAKEFILE)
        listed = MAKEFILE.split("\nRELEASE_CHECKS := ", 1)[1].split("\n", 1)[0].split()
        self.assertEqual(listed, [c for c in ci.CHECKS if c.endswith("-release-check")])

    def test_release_checks_follow_the_changed_modules(self):
        cases = {
            ("quarry/internal/dialect/dialect.go",): ["quarry-release-check", "docs-check"],
            ("quarry/sdk/ts/src/client.ts", "quarry/README.md"): ["quarry-release-check", "docs-check"],
            # quarry/client is a module of its own, which quarry and the
            # resource client require at the version they release at: their
            # checks archive it beside their own.
            ("quarry/client/page.go",): ["quarry-release-check", "quarry-client-release-check", "quarryclient-release-check",
                                         "docs-check"],
            ("tools/check-quarry-client-release.sh",): ["quarry-client-release-check"],
            # The resource client is a module of its own, nested in the
            # client's, requiring the client's release.
            ("quarry/client/quarryclient/client.go",): ["quarryclient-release-check", "docs-check"],
            ("tools/check-quarryclient-release.sh",): ["quarryclient-release-check"],
            ("quarry/testdata/client_requests.json",): ["quarry-release-check", "docs-check"],
            ("httpx/codec/proto/codec.go",): ["httpx-release-check", "docs-check"],
            ("tools/check-httpx-release.sh",): ["httpx-release-check"],
            ("state/store.go", "onepassword/client.go"): ["native-release-check", "docs-check"],
            ("config/watch.go",): ["config-release-check", "cookbook-check", "docs-check"],
            ("config/kongprovider/load.go",): ["kongprovider-release-check", "cookbook-check", "docs-check"],
            ("config/examples/cookbook/main.go",): ["cookbook-check", "docs-check"],
            # The examples' checks run in a job of their own (quarry-example).
            ("quarry/examples/server/server.go", "quarry/examples/server/go.mod"): ["docs-check"],
            ("quarry/examples/sqlc/fleet/fleet.go", "quarry/examples/sqlc/go.mod"): ["docs-check"],
            ("gitx/merge.go", "jsonvalue/value.go"): ["gitx-release-check", "jsonvalue-release-check", "docs-check"],
            ("tools/doccheck/check.go",): ["docs-check"],
            ("httpx/examples/gin/main.go",): ["httpx-release-check", "docs-check"],
            ("tools/release-please/first-parent.mjs",): ["release-please-check"],
            ("tools/check-pnpm.mjs", "tools/check-pnpm.test.mjs"): ["release-please-check"],
            ("tools/check-quarry-sdk-release.sh",): [],
            ("CONTRIBUTING.md", "README.md"): [],
            (): [],
        }
        for paths, want in cases.items():
            with self.subTest(paths=paths):
                self.assertEqual(ci.release_checks(list(paths)), want)

    def test_the_documentation_check_reads_every_module(self):
        # doccheck reads every go.mod's module outside the directories it
        # skips, in the workspace or not; a change to any of them runs it.
        modules = tracked_dirs("go.mod")
        for module in modules:
            with self.subTest(module=module):
                self.assertTrue(ci.reads("docs-check", f"{module}/README.md"))
        for tree in ci.CHECKS["docs-check"]:
            if tree in ci.LINT_CONFIG:
                continue
            with self.subTest(tree=tree):
                self.assertTrue(any(f"{m}/".startswith(tree) for m in modules), f"{tree} holds no module")

    def test_shared_unknown_or_unavailable_inputs_run_every_release_check(self):
        every = list(ci.CHECKS)
        for path in ("Makefile", "go.work", ".github/workflows/ci.yml", "tools/ci_release_checks.py",
                     "tools/modarchive/main.go", ".release-please-manifest.json", "new-module/go.mod"):
            with self.subTest(path=path):
                self.assertEqual(ci.release_checks(["quarry/list.go", path]), every)
        self.assertEqual(ci.release_checks(None), every)


    def test_lint_configuration_runs_every_lint(self):
        # Every package's lint, the cookbook's with it (the scope selects lint
        # by its own paths, so "all"), and the checks that lint the modules
        # kept out of the workspace: tool-check, docs-check and quarry-example.
        paths = [".lint-overlay.json", ".lint-toolchain.lock.json", "tools/lint-toolchain"]
        self.assertCountEqual(ci.LINT_CONFIG, paths)
        self.assertCountEqual(SCOPE_JOBS["lint"]["paths"], paths)
        for path in paths:
            with self.subTest(path=path):
                self.assertTrue(ignored(path))
                self.assertTrue(selects(SCOPE_JOBS["quarry-example"], path))
                jobs, checks = ci.plan(["modules", "lint", "quarry-example"], [path])
                self.assertEqual((jobs, checks), (["quarry-example", "modules", "lint"], ["tool-check", "docs-check"]))
                self.assertTrue(ci.lints_cookbook(checks, {"lint": "all"}))
        # new-from-merge-base needs main's history in the lint job's checkout.
        self.assertIn("fetch-depth: 0", job("lint"))

    def test_the_modules_kept_out_of_the_workspace_lint_every_issue(self):
        # Their jobs fetch no merge base, so each target reports every issue.
        every = "GOLANGCI_LINT_EVERY := GOTOOLCHAIN=go1.27.4 $(LINT_TOOLCHAIN) run --new-from-merge-base=\n"
        self.assertIn(every, MAKEFILE)
        for target, module, tags in (("lint-cookbook", "$(COOKBOOK)", ""),
                                     ("quarry-server-example-check", "$(QUARRY_EXAMPLE)", " --build-tags=unit,integration"),
                                     ("quarry-sqlc-example-check", "$(QUARRY_SQLC_EXAMPLE)", " --build-tags=integration"),
                                     ("tool-check", "tools/modarchive", ""), ("docs-check", "tools/doccheck", "")):
            with self.subTest(target=target):
                recipe = re.split(rf"\n{target}:[^\n]*\n\t", MAKEFILE, maxsplit=1)[1].split("\n", 1)[0]
                self.assertTrue(recipe.startswith(f"cd {module} && "), recipe)
                self.assertIn(f" && GOWORK=off $(GOLANGCI_LINT_EVERY){tags} ./...", recipe)
        # Each job that runs them installs the pinned toolchain first, so a
        # failed download fails a step of its own, from the lock's release.
        lock = json.loads((ROOT / ".lint-toolchain.lock.json").read_text())
        pin = job("lint").split("uses: ashtonian/golangci-lint@", 1)[1].split("\n", 1)[0]
        self.assertTrue(pin.endswith(f" # {lock['version']}"), pin)
        for name in ("modules", "quarry-example"):
            with self.subTest(job=name):
                self.assertIn(f"uses: ashtonian/golangci-lint@{pin}\n", job(name))


class Plan(unittest.TestCase):
    def test_the_modules_job_runs_only_with_a_release_check(self):
        self.assertEqual(ci.plan(["test", "modules"], ["CONTRIBUTING.md"]), (["test"], []))
        self.assertEqual(ci.plan(["test", "modules"], ["quarry/list.go"]), (["test", "modules"], ["quarry-release-check", "docs-check"]))

    def test_the_cookbook_lints_whenever_its_check_runs(self):
        self.assertEqual(ci.plan(["modules"], ["config/examples/cookbook/main.go"]),
                         (["modules", "lint"], ["cookbook-check", "docs-check"]))

    def test_a_full_run_makes_every_check(self):
        jobs, checks = ci.plan(list(ci.JOBS), None)
        self.assertEqual((jobs, checks), (list(ci.JOBS), list(ci.CHECKS)))

    def test_an_unknown_job_fails(self):
        with self.assertRaises(ValueError):
            ci.plan(["deploy"], [])

    def test_main_reads_the_scope_and_writes_jobs_for_acceptance(self):
        quarry = f"{MODULE_PATH}/quarry/filter"
        with tempfile.TemporaryDirectory() as directory:
            files, parent_files, output = Path(directory, "files"), Path(directory, "parent"), Path(directory, "output")
            files.write_text("quarry/filter/sql.go\nhttpx/client.go\n")
            parent_files.write_text("quarry/filter/sql.go\n")
            env = {"SCOPE_JOBS": '["test","quarry-benchmarks","modules"]', "SCOPE_FULL": "false",
                   "SCOPE_FILES": str(files), "GITHUB_OUTPUT": str(output),
                   "SCOPE_SELECTIONS": json.dumps({"test": [quarry, f"{MODULE_PATH}/httpx"], "quarry-benchmarks": [quarry],
                                                   "modules": "all"}),
                   "SCOPE_PARENT_SELECTIONS": json.dumps({"test": [quarry], "quarry-benchmarks": [quarry], "modules": "all"}),
                   "SCOPE_PARENT_FILES": str(parent_files)}
            with patch.dict(os.environ, env, clear=True), contextlib.redirect_stdout(io.StringIO()):
                ci.main()
            values = dict(line.split("=", 1) for line in output.read_text().splitlines())
            self.assertEqual(json.loads(values["jobs"]), ["test", "modules", "quarry-benchmarks"])
            self.assertEqual(json.loads(values["required"]), ["test", "modules"])
            self.assertEqual(values["checks"], "httpx-release-check quarry-release-check docs-check")
            self.assertEqual(values["lint-cookbook"], "false")
            self.assertEqual(json.loads(values["selections"])["modules"], ["httpx-release-check", "quarry-release-check", "docs-check"])
            # The pull request's run, measured from the merge's first parent,
            # made only quarry's release check: it does not cover this push's.
            self.assertEqual(json.loads(values["parent-selections"]),
                             {"test": [quarry], "modules": ["quarry-release-check", "docs-check"], "quarry-benchmarks": [quarry]})
            for full, listing in (("true", str(files)), ("false", "")):
                with self.subTest(full=full, listing=listing):
                    self.assertIsNone(ci.changed_paths({"SCOPE_FULL": full, "SCOPE_FILES": listing}))

    def test_without_a_parent_measurement_main_writes_no_parent_selections(self):
        with tempfile.TemporaryDirectory() as directory:
            output = Path(directory, "output")
            env = {"SCOPE_JOBS": '["modules"]', "SCOPE_FULL": "true", "SCOPE_FILES": "",
                   "SCOPE_SELECTIONS": '{"modules":"all"}', "GITHUB_OUTPUT": str(output)}
            with patch.dict(os.environ, env, clear=True), contextlib.redirect_stdout(io.StringIO()):
                ci.main()
            values = dict(line.split("=", 1) for line in output.read_text().splitlines())
            self.assertEqual(values["parent-selections"], "")
            self.assertEqual(json.loads(values["selections"]), {"modules": list(ci.CHECKS), "lint": ["cookbook-check"]})


class Selections(unittest.TestCase):
    """What each job checks, for acceptance to compare a push with its pull request."""

    def test_the_modules_job_checks_its_release_checks(self):
        jobs, checks, chosen = ci.measure(["test", "modules"], ["gitx/merge.go"], {"test": ["x"], "modules": "all"})
        self.assertEqual(chosen, {"test": ["x"], "modules": ["gitx-release-check", "docs-check"]})

    def test_lint_holds_the_cookbook_when_it_lints_it(self):
        _, _, chosen = ci.measure(["modules"], ["config/examples/cookbook/main.go"], {"modules": "all"})
        self.assertEqual(chosen["lint"], ["cookbook-check"])
        _, _, chosen = ci.measure(["lint", "modules"], ["config/watch.go"], {"lint": ["c"], "modules": "all"})
        self.assertEqual(chosen["lint"], ["c", "cookbook-check"])
        _, _, chosen = ci.measure(["lint"], ["httpx/client.go"], {"lint": ["h"]})
        self.assertEqual(chosen["lint"], ["h"])

    def test_lint_of_every_package_lints_the_cookbook_too(self):
        # A go.mod change outside config reaches every package but no cookbook
        # check: lint's "all" must still hold the cookbook it then lints.
        _, checks, chosen = ci.measure(["lint", "modules"], ["httpx/go.mod"], {"lint": "all", "modules": "all"})
        self.assertNotIn("cookbook-check", checks)
        self.assertTrue(ci.lints_cookbook(checks, {"lint": "all"}))
        self.assertEqual(chosen["lint"], "all")


class Scope(unittest.TestCase):
    """ci.yml's scope configuration."""

    def test_scope_names_every_job_and_each_job_follows_it(self):
        self.assertEqual(list(SCOPE_JOBS), [j for j in SCOPE_JOBS if j in ci.JOBS])
        self.assertEqual(set(SCOPE_JOBS), set(ci.JOBS))
        for name in ci.VALIDATION_JOBS:
            with self.subTest(job=name):
                self.assertIn(f"contains(needs.scope.outputs.jobs, '\"{name}\"')", job(name))
        self.assertIn("contains(needs.scope.outputs.selected, '\"quarry-benchmarks\"')", job("quarry-benchmarks"))
        self.assertIn("needs: [" + ", ".join(("scope",) + ci.VALIDATION_JOBS) + "]", job("accepted"))
        scope = job("scope")
        for line in ("base: ${{ steps.scope.outputs.base }}", "required: ${{ steps.checks.outputs.required }}",
                     "selections: ${{ steps.checks.outputs.selections }}",
                     "parent-selections: ${{ steps.checks.outputs.parent-selections }}",
                     "SCOPE_SELECTIONS: ${{ steps.scope.outputs.selections }}",
                     "SCOPE_PARENT_SELECTIONS: ${{ steps.scope.outputs.parent-selections }}",
                     "SCOPE_PARENT_FILES: ${{ steps.scope.outputs.parent-files }}"):
            with self.subTest(line=line):
                self.assertIn(line, scope)
        self.assertIn("if: needs.scope.outputs.lint-cookbook == 'true'", job("lint"))

    def test_job_packages_are_the_makefile_modules(self):
        def patterns(modules):
            return [f"./{module}/..." for module in modules]
        self.assertEqual(SCOPE_JOBS["test-darwin"]["go"], patterns(make_list("NATIVE_MODULES") + make_list("CONFIG_MODULES")))
        self.assertEqual(SCOPE_JOBS["minimum-go"]["go"], patterns(make_list("HTTPX_MODULES") + ["gitx"]))
        cockroach = make_list("QUARRY_COCKROACH_MODULES")
        self.assertEqual(SCOPE_JOBS["quarry-postgres"]["go"], patterns([m for m in make_list("QUARRY_MODULES") if m not in cockroach]))
        self.assertEqual(SCOPE_JOBS["quarry-cockroach"]["go"], patterns(cockroach))
        self.assertLessEqual(set(cockroach), set(make_list("QUARRY_MODULES")))
        darwin = re.findall(r"run: make (\S+)", job("test-darwin"))
        self.assertEqual(darwin, ["test-native-unit", "test-native-integration", "test-config"])

    def test_cookbook_postgres_runs_the_recipe_on_the_makefile_server(self):
        cookbook = SCOPE_JOBS["cookbook-postgres"]
        # The settings-store recipe imports config alone of the workspace.
        self.assertEqual(cookbook["go"], ["./config"])
        for path in ("config/examples/cookbook/go.mod", "config/examples/cookbook/go.sum",
                     "config/examples/cookbook/internal/pgtest/pgtest.go",
                     "config/examples/cookbook/settingsstore/main_test.go"):
            with self.subTest(path=path):
                self.assertTrue(any(glob(p).match(path) for p in cookbook["paths"]))
        self.assertFalse(any(glob(p).match("config/examples/cookbook/vault/main.go") for p in cookbook["paths"]))
        image = MAKEFILE.split("\nCOOKBOOK_PG_IMAGE ?= ", 1)[1].split("\n", 1)[0]
        self.assertIn(f"image: {image}\n", job("cookbook-postgres"))
        self.assertIn("COOKBOOK_REQUIRE_PG: '1'", job("cookbook-postgres"))
        self.assertEqual(re.findall(r"run: make (\S+)", job("cookbook-postgres")), ["cookbook-integration"])

    def test_quarry_example_runs_its_walkthrough_on_every_makefile_server(self):
        # The example replaces Quarry, every provider, its Go client and the
        # resource client with the working tree, outside the workspace the
        # package graph loads: any file of quarry's runs it.
        globs = SCOPE_JOBS["quarry-example"]
        for path in ("quarry/examples/server/README.md", "quarry/examples/server/go.sum", "quarry/examples/sqlc/fleet/fleet.go",
                     "quarry/examples/sqlc/sql/postgres/schema.sql", "quarry/list.go",
                     "quarry/quarrypgx/open.go", "quarry/quarrycrdb/open.go", "quarry/internal/pgxconn/pool.go",
                     "quarry/docs/queries.md", "quarry/go.mod", "quarry/client/page.go", "quarry/client/quarryclient/client.go"):
            with self.subTest(path=path):
                self.assertTrue(selects(globs, path))
        self.assertFalse(selects(globs, "config/load.go"))
        example_mod = (ROOT / "quarry/examples/server/go.mod").read_text()
        for module in ("quarry/client", "quarry/client/quarryclient"):
            with self.subTest(module=module):
                self.assertIn(f"github.com/ashtonian/pkg/{module} => ../../{module.removeprefix('quarry/')}\n", example_mod)
        # quarry-example-check checks both examples, the sqlc example's
        # transaction tests on the PostgreSQL server this job starts.
        self.assertIn("\nquarry-example-check: quarry-server-example-check quarry-sqlc-example-check\n", MAKEFILE)
        # Its check runs here alone, on servers the Makefile starts, required.
        self.assertNotIn("quarry-example-check", ci.CHECKS)
        example = job("quarry-example")
        self.assertIn("QUARRY_REQUIRE_PG: '1'", example)
        self.assertIn("QUARRY_REQUIRE_COCKROACH: '1'", example)
        # Both servers are up here alone, so the tests that need both run here.
        self.assertIn('eval "$(make -s quarry-postgres-up)"\n          eval "$(make -s quarry-cockroach-up)"\n'
                      "          make quarry-example-check\n          make test-quarry-cross-server\n", example)
        self.assertIn("if: always()\n        run: make quarry-postgres-down", example)
        self.assertIn("if: always()\n        run: make quarry-cockroach-down", example)
        self.assertNotIn("services:", example)

    def test_quarry_sqlc_regenerates_with_the_pinned_sqlc_when_its_inputs_change(self):
        # The regeneration is path-filtered to what sqlc reads and writes; the
        # example's own code runs quarry-example, never this job.
        globs = SCOPE_JOBS["quarry-sqlc"]
        for path in ("quarry/examples/sqlc/sqlc.yaml", "quarry/examples/sqlc/sql/postgres/queries.sql",
                     "quarry/examples/sqlc/sql/sqlite/schema.sql", "quarry/examples/sqlc/internal/pgdb/models.go"):
            with self.subTest(path=path):
                self.assertTrue(selects(globs, path))
        for path in ("quarry/examples/sqlc/fleet/fleet.go", "quarry/examples/sqlc/README.md", "quarry/list.go"):
            with self.subTest(path=path):
                self.assertFalse(selects(globs, path))
        self.assertTrue(ignored("quarry/examples/sqlc/fleet/fleet.go"))
        self.assertEqual(re.findall(r"run: make (\S+)", job("quarry-sqlc")), ["quarry-sqlc-generate-check"])
        sqlc = MAKEFILE.split("\nSQLC := ", 1)[1].split("\n", 1)[0]
        self.assertRegex(sqlc, r"^go run github\.com/sqlc-dev/sqlc/cmd/sqlc@v[0-9]+\.[0-9]+\.[0-9]+$")
        recipe = re.split(r"\nquarry-sqlc-generate-check:[^\n]*\n\t", MAKEFILE, maxsplit=1)[1].split("\n", 1)[0]
        self.assertEqual(recipe, "cd $(QUARRY_SQLC_EXAMPLE) && $(SQLC) diff")
        self.assertNotIn("quarry-sqlc-generate-check", ci.CHECKS)

    def test_quarry_cockroach_runs_the_corpus_on_the_makefile_server(self):
        cockroach = job("quarry-cockroach")
        self.assertIn("QUARRY_REQUIRE_COCKROACH: '1'", cockroach)
        self.assertIn('eval "$(make -s quarry-cockroach-up)"\n          make test-quarry-cockroach\n', cockroach)
        self.assertEqual(re.findall(r"run: make (\S+)", cockroach), ["quarry-cockroach-down"])
        self.assertIn("if: always()\n        run: make quarry-cockroach-down", cockroach)
        # The server CI runs is the one the Makefile pins by digest.
        image = MAKEFILE.split("\nQUARRY_CRDB_IMAGE ?= ", 1)[1].split("\n", 1)[0]
        self.assertRegex(image, r"^cockroachdb/cockroach:v[0-9.]+@sha256:[0-9a-f]{64}$")
        self.assertNotIn("cockroachdb/cockroach", WORKFLOW)

    def test_go_jobs_cover_what_the_change_reaches(self):
        for name in ("test", "test-darwin", "quarry-postgres", "quarry-cockroach", "lint"):
            with self.subTest(job=name):
                self.assertIn(f"PACKAGES: ${{{{ contains(needs.scope.outputs.wide-jobs, '\"{name}\"') && 'all' "
                              "|| needs.scope.outputs.go-args }}", job(name))
        recipes = [line for line in MAKEFILE.splitlines() if line.startswith("\t")]
        self.assertEqual([line for line in recipes if re.match(r"\tgo (test|vet|run)", line)], [])

    def test_the_listing_sees_every_file_ci_compiles(self):
        lanes = set(re.findall(r"-tags=(\w+(?:,\w+)*)", MAKEFILE + WORKFLOW)) | {"-"}
        self.assertLessEqual(lanes, set(scope_input("go-tags").split("\n")))
        builds = scope_input("go-builds").split("\n")
        self.assertEqual(builds, ["GOOS=linux GOARCH=amd64", "GOOS=darwin GOARCH=arm64", "GOOS=wasip1 GOARCH=wasm"])
        self.assertIn("test-quarry-wasip1: export GOOS := wasip1", MAKEFILE)
        self.assertIn("runs-on: macos-latest", job("test-darwin"))

    def test_ignored_paths_hold_no_workspace_code(self):
        used = json.loads(subprocess.check_output(["go", "work", "edit", "-json"], cwd=ROOT))["Use"]
        workspace = {str(PurePosixPath(u["DiskPath"]).relative_to(".")) if u["DiskPath"] != "." else "" for u in used}
        tracked = subprocess.check_output(["git", "-C", str(ROOT), "ls-files", "-z"]).decode().split("\0")[:-1]
        modules = {str(PurePosixPath(p).parent) for p in tracked if PurePosixPath(p).name == "go.mod"}
        self.assertEqual(workspace, set(make_list("MODULES")))
        for module in sorted(modules - workspace):
            with self.subTest(module=module):
                self.assertTrue(ignored(module + "/main.go"), "a module outside go.work: add it to go-ignore")
        for module in sorted(workspace):
            with self.subTest(module=module):
                self.assertFalse(ignored(module + "/x.go"))
        self.assertTrue(ignored("quarry/sdk/ts/src/client.ts"))
        self.assertFalse(ignored("quarry/testdata/sdk_wire.json"))
        docs = [p for p in tracked if re.match(r"^[^/]+/docs/", p) and not p.endswith(".md")]
        self.assertTrue(all(not ignored(p) for p in docs), docs)

    def test_tests_reading_other_directories_declare_them(self):
        # A test that reads a tracked file outside its package directory and
        # testdata names it in go-owners, or a change to that file skips it.
        tracked = subprocess.check_output(["git", "-C", str(ROOT), "ls-files", "-z", "--", "*_test.go"]).decode().split("\0")
        missing = []
        for test in (PurePosixPath(p) for p in tracked if p and not ignored(p)):
            source = (ROOT / test).read_text()
            reads = set(re.findall(r'"([\w.-]+(?:/[\w.-]+)+\.\w+)"', source))
            for joined in re.findall(r'filepath\.Join\(((?:"[^"]+",\s*)+"[^"]+")\)', source):
                reads.add("/".join(re.findall(r'"([^"]+)"', joined)))
            for relative in reads:
                path = PurePosixPath(os.path.normpath(test.parent / relative))
                if not (ROOT / path).is_file() or str(path.parent) == str(test.parent):
                    continue
                if path.is_relative_to(test.parent / "testdata"):
                    continue
                owners = [dirs for pattern, dirs in OWNERS.items() if glob(pattern).match(str(path))]
                if f"./{test.parent}" not in [d for dirs in owners for d in dirs]:
                    missing.append(f"{test} reads {path}")
        self.assertEqual(missing, [])

    def test_ci_scripts_are_shared_inputs(self):
        shared = scope_input("shared").split("\n")
        for script in sorted((ROOT / "tools").glob("*.py")):
            path = f"tools/{script.name}"
            with self.subTest(path=path):
                self.assertTrue(any(glob(pattern).match(path) for pattern in shared))
        for path in (".github/workflows/ci.yml", ".github/workflows/nightly.yml", "Makefile"):
            self.assertTrue(any(glob(pattern).match(path) for pattern in shared), path)

    def test_the_nightly_is_ci_at_full_scope(self):
        # A scheduled run's base is the scope's own: nightly.yml's last green
        # scheduled run, whatever the workflow input names.
        self.assertIn("uses: ./.github/workflows/ci.yml", NIGHTLY)
        self.assertIn("nightly: true", NIGHTLY)
        self.assertIn("  schedule:\n", NIGHTLY)


class PnpmContract(unittest.TestCase):
    """tools/check-pnpm.mjs holds every pnpm project to one pnpm release and a
    one-document lockfile; it runs before each project's install, and a change
    to it runs the jobs that install them."""

    def test_every_pnpm_install_checks_the_contract_first(self):
        tracked = subprocess.check_output(["git", "-C", str(ROOT), "ls-files", "-z", "--", "*pnpm-lock.yaml"]).decode().split("\0")
        projects = [str(PurePosixPath(p).parent) for p in tracked if PurePosixPath(p).name == "pnpm-lock.yaml"]
        self.assertTrue(projects)
        for project in projects:
            with self.subTest(project=project):
                install = f"cd {project} && pnpm install --frozen-lockfile"
                before = MAKEFILE.split(install, 1)[0]
                target = re.findall(r"^([\w-]+):", before, re.M)[-1]
                commands = make_dry_run.dry_run(target, timeout=30).splitlines()
                installs = [i for i, command in enumerate(commands) if install in command]
                self.assertTrue(installs, target)
                self.assertIn("node tools/check-pnpm.mjs", commands[:installs[0]], target)
        self.assertIn("tools/check-pnpm.mjs", SCOPE_JOBS["quarry-sdk"])


class Make(unittest.TestCase):
    def recipe(self, target, packages):
        return make_dry_run.dry_run(target, timeout=30, PACKAGES=packages).strip()

    def test_make_covers_exactly_the_listed_packages(self):
        self.assertEqual(self.recipe("test-gowalker", "all").split()[-1], "./gowalker/...")
        # A nested module's packages belong to it, not to the module around it.
        listed = f"{MODULE_PATH}/config/kongprovider {MODULE_PATH}/quarry"
        self.assertTrue(self.recipe("test-config", listed).endswith(f" {MODULE_PATH}/config/kongprovider"))
        self.assertEqual(self.recipe("test-gitx", f"{MODULE_PATH}/quarry"), 'echo "no covered packages in gitx"')
        self.assertEqual(self.recipe("test-quarry-unit", f"{MODULE_PATH}/quarry {MODULE_PATH}/quarry/filter"),
                         f"go test -tags=unit {MODULE_PATH}/quarry {MODULE_PATH}/quarry/filter")
        # A full scope lists each module's path/...
        full = f"{MODULE_PATH}/config/... {MODULE_PATH}/config/kongprovider/... {MODULE_PATH}/httpx/..."
        self.assertTrue(self.recipe("test-config", full).endswith(f"{MODULE_PATH}/config/... {MODULE_PATH}/config/kongprovider/..."))

    def test_make_drops_a_listed_package_its_tags_exclude(self):
        # Every file of quarry/internal/dbtest is tagged unit or integration; go
        # refuses it named under -tags=concurrency, where quarry/... skips it.
        listed = f"{MODULE_PATH}/quarry/internal/dbtest {MODULE_PATH}/quarry/core"
        self.assertTrue(self.recipe("test-quarry-race", listed).endswith(f"-tags=concurrency {MODULE_PATH}/quarry/core"))
        self.assertTrue(self.recipe("test-quarry-unit", listed).endswith(f"-tags=unit {listed}"))
        self.assertTrue(self.recipe("test-quarry-race", f"{MODULE_PATH}/quarry/...").endswith(f"-tags=concurrency {MODULE_PATH}/quarry/..."))


if __name__ == "__main__":
    unittest.main()
