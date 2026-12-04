#!/usr/bin/env bash
# Exercise the same standalone module contents a downstream caller downloads.
set -euo pipefail

repo_root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
tmp=$(mktemp -d)
trap 'chmod -R u+w "$tmp" 2>/dev/null; rm -rf "$tmp"' EXIT
module=github.com/ashtonian/pkg/gowalker
GOWORK=off go run "${MODARCHIVE:?the pinned modarchive, which make exports: run this through make}" -out "$tmp/proxy" \
  -manifest "$repo_root/.release-please-manifest.json" "$repo_root/gowalker" > "$tmp/module.tsv"
IFS=$'\t' read -r module version source < "$tmp/module.tsv"

# -trimpath keeps the scratch module cache's path out of build cache keys,
# so the consumer's dependencies hit the shared build cache.
export GOWORK=off GOTOOLCHAIN=local GOFLAGS='-mod=mod -modcacherw -trimpath'
export GOMODCACHE="$tmp/modcache" GOPROXY="file://$tmp/proxy"
# GOENV=off keeps the user's go env file out: an empty variable does not
# override it, and a GOPRIVATE there adds a cache-only lookup pass that
# answers a nested module's path with its cached parent.
export GOENV=off GOPRIVATE= GONOPROXY= GONOSUMDB="$module"
mkdir "$tmp/consumer"
cd "$tmp/consumer"
go mod init example.com/gowalker-consumer
go get "$module@$version"
go vet "$module/..."
go test -count=1 "$module/..."
# The quick start is copied verbatim from the archive, not the working tree.
downloaded=$(go list -m -f '{{.Dir}}' "$module")
awk '/^```go$/{code=1;next} /^```$/{if(code)exit} code{print}' "$downloaded/README.md" > main.go
go run . > output.txt
awk '/^```text$/{output=1;next} /^```$/{if(output)exit} output{print}' "$downloaded/README.md" > expected.txt
diff -u expected.txt output.txt
# Every usage example is a complete program paired with its expected output.
awk -v dir="$tmp" '
  /^```go$/ { n++; mode="go"; next }
  /^```text$/ { mode="txt"; next }
  /^```$/ { mode=""; next }
  mode != "" { print > (dir "/usage-" n "." mode) }
' "$downloaded/docs/usage.md"
for program in "$tmp"/usage-*.go; do
  go run "$program" > "$tmp/actual.txt"
  diff -u "${program%.go}.txt" "$tmp/actual.txt"
done
go list -m -f '{{if .Replace}}unexpected replacement{{end}}' "$module" | \
  awk 'NF {exit 1}'
cp -R "$downloaded" "$tmp/tidy"
cd "$tmp/tidy"
go mod tidy -diff
