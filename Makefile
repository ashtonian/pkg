# Published modules. Each has its own go.mod, tags and releases.
CORE_MODULES := gowalker jsonvalue gitx
CONFIG_MODULES := config config/kongprovider
HTTPX_MODULES := httpx httpx/oauth2 httpx/codec/msgpack httpx/codec/proto httpx/compress/brotli
NATIVE_MODULES := process state onepassword
# parse and its provider modules, which release together at one version;
# parse/internal/pgxconn is the pgx transport the PostgreSQL and CockroachDB
# providers share.
PARSE_MODULES := parse parse/internal/pgxconn parse/parsepgx parse/parsecrdb parse/parsesql parse/parsememory
# The modules whose integration tests run on CockroachDB, in its own CI job;
# the rest run on SQLite and PostgreSQL.
PARSE_COCKROACH_MODULES := parse/parsecrdb
# The Go request builder and wire types (standard library only), and the
# resource client over it and httpx: no SQL suites.
PARSE_CLIENT_MODULES := parse/client parse/client/resource
TAGGED_MODULES := $(HTTPX_MODULES) $(PARSE_MODULES) $(PARSE_CLIENT_MODULES) $(NATIVE_MODULES)
MODULES := $(CORE_MODULES) $(CONFIG_MODULES) $(TAGGED_MODULES)
# Programs that use the published modules; tested, never published.
COOKBOOK := config/examples/cookbook
PARSE_EXAMPLE := parse/examples/server
# Staticcheck runs on Go 1.27.4 or later whatever toolchain vets. Earlier 1.27
# releases write export data with a type's generic methods moved last, so its
# facts for every method declared after a generic one belong to another method
# (golang/go#82106), and SA4023 can panic on them.
STATICCHECK := GOTOOLCHAIN=go1.27.4 go run honnef.co/go/tools/cmd/staticcheck@v0.8.2
# go fix's fixers come with the toolchain, so the check pins the same release.
# Three fixers are off. embedlit flattens literals of embedded structs, which
# the tests of promoted fields spell out on purpose. omitzero deletes omitempty
# from struct-typed fields, where only encoding/json ignores it: config's JSON
# Schema and parse's patch decoding read it, and their tests pin that. stditerators
# turns Value.Field(i) walks into Value.Fields(), which also builds each field's
# StructField: about ten times the cost of the walk it replaces.
GOFIX := GOTOOLCHAIN=go1.27.4 go fix -embedlit=false -omitzero=false -stditerators=false
GOFMT = $(shell GOTOOLCHAIN=go1.27.4 go env GOROOT)/bin/gofmt
LINT_TOOLCHAIN ?= $(CURDIR)/tools/lint-toolchain
# wazero runs the memory provider's tests as a WASI module. It is built for the
# host: go test's -exec runs it with the GOOS and GOARCH of the test build.
WAZERO := env -u GOOS -u GOARCH go run github.com/tetratelabs/wazero/cmd/wazero@v1.12.0
# actionlint checks every workflow: its YAML, its expressions and the contexts
# they read, reusable workflows' inputs, secrets and permissions, and runner
# labels, the self-hosted ones from .github/actionlint.yaml. Its shellcheck and
# pyflakes passes are off: each runs whichever shellcheck or pyflakes the host
# installed, or none, so a run's result would depend on the host.
ACTIONLINT := go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12 -shellcheck= -pyflakes=
# Empty: golangci-lint reports only the issues on lines changed since the merge
# base with origin/main (.lint-overlay.json). 1: every issue.
LINT_ALL ?=
GOLANGCI_LINT := GOTOOLCHAIN=go1.27.4 $(LINT_TOOLCHAIN) run$(if $(LINT_ALL), --new-from-merge-base=)
# The race build instruments every package, modernc.org/sqlite included, at
# about five times the SQLite-backed suites' time. Excluding one package
# (-gcflags=<pkg>=-race=false) leaves the linker its uninstrumented copies of
# generic code every package shares, sync.Map's among them, so the detector
# would report a correct publish through any sync.Map in the binary as a race.
RACE := -race
# Every published module's release check; CI passes only the changed ones.
RELEASE_CHECKS := gitx-release-check config-release-check kongprovider-release-check native-release-check jsonvalue-release-check gowalker-release-check httpx-release-check parse-release-check parse-client-release-check parse-client-resource-release-check
MODULE_PATH := github.com/ashtonian/pkg
# The GitHub repository, owner/name, that the release tools read GitHub's API for.
GITHUB_REPO := $(MODULE_PATH:github.com/%=%)
# The packages the test and lint targets cover: "all", or the import paths CI's
# change scope reaches (go-ci-actions scope's go-args).
PACKAGES ?= all
# go test's count flag for the unit targets, whose tests read nothing the test
# cache cannot see. Empty: a package replays its last passing result while its
# test binary and the environment variables and files its tests read are
# unchanged. -count=1 reruns every test; the nightly run sets it.
UNIT_TEST_COUNT ?=
# $(call module-packages,<module dir>): its covered packages: the import paths
# under it, less those of the workspace modules nested inside it.
module-packages = $(filter-out $(foreach n,$(filter $(1)/%,$(MODULES)),$(MODULE_PATH)/$(n) $(MODULE_PATH)/$(n)/%),$(filter $(MODULE_PATH)/$(1) $(MODULE_PATH)/$(1)/%,$(PACKAGES)))
# $(call packages,<module dirs>,<build tags>): those modules' covered packages
# under the tags, as go command arguments from the repository root. A ./...
# pattern skips a package whose files the tags all exclude, but go refuses one
# named explicitly, so an explicit list keeps only the packages with a file.
packages = $(strip $(if $(filter all,$(PACKAGES)),$(foreach m,$(1),./$(m)/...),$(call buildable,$(foreach m,$(1),$(call module-packages,$(m))),$(2))))
# $(call buildable,<packages>,<build tags>): the import paths among them with a
# Go file under the tags, and their path/... patterns as they are.
buildable = $(call buildable-paths,$(filter-out %/...,$(1)),$(2)) $(filter %/...,$(1))
buildable-paths = $(if $(strip $(1)),$(shell go list -e -tags='$(2)' -f '{{if or .GoFiles .CgoFiles .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}' $(1)))
# $(call scoped,<command and flags>,<module dirs>[,<build tags>]): run it with
# the tags over their covered packages; a change that reaches none of them runs
# nothing.
scoped = $(call scoped-over,$(strip $(1))$(if $(3), -tags=$(3)),$(2),$(call packages,$(2),$(3)))
scoped-over = $(if $(3),$(1) $(3),@echo "no covered packages in $(strip $(2))")
# $(call lint-dirs,<packages>): golangci-lint takes directories, not import
# paths: ./ patterns as they are, and each import path's directory.
lint-dirs = $(strip $(filter ./%,$(1)) $(if $(filter-out ./%,$(1)),$(shell go list -e -f '{{.Dir}}' $(filter-out ./%,$(1)))))
UNTAGGED_MODULES := $(CORE_MODULES) $(CONFIG_MODULES)
LINT_TAGS := unit,integration

.PHONY: test test-native-unit test-native-integration native-release-check test-gitx test-jsonvalue jsonvalue-release-check test-gowalker gowalker-release-check test-config test-httpx-unit test-httpx-integration test-parse-unit test-parse-integration parse-postgres-up parse-postgres-down test-parse-cockroach test-parse-cross-server parse-cockroach-up parse-cockroach-down test-parse-sdk parse-sdk-release-check parse-sdk-registry-check parse-release-check test-parse-client parse-client-release-check parse-client-resource-release-check lint release-check gitx-release-check config-release-check kongprovider-release-check httpx-release-check cookbook-check parse-example-check cookbook-integration cookbook-postgres-up cookbook-postgres-down tool-check release-please-check release-pr-check release-merge ci

## test: every published module from the working tree (go.work), race detector on.
## The unit targets take UNIT_TEST_COUNT; -count=1 where a test depends on state
## the test cache cannot see: processes it starts, the installed git, servers,
## files outside its module.
test: test-native-unit test-native-integration test-gitx test-jsonvalue test-gowalker test-config test-httpx-unit test-httpx-integration test-parse-race-all test-parse-wasip1 test-parse-integration test-parse-client test-parse-sdk

test-native-unit:
	$(call scoped,go test $(RACE) $(UNIT_TEST_COUNT),$(NATIVE_MODULES),unit)

test-native-integration:
	$(call scoped,go test $(RACE) -count=1 -timeout=2m,$(NATIVE_MODULES),integration)

native-release-check:
	bash tools/check-native-release.sh

test-gitx:
	$(call scoped,go test $(RACE) -count=1,gitx)

test-jsonvalue:
	$(call scoped,go test $(RACE) $(UNIT_TEST_COUNT),jsonvalue)

jsonvalue-release-check:
	bash tools/check-jsonvalue-release.sh

test-gowalker:
	$(call scoped,go test $(RACE) $(UNIT_TEST_COUNT),gowalker)

test-config:
	$(call scoped,go test $(RACE) $(UNIT_TEST_COUNT),$(CONFIG_MODULES))

# HTTPx uses build tags: an untagged go test would skip all its tests.
test-httpx-unit:
	$(call scoped,go test $(RACE) $(UNIT_TEST_COUNT),$(HTTPX_MODULES),unit)

test-httpx-integration:
	$(call scoped,go test $(RACE) -count=1,$(HTTPX_MODULES),integration)

.PHONY: test-parse-race test-parse-race-all test-parse-wasip1 lint-cookbook lint-workflows fix

## test-parse-unit: parse unit tests, without the race detector.
test-parse-unit:
	$(call scoped,go test $(UNIT_TEST_COUNT),$(PARSE_MODULES),unit)

## test-parse-race: under the race detector, the parse tests that run its code
## on several goroutines (files tagged concurrency). Parse starts no goroutines
## of its own, so only these can race; the rest would cost a race build of
## parse's large test package for no coverage.
test-parse-race:
	$(call scoped,go test $(RACE) $(UNIT_TEST_COUNT),$(PARSE_MODULES),concurrency)

## test-parse-race-all: every parse unit test under the race detector.
test-parse-race-all:
	$(call scoped,go test $(RACE) $(UNIT_TEST_COUNT),$(PARSE_MODULES),unit)

## test-parse-wasip1: the memory provider's unit tests built for GOOS=wasip1
## GOARCH=wasm and run under wazero with no directory preopened, so a test that
## reaches the filesystem fails: the provider needs no filesystem and no driver.
## wasm has no preemption, so a goroutine that spins hangs the run: go test
## kills it a minute past -timeout.
test-parse-wasip1: export GOOS := wasip1
test-parse-wasip1: export GOARCH := wasm
test-parse-wasip1:
	$(call scoped,go test -exec '$(WAZERO) run' $(UNIT_TEST_COUNT) -timeout=5m,parse/parsememory,unit)

# SQLite always runs. Supply PARSE_POSTGRES_DSN and PARSE_POSTGIS_DSN for SQL parity.
test-parse-integration:
	$(call scoped,go test $(RACE) -count=1 -timeout=15m,$(filter-out $(PARSE_COCKROACH_MODULES),$(PARSE_MODULES)),integration)

## test-parse-cockroach: the CockroachDB provider's integration tests, its
## corpus run included, on the server PARSE_COCKROACH_DSN names
## (parse-cockroach-up). They skip without it, unless PARSE_REQUIRE_COCKROACH=1.
test-parse-cockroach:
	$(call scoped,go test $(RACE) -count=1 -timeout=20m,$(PARSE_COCKROACH_MODULES),integration)

## test-parse-cross-server: the pgx providers' tests that need both servers,
## each provider's New refusing the other's, on PARSE_POSTGRES_DSN and
## PARSE_COCKROACH_DSN. Each skips without its other server, as the
## single-server suites run it, unless PARSE_REQUIRE_PG=1 and
## PARSE_REQUIRE_COCKROACH=1, as CI's parse-example job runs it.
test-parse-cross-server:
	$(call scoped,go test $(RACE) -count=1 -timeout=5m -run '^TestNew_RefusesA(PostgreSQL|CockroachDB)Server$$',parse/parsepgx parse/parsecrdb,integration)

# The PostgreSQL integration server: one PostGIS server serves both DSN
# variables, as in CI. postgis/postgis publishes amd64 images only, so arm64
# hosts run it emulated.
PARSE_PG_IMAGE ?= postgis/postgis:18-3.6
PARSE_PG_NAME ?= parse-postgres
PARSE_PG_PORT ?= 55432
PARSE_PG_READY_SECONDS ?= 180
PARSE_PG_DSN = postgres://parse:parse@127.0.0.1:$(PARSE_PG_PORT)/parse?sslmode=disable
# PgBouncer in front of it in transaction and statement pool mode, as in CI.
PARSE_PGBOUNCER_IMAGE ?= edoburu/pgbouncer:v1.26.1-p0@sha256:488422e38cff912895d0d65d8963fcd306e6ac589a724398b6eb8e294e94d624
PARSE_PGBOUNCER_TRANSACTION_PORT ?= 56432
PARSE_PGBOUNCER_STATEMENT_PORT ?= 56433
PARSE_PGBOUNCER_DSN = postgres://parse:parse@127.0.0.1:$(1)/parse?sslmode=disable

## parse-postgres-up: start the PostgreSQL integration server and the
## PgBouncer servers in front of it, and print the exports that point the
## parse tests at them: eval "$(make -s parse-postgres-up)". A server that
## stops while starting, or is not ready in time, is removed with the others
## after its log is printed (tools/db-up.sh).
parse-postgres-up:
	@bash tools/db-up.sh --engine postgres --name '$(PARSE_PG_NAME)' --image '$(PARSE_PG_IMAGE)' --platform linux/amd64 \
		--port '$(PARSE_PG_PORT)' --user parse --ready-seconds '$(PARSE_PG_READY_SECONDS)' \
		--pgbouncer-image '$(PARSE_PGBOUNCER_IMAGE)' \
		--pgbouncer '$(PARSE_PG_NAME)-pgbouncer-transaction:$(PARSE_PGBOUNCER_TRANSACTION_PORT):transaction' \
		--pgbouncer '$(PARSE_PG_NAME)-pgbouncer-statement:$(PARSE_PGBOUNCER_STATEMENT_PORT):statement'
	@echo "export PARSE_POSTGRES_DSN='$(PARSE_PG_DSN)'"
	@echo "export PARSE_POSTGIS_DSN='$(PARSE_PG_DSN)'"
	@echo "export PARSE_PGBOUNCER_TRANSACTION_DSN='$(call PARSE_PGBOUNCER_DSN,$(PARSE_PGBOUNCER_TRANSACTION_PORT))'"
	@echo "export PARSE_PGBOUNCER_STATEMENT_DSN='$(call PARSE_PGBOUNCER_DSN,$(PARSE_PGBOUNCER_STATEMENT_PORT))'"

## parse-postgres-down: stop and remove the PostgreSQL integration server,
## its PgBouncer servers and their network.
parse-postgres-down:
	docker rm -f $(PARSE_PG_NAME) $(PARSE_PG_NAME)-pgbouncer-transaction $(PARSE_PG_NAME)-pgbouncer-statement
	if docker network inspect $(PARSE_PG_NAME)-net >/dev/null 2>&1; then docker network rm $(PARSE_PG_NAME)-net; fi

# The CockroachDB integration server, as CI's parse-cockroach job provisions
# it: one insecure node, pinned by digest (an index of amd64 and arm64
# images), its memory bounded, a quarter of it the node's cache and a
# quarter its SQL memory.
PARSE_CRDB_IMAGE ?= cockroachdb/cockroach:v26.4.1@sha256:13331054ac7b815bcf7d4396e3416d3ef53522be308b5c4a8155079f35fe58a1
PARSE_CRDB_NAME ?= parse-cockroach
PARSE_CRDB_PORT ?= 56257
PARSE_CRDB_MEMORY ?= 2g
PARSE_CRDB_READY_SECONDS ?= 120
PARSE_CRDB_DSN = postgresql://root@127.0.0.1:$(PARSE_CRDB_PORT)/parse?sslmode=disable

## parse-cockroach-up: start the CockroachDB integration server and print the
## export that points the parse tests at it: eval "$(make -s parse-cockroach-up)".
## A server that stops while starting, or is not ready in time, is removed
## after its log is printed (tools/db-up.sh).
parse-cockroach-up:
	@bash tools/db-up.sh --engine cockroachdb --name '$(PARSE_CRDB_NAME)' --image '$(PARSE_CRDB_IMAGE)' \
		--port '$(PARSE_CRDB_PORT)' --user parse --memory '$(PARSE_CRDB_MEMORY)' --ready-seconds '$(PARSE_CRDB_READY_SECONDS)'
	@echo "export PARSE_COCKROACH_DSN='$(PARSE_CRDB_DSN)'"

## parse-cockroach-down: stop and remove the CockroachDB integration server.
parse-cockroach-down:
	docker rm -f $(PARSE_CRDB_NAME)

## test-parse-client: parse/client's and parse/client/resource's unit tests,
## race detector on, against parse's recorded wire and corpora (parse/testdata).
## Always -count=1: parse/testdata is outside both modules, and go test's cache
## checks no file a test reads outside its module, so a changed corpus would
## replay the last passing result.
test-parse-client:
	$(call scoped,go test $(RACE) -count=1,$(PARSE_CLIENT_MODULES),unit)

parse-client-release-check:
	bash tools/check-parse-client-release.sh

parse-client-resource-release-check:
	bash tools/check-parse-client-resource-release.sh

test-parse-sdk:
	node tools/check-pnpm.mjs
	cd parse/sdk/ts && pnpm install --frozen-lockfile && pnpm run check && pnpm run check:compat && pnpm run lint && pnpm test && pnpm run build

parse-sdk-release-check:
	bash tools/check-parse-sdk-release.sh

## lint: actionlint over the workflows (lint-workflows), gofmt over every
## tracked Go file, then go vet, go fix -diff, staticcheck and golangci-lint
## over every published module's covered packages. Tagged
## modules take both tags in one pass: no file requires either tag's absence.
## golangci-lint reports only new issues unless LINT_ALL=1; gofmt and go fix
## report every one. make fix applies gofmt's and go fix's.
lint: lint-workflows
	@unformatted="$$(git ls-files '*.go' | xargs $(GOFMT) -l)" || exit 1; \
	if [ -n "$$unformatted" ]; then printf 'gofmt: run make fix\n%s\n' "$$unformatted"; exit 1; fi
	$(call scoped,go vet,$(UNTAGGED_MODULES))
	$(call scoped,$(GOFIX) -diff,$(UNTAGGED_MODULES))
	$(call scoped,$(STATICCHECK),$(UNTAGGED_MODULES))
	$(call scoped-over,$(GOLANGCI_LINT),$(UNTAGGED_MODULES),$(call lint-dirs,$(call packages,$(UNTAGGED_MODULES))))
	$(call scoped,go vet,$(TAGGED_MODULES),$(LINT_TAGS))
	$(call scoped,$(GOFIX) -diff,$(TAGGED_MODULES),$(LINT_TAGS))
	$(call scoped,$(STATICCHECK),$(TAGGED_MODULES),$(LINT_TAGS))
	$(call scoped-over,$(GOLANGCI_LINT) --build-tags=$(LINT_TAGS),$(TAGGED_MODULES),$(call lint-dirs,$(call packages,$(TAGGED_MODULES),$(LINT_TAGS))))

## lint-workflows: actionlint over every workflow in .github/workflows.
lint-workflows:
	$(ACTIONLINT)

## fix: apply gofmt to every tracked Go file and go fix's fixers, as lint checks
## them, to every published module's covered packages.
fix:
	git ls-files '*.go' | xargs $(GOFMT) -w
	$(call scoped,$(GOFIX),$(UNTAGGED_MODULES))
	$(call scoped,$(GOFIX),$(TAGGED_MODULES),$(LINT_TAGS))

## lint-cookbook: go vet, go fix -diff and staticcheck over the cookbook, outside the workspace.
lint-cookbook:
	cd $(COOKBOOK) && GOWORK=off go vet ./... && GOWORK=off $(GOFIX) -diff ./... && GOWORK=off $(STATICCHECK) ./...

## release-check: each published module as a consumer gets it — outside the
## workspace, its dependencies at the versions its go.mod requires. The test
## targets run these tests under the race detector; these run them once without
## it, against the archive and its required versions.
release-check: $(RELEASE_CHECKS)

# gitx and config publish no archive check, so their standalone build is it.
define standalone-check
cd $(1) && GOWORK=off go mod tidy -diff && GOWORK=off go vet ./... && GOWORK=off go test -count=1 ./...
endef

gitx-release-check:
	$(call standalone-check,gitx)

config-release-check:
	$(call standalone-check,config)

kongprovider-release-check:
	$(call standalone-check,config/kongprovider)

parse-release-check:
	bash tools/check-parse-release.sh

## gowalker-release-check: download, test and run the quick start from a module ZIP
gowalker-release-check:
	bash tools/check-gowalker-release.sh

## httpx-release-check: module ZIPs in fresh consumers, plus Gin and benchmarks
## This also works before the HTTPx modules' first public tags exist.
httpx-release-check:
	bash tools/check-httpx-release.sh

## cookbook-check: build and test the cookbook against the working tree
cookbook-check:
	cd $(COOKBOOK) && GOWORK=off go mod tidy -diff && GOWORK=off go vet ./... && GOWORK=off go test $(RACE) -count=1 ./...

## cookbook-integration: the cookbook's database tests, the settings-store
## recipe's on SQLite and on the PostgreSQL server COOKBOOK_POSTGRES_DSN names.
## Its PostgreSQL legs skip without the variable, unless COOKBOOK_REQUIRE_PG=1.
cookbook-integration:
	cd $(COOKBOOK) && GOWORK=off go test $(RACE) -count=1 ./internal/pgtest/... ./settingsstore/...

# The cookbook's PostgreSQL server, as CI's cookbook-postgres job provisions it.
COOKBOOK_PG_IMAGE ?= postgres:19
COOKBOOK_PG_NAME ?= cookbook-postgres
COOKBOOK_PG_PORT ?= 55433
COOKBOOK_PG_READY_SECONDS ?= 60
COOKBOOK_PG_DSN = postgres://cookbook:cookbook@127.0.0.1:$(COOKBOOK_PG_PORT)/cookbook?sslmode=disable

## cookbook-postgres-up: start the cookbook's PostgreSQL server and print the
## export that points its tests at it: eval "$(make -s cookbook-postgres-up)".
cookbook-postgres-up:
	@bash tools/db-up.sh --engine postgres --name '$(COOKBOOK_PG_NAME)' --image '$(COOKBOOK_PG_IMAGE)' \
		--port '$(COOKBOOK_PG_PORT)' --user cookbook --ready-seconds '$(COOKBOOK_PG_READY_SECONDS)'
	@echo "export COOKBOOK_POSTGRES_DSN='$(COOKBOOK_PG_DSN)'"

## cookbook-postgres-down: stop and remove the cookbook's PostgreSQL server.
cookbook-postgres-down:
	docker rm -f $(COOKBOOK_PG_NAME)

## parse-example-check: vet, staticcheck and test the Parse server example, a
## module outside the workspace, against the Parse working tree. Its tests, the
## README's walkthrough among them, run on SQLite and the memory provider, and
## on the servers PARSE_POSTGRES_DSN and PARSE_COCKROACH_DSN name
## (parse-postgres-up, parse-cockroach-up); those legs skip without them,
## unless PARSE_REQUIRE_PG=1 and PARSE_REQUIRE_COCKROACH=1, as CI's
## parse-example job runs it.
parse-example-check:
	cd $(PARSE_EXAMPLE) && GOWORK=off go mod tidy -diff && GOWORK=off go vet -tags=unit,integration ./... && GOWORK=off $(GOFIX) -diff -tags=unit,integration ./... && GOWORK=off $(STATICCHECK) -tags=unit,integration ./... && GOWORK=off go test $(RACE) -tags=unit,integration -count=1 ./...

## parse-sdk-registry-check: bounded registry availability and integrity checks
parse-sdk-registry-check:
	node --test tools/check-parse-sdk-registry.test.mjs

## tool-check: release tooling is a development module, never published
tool-check:
	cd tools/modarchive && GOWORK=off go mod tidy -diff && GOWORK=off go vet ./... && GOWORK=off $(GOFIX) -diff ./... && GOWORK=off go test $(RACE) -count=1 ./... && GOWORK=off $(STATICCHECK) ./...

## docs-check: every module's Markdown, in the workspace or not, against its code: Go identifiers,
## relative links and anchors, code maps (tools/doccheck); and parse's guide tables against the
## code they render from: its operator, option and error tables (TestDocTables) and its capability
## matrix (TestCapabilityMatrix), which needs no database
docs-check:
	cd tools/doccheck && GOWORK=off go mod tidy -diff && GOWORK=off go vet ./... && GOWORK=off $(GOFIX) -diff ./... && GOWORK=off go test $(RACE) -count=1 ./... && GOWORK=off $(STATICCHECK) ./... && GOWORK=off go run . -root ../..
	cd parse && go test -tags=unit -count=1 -run '^TestDocTables$$' . && go test -tags=integration -count=1 -run '^TestCapabilityMatrix$$' ./internal/corpus/

## release-please-check: the release workflow's runner (first-parent notes and their release-please wiring),
## the release-notes check of a pull request's commits, and the repository's pnpm contract (tools/check-pnpm.mjs)
release-please-check:
	node tools/check-pnpm.mjs
	node --test tools/check-pnpm.test.mjs
	cd tools/release-please && pnpm install --frozen-lockfile && node --test

## release-pr-check: the open release PR's merge into main, as origin has both branches now
## (tools/release-please/check-release-sums.mjs): it is release-please's build on main's current head, its commits
## made by GitHub for release-please's account, releases something, and its go.work.sum holds the go.mod checksums
## that release requires. It changes nothing: make release-merge runs the same check and merges. It reads GitHub's
## API with GITHUB_TOKEN, else gh auth token's.
release-pr-check:
	node tools/check-pnpm.mjs
	cd tools/release-please && pnpm install --frozen-lockfile && \
		GITHUB_TOKEN="$${GITHUB_TOKEN:-$$(gh auth token)}" node check-release-sums.mjs --pull-request --repo $(GITHUB_REPO)

## release-merge: merge the open release PR (tools/release-please/release-merge.mjs): release-pr-check's check, then
## gh pr merge --merge --match-head-commit at the head it passed, with the subject "<title> (#N)" and an empty body.
## It merges nothing the check refuses, or when GitHub shows the release PR at another head.
## RELEASE_MERGE_DRY_RUN=1 prints the gh command instead of running it.
release-merge:
	node tools/check-pnpm.mjs
	cd tools/release-please && pnpm install --frozen-lockfile && \
		GITHUB_TOKEN="$${GITHUB_TOKEN:-$$(gh auth token)}" node release-merge.mjs --repo $(GITHUB_REPO) $(if $(RELEASE_MERGE_DRY_RUN),--dry-run)

## ci: everything CI runs
ci: lint lint-cookbook test release-check parse-sdk-release-check parse-sdk-registry-check cookbook-check parse-example-check tool-check release-please-check docs-check
