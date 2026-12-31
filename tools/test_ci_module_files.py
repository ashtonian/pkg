"""Every published module carries its own LICENSE and CHANGELOG.md.

The Go command copies the repository's root LICENSE into the zip of a module
that has none, so such a module is still licensed where it is published. What
it lacks is the file a reader of its directory looks for.

release-please writes a changelog into the empty file a new module commits. A
module without one would get it from its first release, whose commit would then
fail docs-check: no README can link a file that does not exist yet.

The published modules are release-please-config.json's packages, keyed by
directory; these tests fail for one whose directory does not track both files.
"""
import json
from pathlib import Path, PurePosixPath
import subprocess
import unittest

ROOT = Path(__file__).resolve().parents[1]

# What to do about each file a module lacks.
REQUIRED = {
    "LICENSE": "copy the root LICENSE there",
    "CHANGELOG.md": "commit an empty one and link it from the module's README",
}


def published():
    """The published modules' directories: release-please's packages."""
    config = json.loads((ROOT / "release-please-config.json").read_text())
    return sorted(config["packages"])


def tracking(name):
    """The directories that track a file called name."""
    tracked = subprocess.check_output(["git", "ls-files", "-z", "--", name, f"*/{name}"],
                                      cwd=ROOT).decode().split("\0")
    return {str(PurePosixPath(p).parent) for p in tracked if p}


def lacking(modules, directories):
    """The modules, in the order given, that are not among directories."""
    return [module for module in modules if module not in directories]


class ModuleFiles(unittest.TestCase):
    def test_every_published_module_has_its_files(self):
        modules = published()
        # A package list read wrongly would pass by holding nothing.
        self.assertIn("config/kongprovider", modules)
        for name, remedy in REQUIRED.items():
            with self.subTest(name):
                self.assertEqual(lacking(modules, tracking(name)), [],
                                 f"a published module has no {name} in its directory; {remedy}")

    def test_a_module_whose_file_is_removed_is_named(self):
        for name in REQUIRED:
            with self.subTest(name):
                self.assertIn("config", lacking(published(), tracking(name) - {"config"}))

    def test_a_package_added_without_a_file_is_named(self):
        for name in REQUIRED:
            with self.subTest(name):
                self.assertIn("added", lacking(published() + ["added"], tracking(name)))


if __name__ == "__main__":
    unittest.main()
