#!/usr/bin/env bash
# Record the benchmarks and profiles of every quarry package that has benchmarks.
#
#   tools/bench-quarry.sh --list        the packages, one ./dir per line
#   tools/bench-quarry.sh [out-dir]     (default quarry-benchmarks)
#
# Packages are found, not listed: every test file go list selects under a
# lane's build tag is searched for benchmark functions, so a new benchmark is
# recorded without editing this script. CI's change scope keeps a static copy
# of the list, which tools/test_ci_quarry_benchmarks.py holds to --list.
#
# Two lanes run. The unit lane is every package with benchmarks in its
# unit-tagged test files. The integration lane is every package with
# benchmarks in its integration-tagged test files: each provider's database
# workload (BenchmarkWorkload, quarry/internal/corpus), which reads the
# databases the integration tests do, QUARRY_POSTGRES_DSN and
# QUARRY_COCKROACH_DSN; with QUARRY_REQUIRE_PG=1 and QUARRY_REQUIRE_COCKROACH=1
# a missing one fails instead of skipping its provider.
#
# go test profiles one package at a time, so each runs on its own and writes
# out-dir/<package dir>/ (unit) or out-dir/integration/<package dir>/:
#   benchmarks.txt   the -bench -benchmem output, as benchstat reads it
#   cpu.pprof        -cpuprofile
#   allocs.pprof     -memprofile: the allocations the benchmarks sampled
#   plans/           integration only: every plan the workload judged
#                    (QUARRY_WORKLOAD_PLANS), one file per engine, case,
#                    statement and plan kind
# The profiles carry their symbols; the test binaries are not kept.
# BENCH_COUNT (default 3) and BENCH_TIME (default 1s) set -count and -benchtime.
# Every package runs even after one fails; the script then exits 1.
set -euo pipefail

list=false
out=quarry-benchmarks
case ${1:-} in
--list) list=true ;;
"") ;;
*) out=$1 ;;
esac
case $out in
/*) ;;
*) out=$PWD/$out ;;
esac
count=${BENCH_COUNT:-3}
benchtime=${BENCH_TIME:-1s}
cd "$(dirname "$0")/.."

# Every module of the repository is published at this path plus its directory.
repository=github.com/ashtonian/pkg/
# gofmt starts each top-level declaration at the beginning of a line, and a
# benchmark's name continues after Benchmark with anything but a lowercase letter.
benchmark='^func Benchmark([A-Z0-9_][[:alnum:]_]*)?\('

# Every workspace module under quarry/ is listed as a pattern of its own: a
# directory pattern stops at a nested module, so ./quarry/... misses the
# provider modules.
parse_modules() {
	go list -m -f '{{.Path}}' | sed -n "s|^${repository}\(quarry\(/.*\)\{0,1\}\)$|./\1/...|p"
}

# benchmarked TAG: the packages with benchmarks in the test files go list
# selects under TAG whose build constraint names it; the unit lane also takes
# a file with no constraint, which every lane compiles.
benchmarked() {
	local tag=$1
	local names="^//go:build (.*[^![:alnum:]_])?${tag}([^[:alnum:]_]|$)"
	# shellcheck disable=SC2046 # one pattern per module
	go list -tags="$tag" \
		-f '{{range .TestGoFiles}}{{$.ImportPath}} {{$.Dir}}/{{.}}{{"\n"}}{{end}}{{range .XTestGoFiles}}{{$.ImportPath}} {{$.Dir}}/{{.}}{{"\n"}}{{end}}' \
		$(parse_modules) |
		while read -r pkg file; do
			if ! grep -qE "$benchmark" "$file"; then
				continue
			fi
			if grep -qE "$names" "$file" || { [ "$tag" = unit ] && ! grep -q '^//go:build ' "$file"; }; then
				echo "./${pkg#"$repository"}"
			fi
		done |
		LC_ALL=C sort -u
}

unit=$(benchmarked unit)
integration=$(benchmarked integration)
if [ -z "$unit" ]; then
	echo "::error::no quarry package has benchmarks under the unit tag"
	exit 1
fi
if [ -z "$integration" ]; then
	echo "::error::no quarry package has benchmarks under the integration tag"
	exit 1
fi
if $list; then
	printf '%s\n%s\n' "$unit" "$integration" | LC_ALL=C sort -u
	exit 0
fi

if [ -n "$(ls -A "$out" 2>/dev/null)" ]; then
	echo "::error::$out is not empty; its profiles would mix with this run's"
	exit 1
fi
binaries=$(mktemp -d)
trap 'rm -rf "$binaries"' EXIT

failed=()
# record TAG DIR PKG: PKG's TAG benchmarks and profiles into DIR.
record() {
	local tag=$1 dir=$2 pkg=$3
	mkdir -p "$dir"
	echo "::group::$tag $pkg"
	if ! go test -tags="$tag" -run '^$' -bench . -benchmem -count="$count" -benchtime="$benchtime" \
		-cpuprofile="$dir/cpu.pprof" -memprofile="$dir/allocs.pprof" -o "$binaries/bench.test" \
		"$pkg" | tee "$dir/benchmarks.txt"; then
		failed+=("$tag $pkg")
	fi
	echo "::endgroup::"
}
for pkg in $unit; do
	record unit "$out/${pkg#./}" "$pkg"
done
for pkg in $integration; do
	dir=$out/integration/${pkg#./}
	QUARRY_WORKLOAD_PLANS=$dir/plans record integration "$dir" "$pkg"
done

if [ ${#failed[@]} -gt 0 ]; then
	printf '::error::benchmarks failed: %s\n' "${failed[@]}"
	exit 1
fi
echo "recorded the benchmarks and profiles of $(echo "$unit" | wc -l | tr -d ' ') unit and $(echo "$integration" | wc -l | tr -d ' ') integration packages in $out"
