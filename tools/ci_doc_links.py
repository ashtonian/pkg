"""Check root links and reachability. doccheck validates links inside modules."""

import os
from pathlib import Path
import re
import subprocess
import sys
from urllib.parse import unquote, urlsplit

ROOT = Path("README.md")


def prose(body):
    """Leave inline link labels in place, including labels written as code."""
    body = re.sub(r"(?ms)^ *(`{3,}|~{3,})[^\n]*\n.*?^ *\1 *$", "", body)
    body = re.sub(r"(?s)<!--.*?-->", "", body)
    return re.sub(r"(`+)[^`]*?\1", "code", body)


def headings(body):
    anchors = set()
    for title in re.findall(r"(?m)^#{1,6} +(.+)$", body):
        slug = re.sub(r"[^\w -]", "", title.strip().lower()).replace(" ", "-")
        unique = slug
        suffix = 0
        while unique in anchors:
            suffix += 1
            unique = f"{slug}-{suffix}"
        anchors.add(unique)
    return anchors


def problems(pages, files):
    """Follow relative inline links from the index. Generated changelogs are leaves."""
    pending = [ROOT]
    visited = set()
    while pending:
        page = pending.pop()
        if page in visited:
            continue
        visited.add(page)
        if page.name == "CHANGELOG.md":
            continue
        for link in re.findall(r"\]\(([^\s)]+)\)", prose(pages[page])):
            url = urlsplit(link)
            if url.scheme or url.netloc:
                continue
            path = unquote(url.path)
            target = Path(os.path.normpath(page.parent / path)) if path else page
            if target / "README.md" in pages:
                target /= "README.md"
            if page.parent == Path("."):
                if target not in files:
                    yield f"{page}: missing target {link}"
                elif url.fragment and target in pages and unquote(url.fragment) not in headings(pages[target]):
                    yield f"{page}: missing heading {link}"
            if target in pages:
                pending.append(target)
    for page in sorted(pages.keys() - visited):
        yield f"{page}: no link path from {ROOT}"


def main():
    tracked = subprocess.check_output(["git", "ls-files", "-z"], text=True)
    files = {Path(name) for name in tracked.split("\0") if name}
    pages = {p: p.read_text() for p in files if p.suffix == ".md" and p.parts[0] != ".github"}
    errors = list(problems(pages, files))
    if errors:
        sys.exit("\n".join(errors))
    print(f"{ROOT} reaches all {len(pages)} documentation pages")


if __name__ == "__main__":
    main()
