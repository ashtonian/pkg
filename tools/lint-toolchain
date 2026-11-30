#!/usr/bin/env python3
"""Download a manifest-pinned lint release and run it in this checkout."""

from contextlib import contextmanager
import fcntl
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import urllib.request

BASE = "https://github.com/ashtonian/golangci-lint/releases/download"
TAG = re.compile(r"toolchain-v[0-9]+\.[0-9]+\.[0-9]+\Z")
SHA = re.compile(r"[0-9a-f]{64}\Z")
FILES = {"golangci-lint", "stmtlint", "baseline.json", "rules.go", "run.py", "LICENSE"}
BINARIES = {"golangci-lint", "stmtlint", "run.py"}
MAX_DOWNLOAD = 180 * 1024 * 1024
MAX_UNPACKED = 450 * 1024 * 1024
KEEP = 3


def fetch(url, dest, expected, limit):
    h = hashlib.sha256()
    total = 0
    with urllib.request.urlopen(url, timeout=60) as src, dest.open("xb") as out:
        while True:
            block = src.read(256 * 1024)
            if not block:
                break
            total += len(block)
            if total > limit:
                raise ValueError(f"{dest.name} exceeds download limit")
            out.write(block)
            h.update(block)
    if h.hexdigest() != expected:
        raise ValueError(f"checksum mismatch for {dest.name}")


def unpack(archive, dest):
    seen = set()
    size = 0
    with tarfile.open(archive, "r:gz") as tar:
        for entry in tar:
            if entry.name not in FILES or entry.name in seen or not entry.isreg():
                raise ValueError(f"unexpected archive entry {entry.name!r}")
            name = entry.name
            size += entry.size
            if size > MAX_UNPACKED:
                raise ValueError("archive exceeds unpacked size limit")
            path = dest / name
            with tar.extractfile(entry) as src, path.open("xb") as out:
                shutil.copyfileobj(src, out)
            path.chmod(0o755 if name in BINARIES else 0o644)
            seen.add(name)
    if seen != FILES:
        raise ValueError("incomplete toolchain archive")


def install(tag, digest, cache, dest, target):
    with tempfile.TemporaryDirectory(prefix=".download-", dir=cache) as tmp:
        work = Path(tmp)
        manifest = work / "manifest.json"
        fetch(f"{BASE}/{tag}/manifest.json", manifest, digest, 1024 * 1024)
        data = json.loads(manifest.read_text())
        if data.get("version") != tag:
            raise ValueError("release version differs from pin")
        name = f"{tag}-{target}.tar.gz"
        expected = data["assets"].get(name)
        if not isinstance(expected, str) or not SHA.fullmatch(expected):
            raise ValueError(f"no verified asset for {target}")
        archive = work / name
        fetch(f"{BASE}/{tag}/{name}", archive, expected, MAX_DOWNLOAD)
        stage = work / "ready"
        stage.mkdir()
        unpack(archive, stage)
        manifest.rename(stage / "manifest.json")
        (stage / ".in-use").touch()
        os.rename(stage, dest)


def prune(cache):
    entries = sorted(
        (p for p in cache.iterdir() if p.is_dir() and SHA.fullmatch(p.name)),
        key=lambda p: p.stat().st_mtime_ns,
        reverse=True,
    )
    pending = False
    for p in entries[KEEP:]:
        with (p / ".in-use").open() as lease:
            try:
                fcntl.flock(lease, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                pending = True
                continue
            shutil.rmtree(p)
    marker = cache / ".prune-on-release"
    if pending:
        marker.touch()
    else:
        marker.unlink(missing_ok=True)


@contextmanager
def selected(root):
    pin = json.loads((root / ".lint-toolchain.lock.json").read_text())
    tag, digest = pin["version"], pin["manifest_sha256"]
    if not TAG.fullmatch(tag) or not SHA.fullmatch(digest):
        raise ValueError("invalid release tag or manifest digest in .lint-toolchain.lock.json")
    arch = {"x86_64": "amd64", "aarch64": "arm64", "arm64": "arm64"}.get(platform.machine())
    target = platform.system().lower() + "-" + (arch or platform.machine())
    cache = (
        Path(os.environ.get("XDG_CACHE_HOME", Path.home() / ".cache"))
        / "golangci-toolchain"
        / target
    )
    cache.mkdir(parents=True, exist_ok=True)
    dest = cache / digest
    lock_path = cache / ".install.lock"
    with lock_path.open("a") as lock:
        inserted = False
        fcntl.flock(lock, fcntl.LOCK_SH)
        if not dest.is_dir():
            fcntl.flock(lock, fcntl.LOCK_EX)
            if not dest.is_dir():
                # A terminated installer may leave one unpublished staging directory.
                for stale in cache.glob(".download-*"):
                    if stale.is_dir():
                        shutil.rmtree(stale)
                install(tag, digest, cache, dest, target)
                inserted = True
        raw_manifest = (dest / "manifest.json").read_bytes()
        if (
            hashlib.sha256(raw_manifest).hexdigest() != digest
            or json.loads(raw_manifest)["version"] != tag
        ):
            raise ValueError("cached manifest differs from the checkout pin")
        lease = (dest / ".in-use").open()
        try:
            fcntl.flock(lease, fcntl.LOCK_SH)
            os.utime(dest)
            if inserted:
                prune(cache)
        except BaseException:
            lease.close()
            raise
    try:
        yield dest
    finally:
        lease.close()
        if (cache / ".prune-on-release").exists():
            with lock_path.open("a") as lock:
                fcntl.flock(lock, fcntl.LOCK_EX)
                prune(cache)


def main(args):
    root = Path(
        subprocess.check_output(
            ["git", "rev-parse", "--show-toplevel"], text=True, timeout=10
        ).strip()
    )
    with selected(root) as dest:
        if args == ["install"]:
            print(dest)
            return 0
        return subprocess.run([sys.executable, str(dest / "run.py"), *args]).returncode


if __name__ == "__main__":
    try:
        sys.exit(main(sys.argv[1:]))
    except (
        OSError,
        ValueError,
        KeyError,
        TypeError,
        tarfile.TarError,
        subprocess.SubprocessError,
    ) as exc:
        sys.exit(f"lint toolchain: {exc}")
