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
    return selects(scope_input("go-ignore").split("\n"), str(path))


def tracked_dirs(name):
    """The directories holding a tracked file of this name, outside those
    doccheck's walk skips: test fixtures, vendored code, node_modules, and
    hidden or _-prefixed directories."""
    tracked = subprocess.check_output(["git", "ls-files", "-z", "--", f"*{name}"], cwd=ROOT).decode().split("\0")
    dirs = [PurePosixPath(p).parent for p in tracked if PurePosixPath(p).name == name]
    skipped = ("testdata", "vendor", "node_modules")
    return [d for d in dirs if not any(part in skipped or part[0] in "._" for part in d.parts)]


SCOPE_JOBS = json.loads(scope_input("jobs"))
OWNERS = json.loads(scope_input("go-owners"))


class ReleaseChecks(unittest.TestCase):
    def test_archive_examples_remain_required_for_prose(self):
        self.assertEqual(ci.release_checks(["httpx/docs/requests.md"]), ["httpx-release-check", "docs-check"])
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
            ("httpx/codec/proto/codec.go",): ["httpx-release-check", "docs-check"],
            ("httpx/codec/cbor/cbor.go",): ["httpx-release-check", "docs-check"],
            ("tools/check-httpx-release.sh",): ["httpx-release-check"],
            ("state/store.go", "onepassword/client.go"): ["native-release-check", "docs-check"],
            ("config/watch.go",): ["config-release-check", "cookbook-check", "docs-check"],
            ("config/kongprovider/load.go",): ["kongprovider-release-check", "cookbook-check", "docs-check"],
            ("config/examples/cookbook/main.go",): ["cookbook-check", "docs-check"],
            ("slogx/context.go",): ["slogx-release-check", "cookbook-check", "docs-check"],
            ("config/watch.go", "gowalker/walker.go"): ["config-release-check", "gowalker-release-check", "cookbook-check", "docs-check"],
            ("httpx/examples/gin/main.go",): ["httpx-release-check", "docs-check"],
            ("httpx/examples/tracing/tracing.go",): ["httpx-release-check", "docs-check"],
            (".doccheck.json",): ["docs-check"],
            ("release-please-config.json",): ["release-config-check"],
            (".release-please-manifest.json",): ["release-config-check"],
            ("CONTRIBUTING.md",): ["docs-check"],
            ("MAINTAINING.md",): ["docs-check"],
            ("README.md",): ["docs-check"],
            ("SECURITY.md",): ["docs-check"],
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
            if not tree.endswith("/"):
                continue
            with self.subTest(tree=tree):
                self.assertTrue(any(f"{m}/".startswith(tree) for m in modules), f"{tree} holds no module")

    def test_shared_unknown_or_unavailable_inputs_run_every_release_check(self):
        every = list(ci.CHECKS)
        for path in ("Makefile", "go.work", ".github/workflows/ci.yml", "tools/ci_release_checks.py",
                     "new-module/go.mod"):
            with self.subTest(path=path):
                self.assertEqual(ci.release_checks(["httpx/client.go", path]), every)
        self.assertEqual(ci.release_checks(None), every)

    def test_lint_configuration_runs_every_lint(self):
        # Every package's lint, the cookbook's with it (the scope selects lint
        # by its own paths, so "all"); no release check lints, so the modules
        # job does not run.
        paths = [".lint-overlay.json", ".lint-toolchain.lock.json", "tools/lint-toolchain"]
        self.assertCountEqual(ci.LINT_CONFIG, paths)
        self.assertCountEqual(SCOPE_JOBS["lint"]["paths"], paths)
        for path in paths:
            with self.subTest(path=path):
                self.assertTrue(ignored(path))
                jobs, checks = ci.plan(["modules", "lint"], [path])
                self.assertEqual((jobs, checks), (["lint"], []))
                self.assertTrue(ci.lints_cookbook(checks, {"lint": "all"}))
        # new-from-merge-base needs main's history in the lint job's checkout.
        self.assertIn("fetch-depth: 0", job("lint"))

    def test_the_cookbook_lints_every_issue(self):
        every = "GOLANGCI_LINT_EVERY := GOTOOLCHAIN=go1.27.4 $(LINT_TOOLCHAIN) run --new-from-merge-base=\n"
        self.assertIn(every, MAKEFILE)
        recipe = re.split(r"\nlint-cookbook:[^\n]*\n\t", MAKEFILE, maxsplit=1)[1].split("\n", 1)[0]
        self.assertTrue(recipe.startswith("cd $(COOKBOOK) && "), recipe)
        self.assertIn(" && GOWORK=off $(GOLANGCI_LINT_EVERY) ./...", recipe)
        # The job that runs it installs the pinned toolchain first, so a failed
        # download fails a step of its own, from the lock's release.
        lock = json.loads((ROOT / ".lint-toolchain.lock.json").read_text())
        pin = job("lint").split("uses: ashtonian/golangci-lint@", 1)[1].split("\n", 1)[0]
        self.assertTrue(pin.endswith(f" # {lock['version']}"), pin)


class Plan(unittest.TestCase):
    def test_the_modules_job_runs_only_with_a_release_check(self):
        self.assertEqual(ci.plan(["test", "modules"], [".lint-overlay.json"]), (["test"], []))
        self.assertEqual(ci.plan(["test", "modules"], ["httpx/client.go"]), (["test", "modules"], ["httpx-release-check", "docs-check"]))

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
        gowalker = f"{MODULE_PATH}/gowalker"
        with tempfile.TemporaryDirectory() as directory:
            files, parent_files, output = Path(directory, "files"), Path(directory, "parent"), Path(directory, "output")
            files.write_text("gowalker/walker.go\nhttpx/client.go\n")
            parent_files.write_text("gowalker/walker.go\n")
            env = {"SCOPE_JOBS": '["test","modules"]', "SCOPE_FULL": "false",
                   "SCOPE_FILES": str(files), "GITHUB_OUTPUT": str(output),
                   "SCOPE_SELECTIONS": json.dumps({"test": [gowalker, f"{MODULE_PATH}/httpx"],
                                                   "modules": "all"}),
                   "SCOPE_PARENT_SELECTIONS": json.dumps({"test": [gowalker], "modules": "all"}),
                   "SCOPE_PARENT_FILES": str(parent_files)}
            with patch.dict(os.environ, env, clear=True), contextlib.redirect_stdout(io.StringIO()):
                ci.main()
            values = dict(line.split("=", 1) for line in output.read_text().splitlines())
            self.assertEqual(json.loads(values["jobs"]), ["test", "modules"])
            self.assertEqual(values["checks"], "gowalker-release-check httpx-release-check docs-check")
            self.assertEqual(values["lint-cookbook"], "false")
            self.assertEqual(json.loads(values["selections"])["modules"], ["gowalker-release-check", "httpx-release-check", "docs-check"])
            # The pull request's run, measured from the merge's first parent,
            # made only gowalker's release check: it does not cover this push's.
            self.assertEqual(json.loads(values["parent-selections"]),
                             {"test": [gowalker], "modules": ["gowalker-release-check", "docs-check"]})
            for full, listing in (("true", str(files)), ("false", "")):
                with self.subTest(full=full, listing=listing):
                    self.assertIsNone(ci.changed_paths({"SCOPE_FULL": full, "SCOPE_FILES": listing}))

    def test_main_measures_what_a_pull_request_run_checked_before_main_moved(self):
        gowalker = f"{MODULE_PATH}/gowalker"
        with tempfile.TemporaryDirectory() as directory:
            files, differs, since, output = (Path(directory, name) for name in ("files", "differs", "since", "output"))
            files.write_text("gowalker/walker.go\n")
            # Another merge landed first, in httpx's tree.
            differs.write_text("httpx/client.go\n")
            since.write_text("gowalker/walker.go\nhttpx/client.go\n")
            env = {"SCOPE_JOBS": '["test","modules"]', "SCOPE_FULL": "false", "SCOPE_FILES": str(files),
                   "GITHUB_OUTPUT": str(output), "SCOPE_SELECTIONS": json.dumps({"test": [gowalker], "modules": "all"}),
                   "SCOPE_TESTED_SELECTIONS": json.dumps({"test": [f"{MODULE_PATH}/httpx"], "modules": "all"}),
                   "SCOPE_TESTED_FILES": str(differs),
                   "SCOPE_TESTED_PARENT_SELECTIONS": json.dumps({"test": [gowalker, f"{MODULE_PATH}/httpx"], "modules": "all"}),
                   "SCOPE_TESTED_PARENT_FILES": str(since)}
            with patch.dict(os.environ, env, clear=True), contextlib.redirect_stdout(io.StringIO()):
                ci.main()
            values = dict(line.split("=", 1) for line in output.read_text().splitlines())
            self.assertEqual(json.loads(values["tested-selections"]),
                             {"test": [f"{MODULE_PATH}/httpx"], "modules": ["httpx-release-check", "docs-check"]})
            self.assertEqual(json.loads(values["tested-parent-selections"]),
                             {"test": [gowalker, f"{MODULE_PATH}/httpx"],
                              "modules": ["gowalker-release-check", "httpx-release-check", "docs-check"]})
            self.assertEqual(values["parent-selections"], "")

    def test_without_a_parent_measurement_main_writes_no_parent_selections(self):
        with tempfile.TemporaryDirectory() as directory:
            output = Path(directory, "output")
            env = {"SCOPE_JOBS": '["modules"]', "SCOPE_FULL": "true", "SCOPE_FILES": "",
                   "SCOPE_SELECTIONS": '{"modules":"all"}', "GITHUB_OUTPUT": str(output)}
            with patch.dict(os.environ, env, clear=True), contextlib.redirect_stdout(io.StringIO()):
                ci.main()
            values = dict(line.split("=", 1) for line in output.read_text().splitlines())
            self.assertEqual(values["parent-selections"], "")
            self.assertEqual(values["tested-selections"], "")
            self.assertEqual(values["tested-parent-selections"], "")
            self.assertEqual(json.loads(values["selections"]), {"modules": list(ci.CHECKS), "lint": ["cookbook-check"]})


class Selections(unittest.TestCase):
    """What each job checks, for acceptance to compare a push with its pull request."""

    def test_the_modules_job_checks_its_release_checks(self):
        jobs, checks, chosen = ci.measure(["test", "modules"], ["gowalker/walker.go"], {"test": ["x"], "modules": "all"})
        self.assertEqual(chosen, {"test": ["x"], "modules": ["gowalker-release-check", "docs-check"]})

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
        for name in ci.JOBS:
            with self.subTest(job=name):
                self.assertIn(f"contains(needs.scope.outputs.jobs, '\"{name}\"')", job(name))
        self.assertIn("needs: [" + ", ".join(("scope",) + ci.JOBS) + "]", job("accepted"))
        scope = job("scope")
        for line in ("base: ${{ steps.scope.outputs.base }}", "required: ${{ steps.checks.outputs.jobs }}",
                     "selections: ${{ steps.checks.outputs.selections }}",
                     "parent-selections: ${{ steps.checks.outputs.parent-selections }}",
                     "SCOPE_SELECTIONS: ${{ steps.scope.outputs.selections }}",
                     "SCOPE_PARENT_SELECTIONS: ${{ steps.scope.outputs.parent-selections }}",
                     "SCOPE_PARENT_FILES: ${{ steps.scope.outputs.parent-files }}",
                     "tested: ${{ steps.scope.outputs.tested }}",
                     "tested-selections: ${{ steps.checks.outputs.tested-selections }}",
                     "tested-parent-selections: ${{ steps.checks.outputs.tested-parent-selections }}",
                     "SCOPE_TESTED_SELECTIONS: ${{ steps.scope.outputs.tested-selections }}",
                     "SCOPE_TESTED_FILES: ${{ steps.scope.outputs.tested-files }}",
                     "SCOPE_TESTED_PARENT_SELECTIONS: ${{ steps.scope.outputs.tested-parent-selections }}",
                     "SCOPE_TESTED_PARENT_FILES: ${{ steps.scope.outputs.tested-parent-files }}"):
            with self.subTest(line=line):
                self.assertIn(line, scope)
        self.assertIn("if: needs.scope.outputs.lint-cookbook == 'true'", job("lint"))

    def test_job_packages_are_the_makefile_modules(self):
        def patterns(modules):
            return [f"./{module}/..." for module in modules]
        self.assertEqual(SCOPE_JOBS["test-darwin"]["go"], patterns(make_list("NATIVE_MODULES") + make_list("CONFIG_MODULES")))
        self.assertEqual(SCOPE_JOBS["minimum-go"]["go"], patterns(make_list("HTTPX_MODULES") + ["slogx"]))
        darwin = re.findall(r"run: make (\S+)", job("test-darwin"))
        self.assertEqual(darwin, ["test-native-unit", "test-native-integration", "test-config"])

    def test_cookbook_integration_runs_the_recipes_on_the_makefile_servers(self):
        cookbook = SCOPE_JOBS["cookbook-integration"]
        # Of the workspace these recipes import slogx and config's packages,
        # and every one of those reaches config.
        self.assertEqual(cookbook["go"], ["./config", "./slogx"])
        recipes = re.search(r"^cookbook-integration:\n\t.*", MAKEFILE, re.M).group(0)
        for package in ("internal/pgtest/pgtest.go", "database/main_test.go", "settingsstore/main_test.go",
                        "vault/server_test.go", "awssecrets/server_test.go"):
            with self.subTest(package=package):
                self.assertIn(f"./{package.split('/')[0]}/...", recipes)
                self.assertTrue(any(glob(p).match(f"config/examples/cookbook/{package}") for p in cookbook["paths"]))
        for path in ("config/examples/cookbook/go.mod", "config/examples/cookbook/go.sum"):
            with self.subTest(path=path):
                self.assertTrue(any(glob(p).match(path) for p in cookbook["paths"]))
        self.assertFalse(any(glob(p).match("config/examples/cookbook/kubernetes/main.go") for p in cookbook["paths"]))
        integration = job("cookbook-integration")
        for server in ("PG", "VAULT", "AWS"):
            with self.subTest(server=server):
                image = MAKEFILE.split(f"\nCOOKBOOK_{server}_IMAGE ?= ", 1)[1].split("\n", 1)[0]
                self.assertIn(f"image: {image}\n", integration)
        self.assertIn("COOKBOOK_REQUIRE_SERVICES: '1'", integration)
        self.assertEqual(re.findall(r"run: make (\S+)", integration), ["cookbook-integration"])

    def test_go_jobs_cover_what_the_change_reaches(self):
        for name in ("test", "test-darwin", "lint"):
            with self.subTest(job=name):
                self.assertIn(f"PACKAGES: ${{{{ contains(needs.scope.outputs.wide-jobs, '\"{name}\"') && 'all' "
                              "|| needs.scope.outputs.go-args }}", job(name))
        recipes = [line for line in MAKEFILE.splitlines() if line.startswith("\t")]
        self.assertEqual([line for line in recipes if re.match(r"\tgo (test|vet|run)", line)], [])

    def test_the_listing_sees_every_file_ci_compiles(self):
        lanes = set(re.findall(r"-tags=(\w+(?:,\w+)*)", MAKEFILE + WORKFLOW)) | {"-"}
        self.assertLessEqual(lanes, set(scope_input("go-tags").split("\n")))
        builds = scope_input("go-builds").split("\n")
        self.assertEqual(builds, ["GOOS=linux GOARCH=amd64", "GOOS=darwin GOARCH=arm64", "GOOS=windows GOARCH=amd64"])
        self.assertIn("runs-on: macos-latest", job("test-darwin"))
        self.assertIn("\t$(call scoped,GOOS=windows go vet,$(NATIVE_MODULES),$(LINT_TAGS))\n", MAKEFILE)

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
        self.assertFalse(ignored("httpx/testdata/error_bodies.json"))
        docs = [p for p in tracked if re.match(r"^[^/]+/docs/", p) and not p.endswith(".md")]
        self.assertTrue(all(not ignored(p) for p in docs), docs)

    def test_tests_reading_other_directories_declare_them(self):
        # A test that reads a tracked file outside its package directory and
        # testdata names it in go-owners, and go-ignore, which wins, leaves it
        # out, or a change to that file skips it.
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
                if ignored(path) or f"./{test.parent}" not in [d for dirs in owners for d in dirs]:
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


class Make(unittest.TestCase):
    def recipe(self, target, packages):
        return make_dry_run.dry_run(target, timeout=30, PACKAGES=packages).strip()

    def test_make_covers_exactly_the_listed_packages(self):
        self.assertEqual(self.recipe("test-gowalker", "all").split()[-1], "./gowalker/...")
        # A nested module's packages belong to it, not to the module around it.
        listed = f"{MODULE_PATH}/config/kongprovider {MODULE_PATH}/httpx"
        self.assertTrue(self.recipe("test-config", listed).endswith(f" {MODULE_PATH}/config/kongprovider"))
        self.assertEqual(self.recipe("test-gowalker", f"{MODULE_PATH}/httpx"), 'echo "no covered packages in gowalker"')
        self.assertEqual(self.recipe("test-httpx-unit", f"{MODULE_PATH}/httpx {MODULE_PATH}/httpx/oauth2"),
                         f"go test -race -tags=unit {MODULE_PATH}/httpx {MODULE_PATH}/httpx/oauth2")
        # A full scope lists each module's path/...
        full = f"{MODULE_PATH}/config/... {MODULE_PATH}/config/kongprovider/... {MODULE_PATH}/httpx/..."
        self.assertTrue(self.recipe("test-config", full).endswith(f"{MODULE_PATH}/config/... {MODULE_PATH}/config/kongprovider/..."))

    def test_make_drops_a_listed_package_its_tags_exclude(self):
        # go refuses a package named explicitly whose files the tags all exclude,
        # where a ./... pattern skips it. No package here is one, so a directory
        # without Go files stands for it.
        listed = f"{MODULE_PATH}/httpx/docs {MODULE_PATH}/httpx"
        self.assertTrue(self.recipe("test-httpx-unit", listed).endswith(f"-tags=unit {MODULE_PATH}/httpx"))
        self.assertTrue(self.recipe("test-httpx-unit", f"{MODULE_PATH}/httpx/...").endswith(f"-tags=unit {MODULE_PATH}/httpx/..."))


if __name__ == "__main__":
    unittest.main()
