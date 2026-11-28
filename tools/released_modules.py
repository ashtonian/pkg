#!/usr/bin/env python3
"""Wait until the module proxy and checksum database serve every Go module
version tagged on the checked-out commit.

A release commit raises the repository's requirements on its own modules to
the versions its release tags, so CI on it resolves versions that exist only
once release-please has tagged them. A tag is not enough: a version requested
before its tag existed stays not found in proxy.golang.org and sum.golang.org
until their negative cache expires, which takes about half an hour.
release-please.yml runs this after tagging, on the runners and with the
GOPROXY and GOSUMDB that CI uses, before it runs ci.yml on the release commit:

    python3 -B tools/released_modules.py

The versions are the tags origin holds on HEAD that name a module of the
checkout: <dir>/vX.Y.Z where <dir>/go.mod exists, or vX.Y.Z with a root
go.mod. For each one, `go mod download -json <module>@<version>` runs from an
empty directory and module cache, so it reads the proxy and checks the
checksum database as a consumer does. It runs until every version succeeds.
A failure that means the version is not served yet (404, 410, unknown
revision) is retried, with a pause that starts at 5 seconds and doubles to
30. Any other failure stops the wait at once. No attempt starts after
RELEASED_MODULES_WAIT_SECONDS.
"""
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import time
from typing import NamedTuple

WAIT_ENV = "RELEASED_MODULES_WAIT_SECONDS"
ATTEMPT_ENV = "RELEASED_MODULES_ATTEMPT_SECONDS"
DEFAULT_WAIT_SECONDS = 2400
DEFAULT_ATTEMPT_SECONDS = 120
FIRST_PAUSE_SECONDS = 5
LAST_PAUSE_SECONDS = 30
# A Go module version: build metadata is not one.
VERSION = re.compile(r"v\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?")
# What the go command reports when a proxy or the checksum database does not
# serve a version (yet).
NOT_SERVED = re.compile(r"\b404 Not Found\b|\b410 Gone\b|unknown revision")


class Module(NamedTuple):
    path: str
    version: str

    def __str__(self):
        return f"{self.path}@{self.version}"


class Failure(NamedTuple):
    error: str
    # The proxy or checksum database does not serve the version yet; a later
    # attempt can succeed.
    not_served: bool


def git(repo, *args):
    return subprocess.run(["git", "-C", str(repo), *args], check=True, capture_output=True, text=True,
                          timeout=120).stdout


def tags_on_head(repo, remote="origin"):
    """The tags remote holds on repo's HEAD, lightweight or annotated."""
    head = git(repo, "rev-parse", "HEAD").strip()
    tags = set()
    for line in git(repo, "ls-remote", "--tags", remote).splitlines():
        sha, ref = line.split("\t", 1)
        # An annotated tag lists its own object, then the commit it peels to.
        if sha == head:
            tags.add(ref.removeprefix("refs/tags/").removesuffix("^{}"))
    return sorted(tags)


def module_path(go_mod):
    out = subprocess.run(["go", "mod", "edit", "-json", str(go_mod)], check=True, capture_output=True, text=True,
                         timeout=60).stdout
    return json.loads(out)["Module"]["Path"]


def tagged_modules(repo, remote="origin"):
    """The Go module versions that remote's tags on repo's HEAD release."""
    modules = []
    for tag in tags_on_head(repo, remote):
        directory, _, version = tag.rpartition("/")
        go_mod = Path(repo, directory, "go.mod")
        if VERSION.fullmatch(version) and go_mod.is_file():
            modules.append(Module(module_path(go_mod), version))
    return modules


def download(module, timeout, env):
    """None once the go command has fetched module through env's GOPROXY and
    checked it against its GOSUMDB, else the failure it reported."""
    with tempfile.TemporaryDirectory(prefix="released-modules-") as tmp:
        probe = dict(env, GOMODCACHE=os.path.join(tmp, "modcache"), GOWORK="off", GOFLAGS="-modcacherw")
        try:
            res = subprocess.run(["go", "mod", "download", "-json", str(module)], cwd=tmp, env=probe,
                                 capture_output=True, text=True, timeout=timeout)
        except subprocess.TimeoutExpired:
            return Failure(f"go mod download still running after {timeout} s", not_served=False)
    if res.returncode == 0:
        return None
    try:
        error = json.loads(res.stdout).get("Error", "")
    except json.JSONDecodeError:
        error = ""
    error = (error or res.stderr or res.stdout).strip() or f"go mod download exited {res.returncode}"
    return Failure(error, not_served=bool(NOT_SERVED.search(error)))


def wait(modules, bound, fetch, *, clock=time.monotonic, sleep=time.sleep, log=print):
    """Fetch each module until all are served. Returns the modules that never
    were, each with the last failure fetch reported: empty when every one is
    served. A failure other than not served stops at once, and no attempt
    starts after bound seconds."""
    start = clock()
    pending = list(modules)
    last = {}
    pause = FIRST_PAUSE_SECONDS
    while True:
        for module in list(pending):
            failure = fetch(module)
            if failure is None:
                log(f"{module}: served, {clock() - start:.0f} s after the first attempt")
                pending.remove(module)
                continue
            if not failure.not_served:
                return {module: failure}
            last[module] = failure
        if not pending:
            return {}
        if clock() - start + pause > bound:
            return {module: last[module] for module in pending}
        log(f"not served yet: {', '.join(map(str, pending))}; retrying in {pause} s")
        sleep(pause)
        pause = min(pause * 2, LAST_PAUSE_SECONDS)


def seconds(env, name, default):
    raw = env.get(name, "")
    if not raw:
        return default
    if not raw.isdigit():
        raise ValueError(f"{name} must be whole seconds, not {raw!r}")
    return int(raw)


def main(argv, env, repo):
    if len(argv) > 1:
        print(f"usage: {argv[0]}", file=sys.stderr)
        return 2
    try:
        bound = seconds(env, WAIT_ENV, DEFAULT_WAIT_SECONDS)
        timeout = seconds(env, ATTEMPT_ENV, DEFAULT_ATTEMPT_SECONDS)
    except ValueError as err:
        print(f"::error::{err}", file=sys.stderr)
        return 2
    modules = tagged_modules(repo)
    head = git(repo, "rev-parse", "HEAD").strip()
    if not modules:
        print(f"no Go module version is tagged on {head}")
        return 0
    print(f"waiting up to {bound} s for {len(modules)} Go module versions tagged on {head}: "
          f"{', '.join(map(str, modules))}")
    unserved = wait(modules, bound, lambda module: download(module, timeout, env))
    for module, failure in unserved.items():
        if failure.not_served:
            print(f"::error::{module} is not served {bound} s after the first attempt: {failure.error}", file=sys.stderr)
        else:
            print(f"::error::{module}: {failure.error}", file=sys.stderr)
    return 1 if unserved else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv, os.environ, Path.cwd()))
