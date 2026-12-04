#!/usr/bin/env bash
# Validate quarry and its provider modules, which release together at one
# version, through fresh consumers with no workspace replacements.
set -euo pipefail

repo_root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
scratch=$(mktemp -d)
trap 'chmod -R u+w "$scratch" 2>/dev/null; rm -rf "$scratch"' EXIT
modules=(quarry quarry/internal/pgxconn quarry/quarrypgx quarry/quarrycrdb quarry/quarrysql quarry/quarrymem)
quarry_module=github.com/ashtonian/pkg/quarry
# quarry requires quarry/client, which releases with it at one version, so
# the proxy serves its archive of the working tree too.
# check-quarry-client-release.sh validates the client module itself.
client_module=$quarry_module/client
GOWORK=off go run "${MODARCHIVE:?the pinned modarchive, which make exports: run this through make}" -out "$scratch/proxy" \
  -manifest "$repo_root/.release-please-manifest.json" "${modules[@]/#/$repo_root/}" "$repo_root/quarry/client" > "$scratch/modules.tsv"

# -trimpath keeps the scratch module cache's path out of build cache keys,
# so the consumer's dependencies hit the shared build cache.
export GOWORK=off GOTOOLCHAIN=local GOFLAGS='-mod=mod -modcacherw -trimpath'
export GOMODCACHE="$scratch/modcache" GOPROXY="file://$scratch/proxy,https://proxy.golang.org"
# GOENV=off keeps the user's go env file out: an empty variable does not
# override it, and a GOPRIVATE there adds a cache-only lookup pass that
# answers a nested module's path with its cached parent. The pattern covers
# the provider modules beneath quarry's path.
export GOENV=off GOPRIVATE='' GONOPROXY='' GONOSUMDB="$quarry_module"
# Real PostgreSQL/PostGIS, PgBouncer and CockroachDB parity are separate,
# explicitly provisioned jobs; here every PostgreSQL, PgBouncer and
# CockroachDB test skips.
export QUARRY_POSTGRES_DSN='' QUARRY_POSTGIS_DSN='' QUARRY_REQUIRE_PG=''
export QUARRY_PGBOUNCER_TRANSACTION_DSN='' QUARRY_PGBOUNCER_STATEMENT_DSN='' QUARRY_REQUIRE_PGBOUNCER=''
export QUARRY_COCKROACH_DSN='' QUARRY_REQUIRE_COCKROACH=''

# The archives describe the working tree, so their sums differ from a
# published release's. modarchive leaves the archived modules' sums out of
# each archive's go.sum; a go mod tidy of the archive records the
# candidates' own, so the comparison with the source's go.sum leaves
# quarry's modules out of both.
without_quarry_sums() {
  awk -v prefix="$quarry_module" '$1 != prefix && index($1, prefix "/") != 1 { print }' "$1"
}

version=
while IFS=$'\t' read -r module module_version source; do
  if [[ -n $version && $module_version != "$version" ]]; then
    echo "quarry-release-check: $module is at $module_version, quarry's other modules at $version: they release at one version" >&2
    exit 1
  fi
  version=$module_version
  if [[ $module == "$client_module" ]]; then
    continue
  fi
  name=${module//\//-}
  echo "quarry-release-check: $module@$version"
  (
    mkdir "$scratch/consumer-$name"
    cd "$scratch/consumer-$name"
    go mod init example.com/consumer
    go get "$module@$version"
    go vet -tags=unit "$module/..."
    go test -tags=unit -count=1 "$module/..."
    go test -tags=integration -count=1 -timeout=15m "$module/..."
    # Dependencies resolve through the public proxy alone, so a private
    # module cannot download; within the owner's namespace only this
    # repository's modules are public, and quarry may depend on no other.
    go list -deps -f '{{with .Module}}{{.Path}}{{end}}' "$module/..." | sort -u |
      awk '/^github\.com\/ashtonian\// && !/^github\.com\/ashtonian\/pkg(\/|$)/ {print "dependency outside this repository: " $0 > "/dev/stderr"; bad=1} END {exit bad}'
    go list -m -f '{{if .Replace}}unexpected replacement{{end}}' all | awk 'NF {exit 1}'
    # No module or test links a cgo package: a cgo driver one test needs is
    # a requirement in every consumer's module graph and vulnerability scan.
    go list -deps -test -tags=unit,integration -f '{{if and (not .Standard) .CgoFiles}}{{.ImportPath}}{{end}}' "$module/..." | sort -u |
      awk -v module="$module" 'NF {print "cgo package in " module " or its tests: " $0 > "/dev/stderr"; bad=1} END {exit bad}'
    case $module in
    "$quarry_module" | "$quarry_module/quarrymem")
      # quarry requires no database driver, nor does the memory provider,
      # which runs no SQL: a consumer's module graph holds one only through
      # the SQL provider module it requires.
      go list -m all | awk -v module="$module" '/^(github\.com\/jackc\/|modernc\.org\/)/ {print module " requires a database driver: " $0 > "/dev/stderr"; bad=1} END {exit bad}'
      ;;
    *)
      # A SQL provider links no package of the memory provider.
      go list -deps "$module/..." | awk -v memory="$quarry_module/quarrymem" '$0 == memory || index($0, memory "/") == 1 {print "a SQL provider links the memory provider: " $0 > "/dev/stderr"; bad=1} END {exit bad}'
      ;;
    esac
    if [[ $module != "$quarry_module" ]]; then
      # A provider built against another release of quarry fails to compile,
      # naming both releases: quarry's next minor release here.
      other="$scratch/quarry-other-$name"
      cp -R "$(go list -m -f '{{.Dir}}' "$quarry_module")" "$other"
      chmod -R u+w "$other"
      release="$other/internal/backend/release.go"
      minor=$(awk '/x-release-please-minor/ { print $4 }' "$release")
      sed -i.orig "s/^const ReleaseMinor = $minor /const ReleaseMinor = $((minor + 1)) /" "$release"
      cp go.mod go.mod.orig
      go mod edit -replace "$quarry_module=$other"
      if go build "$module" 2> guard.txt; then
        echo "quarry-release-check: $module built against quarry at another release" >&2
        exit 1
      fi
      if ! grep -q "contract.go:.*\[[0-9]*\]\[$minor\]\[[0-9]*\]struct{}) as \[[0-9]*\]\[$((minor + 1))\]\[[0-9]*\]struct{} value" guard.txt; then
        echo "quarry-release-check: $module's build against another release of quarry failed without naming both releases:" >&2
        cat guard.txt >&2
        exit 1
      fi
      mv go.mod.orig go.mod
    fi

    downloaded=$(go list -m -f '{{.Dir}}' "$module")
    cp -R "$downloaded" "$scratch/tidy-$name"
    chmod -R u+w "$scratch/tidy-$name"
    cd "$scratch/tidy-$name"
    go mod tidy
    cmp go.mod "$source/go.mod"
    diff -u <(without_quarry_sums "$source/go.sum") <(without_quarry_sums go.sum)
  )
done < "$scratch/modules.tsv"

# quarry's README quick start runs on SQLite through quarrysql.
mkdir "$scratch/quickstart"
cd "$scratch/quickstart"
go mod init example.com/quarry-quickstart
go get "$quarry_module@$version" "$quarry_module/quarrysql@$version"
readme="$(go list -m -f '{{.Dir}}' "$quarry_module")/README.md"
awk '/^```go$/{code=1;next} /^```$/{if(code)exit} code{print}' "$readme" > main.go
go run . > actual.txt
awk '/^```text$/{output=1;next} /^```$/{if(output)exit} output{print}' "$readme" > expected.txt
diff -u expected.txt actual.txt
