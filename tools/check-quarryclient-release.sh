#!/usr/bin/env bash
# Validate the resource client's module archive through a fresh consumer with
# no workspace replacements. quarry/client releases with it at one version,
# so its archive of the working tree serves the version the resource client
# requires; httpx resolves at the released version its go.mod requires, so a
# use of httpx's unreleased API fails here. The module graph holds no quarry
# server module.
set -euo pipefail

repo_root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
scratch=$(mktemp -d)
trap 'chmod -R u+w "$scratch" 2>/dev/null; rm -rf "$scratch"' EXIT
client_module=github.com/ashtonian/pkg/quarry/client
module=$client_module/quarryclient
GOWORK=off go run "${MODARCHIVE:?the pinned modarchive, which make exports: run this through make}" -out "$scratch/proxy" \
  -manifest "$repo_root/.release-please-manifest.json" "$repo_root/quarry/client" "$repo_root/quarry/client/quarryclient" > "$scratch/modules.tsv"
version=$(awk -F '\t' -v module="$module" '$1 == module {print $2}' "$scratch/modules.tsv")
client_version=$(awk -F '\t' -v module="$client_module" '$1 == module {print $2}' "$scratch/modules.tsv")
if [[ -z $version || $version != "$client_version" ]]; then
  echo "quarryclient-release-check: $module is at ${version:-no version}, $client_module at ${client_version:-no version}: they release at one version" >&2
  exit 1
fi

# -trimpath keeps the scratch module cache's path out of build cache keys,
# so the consumer's dependencies hit the shared build cache.
export GOWORK=off GOTOOLCHAIN=local GOFLAGS='-mod=mod -modcacherw -trimpath'
export GOMODCACHE="$scratch/modcache" GOPROXY="file://$scratch/proxy,https://proxy.golang.org"
# GOENV=off keeps the user's go env file out: an empty variable does not
# override it, and a GOPRIVATE there adds a cache-only lookup pass that
# answers a nested module's path with its cached parent. The pattern covers
# both archives' modules.
export GOENV=off GOPRIVATE= GONOPROXY= GONOSUMDB="$client_module"
mkdir "$scratch/consumer"
cd "$scratch/consumer"
go mod init example.com/quarryclient-consumer
go get "$module@$version"
go vet -tags=unit "$module/..."
# The tests that read quarry's recorded wire skip here: the archive does not
# carry quarry's testdata.
go test -tags=unit -count=1 "$module/..."
go list -m -f '{{if .Replace}}unexpected replacement{{end}}' all | awk 'NF {exit 1}'
# A generated SDK links the resource client, quarry/client's wire types and
# httpx's transports, and no quarry server code: no module beyond these
# supplies a package it links, and the quarry server module is not in the
# module graph at all.
linked="$module github.com/ashtonian/pkg/quarry/client github.com/ashtonian/pkg/httpx github.com/sony/gobreaker/v2 golang.org/x/time"
go list -deps -f '{{with .Module}}{{.Path}}{{end}}' "$module" | sort -u |
  awk -v linked="$linked" 'BEGIN {n = split(linked, m, " "); for (i = 1; i <= n; i++) ok[m[i]] = 1}
    NF && !ok[$0] {print "unexpected dependency: " $0 > "/dev/stderr"; bad=1} END {exit bad}'
go list -m all | awk '$1 == "github.com/ashtonian/pkg/quarry" {print "the module graph holds the quarry server module" > "/dev/stderr"; bad=1} END {exit bad}'

# The README's quick start builds against the released requirements; it
# needs a server to run.
downloaded=$(go list -m -f '{{.Dir}}' "$module")
awk '/^```go$/{code=1;next} /^```$/{if(code)exit} code{print}' "$downloaded/README.md" > main.go
go vet .
go build -o /dev/null .
# The module's go.sum carries no sums for quarry/client, which releases with
# it at one version: the archive here describes the working tree, so its sums
# differ from the release's.
without_client_sums() {
  awk -v module="$client_module" '$1 != module { print }' "$1"
}
cp -R "$downloaded" "$scratch/tidy"
chmod -R u+w "$scratch/tidy"
cd "$scratch/tidy"
go mod tidy
cmp go.mod "$downloaded/go.mod"
diff -u <(without_client_sums "$downloaded/go.sum") <(without_client_sums go.sum)
