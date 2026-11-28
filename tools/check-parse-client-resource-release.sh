#!/usr/bin/env bash
# Validate the resource client's module archive through a fresh consumer with
# no workspace replacements: parse/client and httpx resolve at the released
# versions its go.mod requires, so a use of their unreleased API fails here,
# and its module graph holds no parse server module.
set -euo pipefail

repo_root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
scratch=$(mktemp -d)
trap 'chmod -R u+w "$scratch" 2>/dev/null; rm -rf "$scratch"' EXIT
(
  cd "$repo_root/tools/modarchive"
  GOWORK=off go run . -out "$scratch/proxy" \
    -manifest "$repo_root/.release-please-manifest.json" "$repo_root/parse/client/resource"
) > "$scratch/module.tsv"
IFS=$'\t' read -r module version source < "$scratch/module.tsv"

# -trimpath keeps the scratch module cache's path out of build cache keys,
# so the consumer's dependencies hit the shared build cache.
export GOWORK=off GOTOOLCHAIN=local GOFLAGS='-mod=mod -modcacherw -trimpath'
export GOMODCACHE="$scratch/modcache" GOPROXY="file://$scratch/proxy,https://proxy.golang.org"
# GOENV=off keeps the user's go env file out: an empty variable does not
# override it, and a GOPRIVATE there adds a cache-only lookup pass that
# answers a nested module's path with its cached parent.
export GOENV=off GOPRIVATE= GONOPROXY= GONOSUMDB="$module"
mkdir "$scratch/consumer"
cd "$scratch/consumer"
go mod init example.com/parse-client-resource-consumer
go get "$module@$version"
go vet -tags=unit "$module/..."
# The tests that read parse's recorded wire skip here: the archive does not
# carry parse's testdata.
go test -tags=unit -count=1 "$module/..."
go list -m -f '{{if .Replace}}unexpected replacement{{end}}' all | awk 'NF {exit 1}'
# A generated SDK links the resource client, parse/client's wire types and
# httpx's transports, and no parse server code: no module beyond these
# supplies a package it links, and the parse server module is not in the
# module graph at all.
linked="$module github.com/ashtonian/pkg/parse/client github.com/ashtonian/pkg/httpx github.com/sony/gobreaker/v2 golang.org/x/time"
go list -deps -f '{{with .Module}}{{.Path}}{{end}}' "$module" | sort -u |
  awk -v linked="$linked" 'BEGIN {n = split(linked, m, " "); for (i = 1; i <= n; i++) ok[m[i]] = 1}
    NF && !ok[$0] {print "unexpected dependency: " $0 > "/dev/stderr"; bad=1} END {exit bad}'
go list -m all | awk '$1 == "github.com/ashtonian/pkg/parse" {print "the module graph holds the parse server module" > "/dev/stderr"; bad=1} END {exit bad}'

# The README's quick start builds against the released requirements; it
# needs a server to run.
downloaded=$(go list -m -f '{{.Dir}}' "$module")
awk '/^```go$/{code=1;next} /^```$/{if(code)exit} code{print}' "$downloaded/README.md" > main.go
go vet .
go build -o /dev/null .
cp -R "$downloaded" "$scratch/tidy"
chmod -R u+w "$scratch/tidy"
cd "$scratch/tidy"
go mod tidy -diff
