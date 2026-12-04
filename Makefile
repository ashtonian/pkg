# Published modules. Each has its own go.mod, tags and releases.
CORE_MODULES := gowalker jsonvalue gitx
CONFIG_MODULES := config config/kongprovider
HTTPX_MODULES := httpx httpx/oauth2 httpx/codec/msgpack httpx/codec/proto httpx/compress/brotli
NATIVE_MODULES := process state onepassword
# quarry and its provider modules, which release together at one version;
# quarry/internal/pgxconn is the pgx transport the PostgreSQL and CockroachDB
# providers share.
QUARRY_MODULES := quarry quarry/internal/pgxconn quarry/quarrypgx quarry/quarrycrdb quarry/quarrysql quarry/quarrymem
# The modules whose integration tests run on CockroachDB, in its own CI job;
# the rest run on SQLite and PostgreSQL.
QUARRY_COCKROACH_MODULES := quarry/quarrycrdb
# The Go request builder and wire types (standard library only), and the
# resource client over it and httpx: no SQL suites.
QUARRY_CLIENT_MODULES := quarry/client quarry/client/quarryclient
TAGGED_MODULES := $(HTTPX_MODULES) $(QUARRY_MODULES) $(QUARRY_CLIENT_MODULES) $(NATIVE_MODULES)
MODULES := $(CORE_MODULES) $(CONFIG_MODULES) $(TAGGED_MODULES)
# Programs that use the published modules; tested, never published.
COOKBOOK := config/examples/cookbook
QUARRY_EXAMPLE := quarry/examples/server
QUARRY_SQLC_EXAMPLE := quarry/examples/sqlc
# sqlc generates the sqlc example's fixed queries; the committed code is
# checked against this release (quarry-sqlc-generate-check). Its PostgreSQL
# parser is cgo, so it builds with the host's C compiler.
SQLC := go run github.com/sqlc-dev/sqlc/cmd/sqlc@v1.31.1
# Staticcheck runs on Go 1.27.4 or later whatever toolchain vets. Earlier 1.27
# releases write export data with a type's generic methods moved last, so its
# facts for every method declared after a generic one belong to another method
# (golang/go#82106), and SA4023 can panic on them.
STATICCHECK := GOTOOLCHAIN=go1.27.4 go run honnef.co/go/tools/cmd/staticcheck@v0.8.2
# go fix's fixers come with the toolchain, so the check pins the same release.
# Three fixers are off. embedlit flattens literals of embedded structs, which
# the tests of promoted fields spell out on purpose. omitzero deletes omitempty
# from struct-typed fields, where only encoding/json ignores it: config's JSON
# Schema and quarry's patch decoding read it, and their tests pin that. stditerators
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
# govulncheck reports the known vulnerabilities (vuln.go.dev) a module's code
# calls, in its dependencies and in the pinned toolchain's standard library.
GOVULNCHECK := GOTOOLCHAIN=go1.27.4 go run golang.org/x/vuln/cmd/govulncheck@v1.10.0
# The programs kept out of the workspace, each with a dependency graph of its
# own: the examples a consumer copies and the release tooling CI runs.
VULNCHECK_PROGRAMS := $(COOKBOOK) $(QUARRY_EXAMPLE) $(QUARRY_SQLC_EXAMPLE) httpx/examples/gin tools/doccheck tools/modarchive
# Empty: golangci-lint reports only the issues on lines changed since the merge
# base with origin/main (.lint-overlay.json). 1: every issue.
LINT_ALL ?=
GOLANGCI_LINT := GOTOOLCHAIN=go1.27.4 $(LINT_TOOLCHAIN) run$(if $(LINT_ALL), --new-from-merge-base=)
# The cookbook, the Quarry server example and the doccheck and modarchive
# tools, kept out of the workspace, are held to every issue whatever LINT_ALL
# says: each conforms in full, and the jobs that check them fetch no merge base.
GOLANGCI_LINT_EVERY := GOTOOLCHAIN=go1.27.4 $(LINT_TOOLCHAIN) run --new-from-merge-base=
# The race build instruments every package, modernc.org/sqlite included, at
# about five times the SQLite-backed suites' time. Excluding one package
# (-gcflags=<pkg>=-race=false) leaves the linker its uninstrumented copies of
# generic code every package shares, sync.Map's among them, so the detector
# would report a correct publish through any sync.Map in the binary as a race
# (golang/go#83598).
RACE := -race
# Every published module's release check; CI passes only the changed ones.
RELEASE_CHECKS := gitx-release-check config-release-check kongprovider-release-check native-release-check jsonvalue-release-check gowalker-release-check httpx-release-check quarry-release-check quarry-client-release-check quarryclient-release-check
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

.PHONY: test test-native-unit test-native-integration native-release-check test-gitx test-jsonvalue jsonvalue-release-check test-gowalker gowalker-release-check test-config test-httpx-unit test-httpx-integration test-quarry-unit test-quarry-integration quarry-postgres-up quarry-postgres-down test-quarry-cockroach test-quarry-cross-server quarry-cockroach-up quarry-cockroach-down test-quarry-sdk quarry-sdk-release-check quarry-sdk-registry-check quarry-release-check test-quarry-client quarry-client-release-check quarryclient-release-check lint release-check gitx-release-check config-release-check kongprovider-release-check httpx-release-check cookbook-check quarry-example-check quarry-server-example-check quarry-sqlc-example-check quarry-sqlc-generate quarry-sqlc-generate-check vulncheck cookbook-integration cookbook-postgres-up cookbook-postgres-down tool-check release-please-check release-pr-check release-merge ci

## test: every published module from the working tree (go.work), race detector on.
## The unit targets take UNIT_TEST_COUNT; -count=1 where a test depends on state
## the test cache cannot see: processes it starts, the installed git, servers,
## files outside its module.
test: test-native-unit test-native-integration test-gitx test-jsonvalue test-gowalker test-config test-httpx-unit test-httpx-integration test-quarry-race-all test-quarry-wasip1 test-quarry-integration test-quarry-client test-quarry-sdk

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

.PHONY: test-quarry-race test-quarry-race-all test-quarry-wasip1 lint-cookbook lint-workflows fix

## test-quarry-unit: quarry unit tests, without the race detector.
test-quarry-unit:
	$(call scoped,go test $(UNIT_TEST_COUNT),$(QUARRY_MODULES),unit)

## test-quarry-race: under the race detector, the quarry tests that run its code
## on several goroutines (files tagged concurrency). Quarry starts no goroutines
## of its own, so only these can race; the rest would cost a race build of
## quarry's large test package for no coverage.
test-quarry-race:
	$(call scoped,go test $(RACE) $(UNIT_TEST_COUNT),$(QUARRY_MODULES),concurrency)

## test-quarry-race-all: every quarry unit test under the race detector.
test-quarry-race-all:
	$(call scoped,go test $(RACE) $(UNIT_TEST_COUNT),$(QUARRY_MODULES),unit)

## test-quarry-wasip1: the memory provider's unit tests built for GOOS=wasip1
## GOARCH=wasm and run under wazero with no directory preopened, so a test that
## reaches the filesystem fails: the provider needs no filesystem and no driver.
## wasm has no preemption, so a goroutine that spins hangs the run: go test
## kills it a minute past -timeout.
test-quarry-wasip1: export GOOS := wasip1
test-quarry-wasip1: export GOARCH := wasm
test-quarry-wasip1:
	$(call scoped,go test -exec '$(WAZERO) run' $(UNIT_TEST_COUNT) -timeout=5m,quarry/quarrymem,unit)

# SQLite always runs. Supply QUARRY_POSTGRES_DSN and QUARRY_POSTGIS_DSN for SQL parity.
test-quarry-integration:
	$(call scoped,go test $(RACE) -count=1 -timeout=15m,$(filter-out $(QUARRY_COCKROACH_MODULES),$(QUARRY_MODULES)),integration)

## test-quarry-cockroach: the CockroachDB provider's integration tests, its
## corpus run included, on the server QUARRY_COCKROACH_DSN names
## (quarry-cockroach-up). They skip without it, unless QUARRY_REQUIRE_COCKROACH=1.
## Under the race detector they take about 25 minutes on the node
## quarry-cockroach-up starts; the timeout stays under the CI job's 45 minutes,
## so a hang still ends with go test's stacks.
test-quarry-cockroach:
	$(call scoped,go test $(RACE) -count=1 -timeout=40m,$(QUARRY_COCKROACH_MODULES),integration)

## test-quarry-cross-server: the pgx providers' tests that need both servers,
## each provider's New refusing the other's, on QUARRY_POSTGRES_DSN and
## QUARRY_COCKROACH_DSN. Each skips without its other server, as the
## single-server suites run it, unless QUARRY_REQUIRE_PG=1 and
## QUARRY_REQUIRE_COCKROACH=1, as CI's quarry-example job runs it.
test-quarry-cross-server:
	$(call scoped,go test $(RACE) -count=1 -timeout=5m -run '^TestNew_RefusesA(PostgreSQL|CockroachDB)Server$$',quarry/quarrypgx quarry/quarrycrdb,integration)

# The PostgreSQL integration server: one PostGIS server serves both DSN
# variables, as in CI. postgis/postgis publishes amd64 images only, so arm64
# hosts run it emulated.
QUARRY_PG_IMAGE ?= postgis/postgis:18-3.6
QUARRY_PG_NAME ?= quarry-postgres
QUARRY_PG_PORT ?= 55432
QUARRY_PG_READY_SECONDS ?= 180
QUARRY_PG_DSN = postgres://quarry:quarry@127.0.0.1:$(QUARRY_PG_PORT)/quarry?sslmode=disable
# PgBouncer in front of it in transaction and statement pool mode, as in CI.
QUARRY_PGBOUNCER_IMAGE ?= edoburu/pgbouncer:v1.26.1-p0@sha256:488422e38cff912895d0d65d8963fcd306e6ac589a724398b6eb8e294e94d624
QUARRY_PGBOUNCER_TRANSACTION_PORT ?= 56432
QUARRY_PGBOUNCER_STATEMENT_PORT ?= 56433
QUARRY_PGBOUNCER_DSN = postgres://quarry:quarry@127.0.0.1:$(1)/quarry?sslmode=disable

## quarry-postgres-up: start the PostgreSQL integration server and the
## PgBouncer servers in front of it, and print the exports that point the
## quarry tests at them: eval "$(make -s quarry-postgres-up)". A server that
## stops while starting, or is not ready in time, is removed with the others
## after its log is printed (tools/db-up.sh).
quarry-postgres-up:
	@bash tools/db-up.sh --engine postgres --name '$(QUARRY_PG_NAME)' --image '$(QUARRY_PG_IMAGE)' --platform linux/amd64 \
		--port '$(QUARRY_PG_PORT)' --user quarry --ready-seconds '$(QUARRY_PG_READY_SECONDS)' \
		--pgbouncer-image '$(QUARRY_PGBOUNCER_IMAGE)' \
		--pgbouncer '$(QUARRY_PG_NAME)-pgbouncer-transaction:$(QUARRY_PGBOUNCER_TRANSACTION_PORT):transaction' \
		--pgbouncer '$(QUARRY_PG_NAME)-pgbouncer-statement:$(QUARRY_PGBOUNCER_STATEMENT_PORT):statement'
	@echo "export QUARRY_POSTGRES_DSN='$(QUARRY_PG_DSN)'"
	@echo "export QUARRY_POSTGIS_DSN='$(QUARRY_PG_DSN)'"
	@echo "export QUARRY_PGBOUNCER_TRANSACTION_DSN='$(call QUARRY_PGBOUNCER_DSN,$(QUARRY_PGBOUNCER_TRANSACTION_PORT))'"
	@echo "export QUARRY_PGBOUNCER_STATEMENT_DSN='$(call QUARRY_PGBOUNCER_DSN,$(QUARRY_PGBOUNCER_STATEMENT_PORT))'"

## quarry-postgres-down: stop and remove the PostgreSQL integration server,
## its PgBouncer servers and their network.
quarry-postgres-down:
	docker rm -f $(QUARRY_PG_NAME) $(QUARRY_PG_NAME)-pgbouncer-transaction $(QUARRY_PG_NAME)-pgbouncer-statement
	if docker network inspect $(QUARRY_PG_NAME)-net >/dev/null 2>&1; then docker network rm $(QUARRY_PG_NAME)-net; fi

# The CockroachDB integration server, as CI's quarry-cockroach job provisions
# it: one insecure node, pinned by digest (an index of amd64 and arm64
# images), its memory bounded, a quarter of it the node's cache and a
# quarter its SQL memory.
QUARRY_CRDB_IMAGE ?= cockroachdb/cockroach:v26.4.1@sha256:13331054ac7b815bcf7d4396e3416d3ef53522be308b5c4a8155079f35fe58a1
QUARRY_CRDB_NAME ?= quarry-cockroach
QUARRY_CRDB_PORT ?= 56257
QUARRY_CRDB_MEMORY ?= 2g
QUARRY_CRDB_READY_SECONDS ?= 120
QUARRY_CRDB_GC_TTL_SECONDS ?= 600
QUARRY_CRDB_DSN = postgresql://root@127.0.0.1:$(QUARRY_CRDB_PORT)/quarry?sslmode=disable

## quarry-cockroach-up: start the CockroachDB integration server and print the
## export that points the quarry tests at it: eval "$(make -s quarry-cockroach-up)".
## A server that stops while starting, or is not ready in time, is removed
## after its log is printed (tools/db-up.sh).
quarry-cockroach-up:
	@bash tools/db-up.sh --engine cockroachdb --name '$(QUARRY_CRDB_NAME)' --image '$(QUARRY_CRDB_IMAGE)' \
		--port '$(QUARRY_CRDB_PORT)' --user quarry --memory '$(QUARRY_CRDB_MEMORY)' --ready-seconds '$(QUARRY_CRDB_READY_SECONDS)' --gc-ttl-seconds '$(QUARRY_CRDB_GC_TTL_SECONDS)'
	@echo "export QUARRY_COCKROACH_DSN='$(QUARRY_CRDB_DSN)'"

## quarry-cockroach-down: stop and remove the CockroachDB integration server.
quarry-cockroach-down:
	docker rm -f $(QUARRY_CRDB_NAME)

## test-quarry-client: quarry/client's and quarry/client/quarryclient's unit tests,
## race detector on, against quarry's recorded wire and corpora (quarry/testdata).
## Always -count=1: quarry/testdata is outside both modules, and go test's cache
## checks no file a test reads outside its module, so a changed corpus would
## replay the last passing result.
test-quarry-client:
	$(call scoped,go test $(RACE) -count=1,$(QUARRY_CLIENT_MODULES),unit)

quarry-client-release-check:
	bash tools/check-quarry-client-release.sh

quarryclient-release-check:
	bash tools/check-quarryclient-release.sh

test-quarry-sdk:
	node tools/check-pnpm.mjs
	cd quarry/sdk/ts && pnpm install --frozen-lockfile && pnpm run check && pnpm run check:compat && pnpm run lint && pnpm test && pnpm run build

quarry-sdk-release-check:
	bash tools/check-quarry-sdk-release.sh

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

## lint-cookbook: go vet, go fix -diff, staticcheck and golangci-lint (every issue) over the
## cookbook, outside the workspace.
lint-cookbook:
	cd $(COOKBOOK) && GOWORK=off go vet ./... && GOWORK=off $(GOFIX) -diff ./... && GOWORK=off $(STATICCHECK) ./... && GOWORK=off $(GOLANGCI_LINT_EVERY) ./...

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

quarry-release-check:
	bash tools/check-quarry-release.sh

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

## quarry-example-check: check the Quarry examples, modules outside the
## workspace, against the Quarry working tree: the server example
## (quarry-server-example-check) and the sqlc example
## (quarry-sqlc-example-check). Their tests run on SQLite, and on the servers
## QUARRY_POSTGRES_DSN and QUARRY_COCKROACH_DSN name (quarry-postgres-up,
## quarry-cockroach-up); those legs skip without them, unless
## QUARRY_REQUIRE_PG=1 and QUARRY_REQUIRE_COCKROACH=1, as CI's quarry-example
## job runs it.
quarry-example-check: quarry-server-example-check quarry-sqlc-example-check

## quarry-server-example-check: check the server example's generated query
## catalogs (quarry-catalog-check) and OpenAPI client
## (quarry-openapi-client-check), then tidy, vet, go fix -diff, staticcheck,
## golangci-lint (every issue) and test it under race. Its tests, the
## README's walkthrough among them, run on SQLite and the memory provider, and
## on PostgreSQL and CockroachDB (quarry-example-check).
quarry-server-example-check: quarry-catalog-check quarry-openapi-client-check
	cd $(QUARRY_EXAMPLE) && GOWORK=off go mod tidy -diff && GOWORK=off go vet -tags=unit,integration ./... && GOWORK=off $(GOFIX) -diff -tags=unit,integration ./... && GOWORK=off $(STATICCHECK) -tags=unit,integration ./... && GOWORK=off $(GOLANGCI_LINT_EVERY) --build-tags=unit,integration ./... && GOWORK=off go test $(RACE) -tags=unit,integration -count=1 ./...

## quarry-sqlc-example-check: tidy, vet, go fix -diff, staticcheck,
## golangci-lint (every issue) and test the sqlc example under race: quarry and
## sqlc in one transaction on SQLite, and on PostgreSQL (quarry-example-check).
## Its generated code is checked by quarry-sqlc-generate-check.
quarry-sqlc-example-check:
	cd $(QUARRY_SQLC_EXAMPLE) && GOWORK=off go mod tidy -diff && GOWORK=off go vet -tags=integration ./... && GOWORK=off $(GOFIX) -diff -tags=integration ./... && GOWORK=off $(STATICCHECK) -tags=integration ./... && GOWORK=off $(GOLANGCI_LINT_EVERY) --build-tags=integration ./... && GOWORK=off go test $(RACE) -tags=integration -count=1 ./...

## quarry-sqlc-generate: regenerate the sqlc example's fixed queries
## (internal/pgdb, internal/litedb, internal/taggeddb) from its sqlc.yaml with
## the pinned sqlc.
quarry-sqlc-generate:
	cd $(QUARRY_SQLC_EXAMPLE) && $(SQLC) generate

## quarry-sqlc-generate-check: fail when the sqlc example's committed code
## differs from what the pinned sqlc generates from its SQL and sqlc.yaml (sqlc
## diff), as CI's quarry-sqlc job runs it; fix it with quarry-sqlc-generate.
quarry-sqlc-generate-check:
	cd $(QUARRY_SQLC_EXAMPLE) && $(SQLC) diff

.PHONY: quarry-openapi-client-check
## quarry-openapi-client-check: regenerate the Quarry server example's
## OpenAPI client (internal/productsapi) from its openapi.json into a
## temporary directory and fail when it differs from the committed one
## (refresh it with go generate ./internal/productsapi there). The example's
## tests hold openapi.json to the document the server serves.
quarry-openapi-client-check:
	cd $(QUARRY_EXAMPLE) && scratch=$$(mktemp -d) && trap 'rm -rf "$$scratch"' EXIT && \
		GOWORK=off go tool oapi-codegen -config internal/productsapi/oapi-codegen.yaml -o "$$scratch/client.gen.go" openapi.json && \
		diff -u internal/productsapi/client.gen.go "$$scratch/client.gen.go"

.PHONY: quarry-catalog-check
## quarry-catalog-check: regenerate the Quarry server example's query catalogs
## into a temporary directory and fail on any file added, missing or changed
## against internal/catalog (refresh them with go run ./cmd/generate there).
quarry-catalog-check:
	cd $(QUARRY_EXAMPLE) && scratch=$$(mktemp -d) && trap 'rm -rf "$$scratch"' EXIT && \
		GOWORK=off go run ./cmd/generate -dir "$$scratch" && \
		diff -ru internal/catalog "$$scratch"

## quarry-sdk-registry-check: bounded registry availability and integrity checks
quarry-sdk-registry-check:
	node --test tools/check-quarry-sdk-registry.test.mjs

## tool-check: release tooling is a development module, never published: tidy,
## vet, go fix -diff, test, staticcheck and golangci-lint (every issue)
tool-check:
	cd tools/modarchive && GOWORK=off go mod tidy -diff && GOWORK=off go vet ./... && GOWORK=off $(GOFIX) -diff ./... && GOWORK=off go test $(RACE) -count=1 ./... && GOWORK=off $(STATICCHECK) ./... && GOWORK=off $(GOLANGCI_LINT_EVERY) ./...

## vulncheck: govulncheck over every published module, in the workspace, and over each
## program kept out of it on its own go.mod, against the vulnerability database as it
## stands: it fails on a vulnerability the code calls, not on one in a package it never
## reaches. The nightly workflow runs it whether main moved or not.
# govulncheck loads a workspace only from inside one of its modules, so it runs
# from the first and names every module by its import path.
vulncheck:
	cd $(firstword $(MODULES)) && $(GOVULNCHECK) $(foreach m,$(MODULES),$(MODULE_PATH)/$(m)/...)
	set -e; for m in $(VULNCHECK_PROGRAMS); do echo "vulncheck: $$m"; (cd $$m && GOWORK=off $(GOVULNCHECK) ./...); done

## docs-check: every module's Markdown, in the workspace or not, against its code: Go identifiers,
## relative links and anchors, code maps (tools/doccheck); and quarry's guide tables against the
## code they render from: its operator, option and error tables (TestDocTables) and its capability
## matrix (TestCapabilityMatrix), which needs no database. tools/doccheck is first tidied, vetted,
## tested and held to staticcheck and golangci-lint (every issue).
docs-check:
	cd tools/doccheck && GOWORK=off go mod tidy -diff && GOWORK=off go vet ./... && GOWORK=off $(GOFIX) -diff ./... && GOWORK=off go test $(RACE) -count=1 ./... && GOWORK=off $(STATICCHECK) ./... && GOWORK=off $(GOLANGCI_LINT_EVERY) ./... && GOWORK=off go run . -root ../..
	cd quarry && go test -tags=unit -count=1 -run '^TestDocTables$$' . && go test -tags=integration -count=1 -run '^TestCapabilityMatrix$$' ./internal/corpus/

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
## a signed merge commit "<title> (#N)" of the head it passed onto the main it read, pushed in one atomic push that
## moves main to it and deletes the release branch, each under a lease on the commit the check read. It merges
## nothing the check refuses, when GitHub shows the release PR at another head, or when either ref has moved.
## RELEASE_MERGE_DRY_RUN=1 prints the commit and push commands instead of running them.
release-merge:
	node tools/check-pnpm.mjs
	cd tools/release-please && pnpm install --frozen-lockfile && \
		GITHUB_TOKEN="$${GITHUB_TOKEN:-$$(gh auth token)}" node release-merge.mjs --repo $(GITHUB_REPO) $(if $(RELEASE_MERGE_DRY_RUN),--dry-run)

## ci: everything CI runs
ci: lint lint-cookbook test release-check quarry-sdk-release-check quarry-sdk-registry-check cookbook-check quarry-example-check quarry-sqlc-generate-check tool-check release-please-check docs-check vulncheck
