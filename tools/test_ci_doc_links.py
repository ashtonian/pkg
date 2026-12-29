from pathlib import Path
import unittest

from ci_doc_links import ROOT, problems


class Navigation(unittest.TestCase):
    def test_reaches_modules_and_releases_through_relative_links_and_cycles(self):
        pages = {
            ROOT: "[`module`](module/README.md#quick-start)",
            Path("module/README.md"): "# Quick start\n[Back](../README.md) [Changes](CHANGELOG.md)",
            Path("module/CHANGELOG.md"): "Generated [historical link](old.md)",
        }
        self.assertEqual(list(problems(pages, set(pages))), [])

    def test_reports_broken_links_and_pages_only_linked_from_code_or_comments(self):
        pages = {
            ROOT: "[missing](old.md) [bad](guide.md#old)\n"
                  "`[hidden](secret.md)`\n```md\n[example](secret.md)\n```\n<!-- [draft](secret.md) -->",
            Path("guide.md"): "# New",
            Path("secret.md"): "[back](README.md)",
        }
        self.assertEqual(list(problems(pages, set(pages))), [
            "README.md: missing target old.md",
            "README.md: missing heading guide.md#old",
            "secret.md: no link path from README.md",
        ])
