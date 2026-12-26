"""Every published module carries its own LICENSE file.

The Go command copies the repository's root LICENSE into the zip of a module
that has none, so such a module is still licensed where it is published. What
it lacks is the file a reader of its directory looks for. The published
modules are release-please-config.json's packages, keyed by directory; these
tests fail for one whose directory tracks no LICENSE.
"""
import json
from pathlib import Path, PurePosixPath
import subprocess
import unittest

ROOT = Path(__file__).resolve().parents[1]


def published():
    """The published modules' directories: release-please's packages."""
    config = json.loads((ROOT / "release-please-config.json").read_text())
    return sorted(config["packages"])


def licensed():
    """The directories that track a LICENSE file."""
    tracked = subprocess.check_output(["git", "ls-files", "-z", "--", "LICENSE", "*/LICENSE"],
                                      cwd=ROOT).decode().split("\0")
    return {str(PurePosixPath(p).parent) for p in tracked if p}


def unlicensed(modules, licensed_dirs):
    """The modules, in the order given, whose directory tracks no LICENSE."""
    return [module for module in modules if module not in licensed_dirs]


class ModuleLicenses(unittest.TestCase):
    def test_every_published_module_has_a_license(self):
        modules = published()
        # A package list read wrongly would pass by holding nothing.
        self.assertIn("config/kongprovider", modules)
        self.assertEqual(unlicensed(modules, licensed()), [],
                         "a published module has no LICENSE in its directory; copy the root LICENSE there")

    def test_a_module_whose_license_is_removed_is_named(self):
        self.assertIn("config", unlicensed(published(), licensed() - {"config"}))

    def test_a_package_added_without_a_license_is_named(self):
        self.assertIn("added", unlicensed(published() + ["added"], licensed()))


if __name__ == "__main__":
    unittest.main()
