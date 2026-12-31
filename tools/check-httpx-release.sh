#!/usr/bin/env bash
# Validate the files a module consumer downloads, including nested modules.
set -euo pipefail

repo_root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
tmp=$(mktemp -d)
trap 'chmod -R u+w "$tmp" 2>/dev/null; rm -rf "$tmp"' EXIT
modules=(httpx httpx/oauth2 httpx/codec/cbor httpx/codec/msgpack httpx/codec/proto httpx/compress/brotli httpx/metrics/prometheus)
httpx_module=github.com/ashtonian/pkg/httpx

# The manifest holds each module's version. Before its first public release,
# 0.0.0 is a bootstrap marker and the candidate version is 0.1.0.
GOWORK=off go run "${MODARCHIVE:?the pinned modarchive, which make exports: run this through make}" -out "$tmp/proxy" \
  -manifest "$repo_root/.release-please-manifest.json" \
  "${modules[@]/#/$repo_root/}" > "$tmp/modules.tsv"

httpx_version=$(awk -F '\t' -v module="$httpx_module" '$1 == module { print $2 }' "$tmp/modules.tsv")
if [[ -z $httpx_version ]]; then
  echo 'httpx-release-check: missing core candidate version' >&2
  exit 1
fi

upstream=$(go env GOPROXY)
# -trimpath keeps the scratch module cache's path out of build cache keys,
# so the consumer's dependencies hit the shared build cache.
export GOWORK=off GOFLAGS='-mod=mod -modcacherw -trimpath' GOMODCACHE="$tmp/modcache"
# GOENV=off keeps the user's go env file out: an empty variable does not
# override it, and a GOPRIVATE there adds a cache-only lookup pass that
# answers a nested module's path with its cached parent.
export GOENV=off GOPRIVATE='' GONOPROXY='' GONOSUMDB="$httpx_module"
export GOPROXY="file://$tmp/proxy,$upstream"

# These ZIPs describe the working tree, so their sums can differ from an
# existing tag. modarchive leaves them out of the archives' go.sum; an
# example copied from the checkout loses them here, and tracked sums stay put.
clear_httpx_sums() {
  if [[ -f go.sum ]]; then
    awk -v prefix="$httpx_module" \
      '$1 != prefix && index($1, prefix "/") != 1 { print }' go.sum > go.sum.tmp
    mv go.sum.tmp go.sum
  fi
}

while IFS=$'\t' read -r module version source; do
  name=${module//\//-}
  consumer="$tmp/consumer-$name"
  mkdir -p "$consumer"
  echo "httpx-release-check: $module@$version"
  (
    cd "$consumer"
    go mod init example.com/consumer
    go get "$module@$version"
    go build "$module/..."
    go vet -tags=unit "$module/..."
    go test -tags=unit -count=1 "$module/..."
    go vet -tags=integration "$module/..."
    go test -tags=integration -count=1 "$module/..."
    if [[ $module == "$httpx_module/codec/msgpack" ]]; then
      # native decodes MessagePack for programs that make no HTTP requests,
      # so it must link neither httpx nor its parent.
      go list -deps "$module/native" |
        awk -v httpx="$httpx_module" -v parent="$module" '$0 == httpx || $0 == parent {print "native imports " $0 > "/dev/stderr"; bad=1} END {exit bad}'
    fi

    # Tidy a copy of the downloaded module. Its go.mod must already be tidy;
    # synthetic working-tree checksums must not be written into the checkout.
    downloaded=$(go list -m -f '{{.Dir}}' "$module")
    cp -R "$downloaded" "$tmp/tidy-$name"
    chmod -R u+w "$tmp/tidy-$name"
    cd "$tmp/tidy-$name"
    go mod tidy
    cmp go.mod "$source/go.mod"
  )
done < "$tmp/modules.tsv"

for example in examples/gin examples/tracing internal/bench; do
  name=${example//\//-}
  tags=integration
  if [[ $example == examples/gin ]]; then
    tags=unit,integration
  fi
  cp -R "$repo_root/httpx/$example" "$tmp/$name"
  echo "httpx-release-check: $example"
  (
    cd "$tmp/$name"
    # Benchmarks normally measure the local tree. This check exercises their
    # code against the same archives as a downstream consumer instead.
    go mod edit -dropreplace "$httpx_module" -require "$httpx_module@$httpx_version"
    clear_httpx_sums
    go mod tidy
    selected=$(go list -m -f '{{.Version}}{{if .Replace}} (replaced){{end}}' "$httpx_module")
    if [[ $selected != "$httpx_version" ]]; then
      echo "httpx-release-check: $example selected $selected, expected $httpx_version" >&2
      exit 1
    fi
    cmp "$tmp/proxy/$httpx_module/@v/$httpx_version.zip" \
      "$GOMODCACHE/cache/download/$httpx_module/@v/$httpx_version.zip"
    echo "httpx-release-check: $example uses the $httpx_module@$selected candidate archive"
    go build -tags="$tags" ./...
    go vet -tags="$tags" ./...
    if [[ $example == internal/bench ]]; then
      # Execute each benchmark once to catch broken fixtures. These timings
      # are smoke checks, not comparable performance measurements.
      go test -tags=integration -count=1 -run '^$' -bench . -benchtime=1x ./...
    else
      go test -tags="$tags" -count=1 ./...
    fi
  )
done
