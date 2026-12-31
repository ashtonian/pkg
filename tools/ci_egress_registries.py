"""Compare httpx's snapshots of IANA's special-purpose address registries with IANA.

The egress policy's address table follows the snapshots (httpx/transport's
TestAddressRulesMatchTheRegistries). With --update, write what IANA publishes
over them.
"""

import difflib
from pathlib import Path
import sys
import urllib.request

SNAPSHOTS = Path("httpx/transport/testdata")
SOURCES = {
    f"iana-ipv{version}-special-registry-1.csv": (
        "https://www.iana.org/assignments/"
        f"iana-ipv{version}-special-registry/iana-ipv{version}-special-registry-1.csv"
    )
    for version in (4, 6)
}
HEADER = "Address Block,"


def fetch(url):
    with urllib.request.urlopen(url, timeout=30) as response:
        body = response.read(1 << 20).decode("utf-8")
    if not body.startswith(HEADER):
        raise SystemExit(f"{url} is not the registry's CSV: it starts with {body[:80]!r}")
    return body.replace("\r\n", "\n")


def main():
    update = sys.argv[1:] == ["--update"]
    changed = False
    for name, url in SOURCES.items():
        path = SNAPSHOTS / name
        published = fetch(url)
        snapshot = path.read_text(encoding="utf-8")
        if published == snapshot:
            continue
        changed = True
        if update:
            path.write_text(published, encoding="utf-8")
        sys.stdout.writelines(
            difflib.unified_diff(
                snapshot.splitlines(keepends=True), published.splitlines(keepends=True), str(path), url
            )
        )
    if not changed:
        print("The snapshots are what IANA publishes.")
        return
    if update:
        print("Snapshots updated. Run httpx/transport's tests and give addressRules the rows they name.")
        return
    raise SystemExit("IANA changed a registry: run make egress-registry-update, then httpx/transport's tests.")


if __name__ == "__main__":
    main()
