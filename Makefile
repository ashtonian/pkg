# Published modules. Each has its own go.mod, tags and releases.
CORE_MODULES := errcontract gowalker slogx
CONFIG_MODULES := config config/kongprovider
HTTPX_MODULES := httpx httpx/oauth2 httpx/codec/cbor httpx/codec/msgpack httpx/codec/proto httpx/compress/brotli httpx/metrics/prometheus
NATIVE_MODULES := process state onepassword
TAGGED_MODULES := $(HTTPX_MODULES) $(NATIVE_MODULES)
MODULES := $(CORE_MODULES) $(CONFIG_MODULES) $(TAGGED_MODULES)
# Programs that use the published modules; tested, never published.
COOKBOOK := config/examples/cookbook
# Staticcheck runs on Go 1.27.4 or later whatever toolchain vets. Earlier 1.27
# releases write export data with a type's generic methods moved last, so its
# facts for every method declared after a generic one belong to another method
# (golang/go#82106), and SA4023 can panic on them.
STATICCHECK := GOTOOLCHAIN=go1.27.4 go run honnef.co/go/tools/cmd/staticcheck@v0.8.2
# go fix's fixers come with the toolchain, so the check pins the same release.
# Three fixers are off. embedlit flattens literals of embedded structs, which
# the tests of promoted fields spell out on purpose. omitzero deletes omitempty
# from struct-typed fields, where only encoding/json ignores it: config's JSON
# Schema reads it, and its tests pin that. stditerators turns Value.Field(i)
# walks into Value.Fields(), which also builds each field's StructField: about
# ten times the cost of the walk it replaces.
GOFIX := GOTOOLCHAIN=go1.27.4 go fix -embedlit=false -omitzero=false -stditerators=false
GOFMT = $(shell GOTOOLCHAIN=go1.27.4 go env GOROOT)/bin/gofmt
LINT_TOOLCHAIN ?= $(CURDIR)/tools/lint-toolchain
# actionlint checks every workflow: its YAML, its expressions and the contexts
# they read, reusable workflows' inputs, secrets and permissions, and runner
# labels, the self-hosted ones from .github/actionlint.yaml. Its shellcheck and
# pyflakes passes are off: each runs whichever shellcheck or pyflakes the host
# installed, or none, so a run's result would depend on the host.
ACTIONLINT := go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12 -shellcheck= -pyflakes=
# govulncheck reports the known vulnerabilities (vuln.go.dev) a module's code
# calls, in its dependencies and in the standard library of the Go that runs
# it. It runs on the toolchain go selects, not the analyzers' pin: the nightly
# job sets up the latest stable release, the one a build of these modules gets,
# so a standard-library advisory clears once its fix is released.
GOVULNCHECK := go run golang.org/x/vuln/cmd/govulncheck@v1.11.0
# The examples kept out of the workspace, each with a dependency graph of its
# own: what a consumer copies.
VULNCHECK_PROGRAMS := $(COOKBOOK) httpx/examples/gin httpx/examples/tracing
# The repository tools, released from github.com/ashtonian/ci and pinned here
# as module@version. docs-check runs doccheck; the release scripts archive
# with modarchive, which make exports to them.
DOCCHECK := github.com/ashtonian/ci/doccheck@v0.2.0
export MODARCHIVE := github.com/ashtonian/ci/modarchive@v0.2.1
# Empty: golangci-lint reports only the issues on lines changed since the merge
# base with origin/main (.lint-overlay.json). 1: every issue.
LINT_ALL ?=
GOLANGCI_LINT := GOTOOLCHAIN=go1.27.4 $(LINT_TOOLCHAIN) run$(if $(LINT_ALL), --new-from-merge-base=)
# The cookbook, kept out of the workspace, is held to every issue whatever
# LINT_ALL says: it conforms in full.
GOLANGCI_LINT_EVERY := GOTOOLCHAIN=go1.27.4 $(LINT_TOOLCHAIN) run --new-from-merge-base=
# The race build instruments every package, modernc.org/sqlite included, at
# about five times the SQLite-backed suites' time. Excluding one package
# (-gcflags=<pkg>=-race=false) leaves the linker its uninstrumented copies of
# generic code every package shares, sync.Map's among them, so the detector
# would report a correct publish through any sync.Map in the binary as a race
# (golang/go#83598).
RACE := -race
# Every published module's release check; CI passes only the changed ones.
RELEASE_CHECKS := config-release-check kongprovider-release-check errcontract-release-check slogx-release-check native-release-check gowalker-release-check httpx-release-check
MODULE_PATH := github.com/ashtonian/pkg
# The GitHub repository, owner/name, that the release tools read GitHub's API for.
GITHUB_REPO := $(MODULE_PATH:github.com/%=%)
# The release tools and the workflow tests' modules run from an install of
# go-ci-actions at the commit the release workflow pins. Its installer places
# a commit once, in a directory of its own, and prints that directory
# (go-ci-actions' docs/local-tools.md).
GO_CI_ACTIONS_SHA = $(shell sed -n 's|.*ashtonian/go-ci-actions/release-please@\([0-9a-f]\{40\}\).*|\1|p' .github/workflows/release-please.yml | head -n 1)
INSTALL_TOOLS = curl -fsSL https://raw.githubusercontent.com/ashtonian/go-ci-actions/$(GO_CI_ACTIONS_SHA)/install.cjs | node - $(GO_CI_ACTIONS_SHA)
# Leaves the install's directory in the recipe's $$tools. An installer that
# could not be fetched prints nothing, which the test refuses.
WITH_TOOLS = tools=$$($(INSTALL_TOOLS)) && test -n "$$tools" &&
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

.PHONY: test test-native-unit test-native-integration native-release-check test-errcontract errcontract-release-check test-slogx slogx-release-check test-gowalker gowalker-release-check test-config test-httpx-unit test-httpx-integration lint lint-cookbook lint-workflows fix release-check config-release-check kongprovider-release-check httpx-release-check cookbook-check vulncheck egress-registry-check egress-registry-update docs-check cookbook-integration cookbook-services-up cookbook-services-down cookbook-postgres-up cookbook-vault-up cookbook-aws-up go-ci-actions-pin release-tools test-ci release-config-check release-pr-check release-merge ci

## test: every published module from the working tree (go.work), race detector on.
## The unit targets take UNIT_TEST_COUNT; -count=1 where a test depends on state
## the test cache cannot see: processes it starts and servers.
test: test-native-unit test-native-integration test-errcontract test-slogx test-gowalker test-config test-httpx-unit test-httpx-integration

test-native-unit:
	$(call scoped,go test $(RACE) $(UNIT_TEST_COUNT),$(NATIVE_MODULES),unit)

test-native-integration:
	$(call scoped,go test $(RACE) -count=1 -timeout=2m,$(NATIVE_MODULES),integration)

native-release-check:
	bash tools/check-native-release.sh

test-errcontract:
	$(call scoped,go test $(RACE) $(UNIT_TEST_COUNT),errcontract)

test-slogx:
	$(call scoped,go test $(RACE) $(UNIT_TEST_COUNT),slogx)

test-gowalker:
	$(call scoped,go test $(RACE) $(UNIT_TEST_COUNT),gowalker)

test-config:
	$(call scoped,go test $(RACE) $(UNIT_TEST_COUNT),$(CONFIG_MODULES))

# HTTPx uses build tags: an untagged go test would skip all its tests.
test-httpx-unit:
	$(call scoped,go test $(RACE) $(UNIT_TEST_COUNT),$(HTTPX_MODULES),unit)

test-httpx-integration:
	$(call scoped,go test $(RACE) -count=1,$(HTTPX_MODULES),integration)

## lint: actionlint over the workflows (lint-workflows), gofmt over every
## tracked Go file, then go vet, go fix -diff, staticcheck and golangci-lint
## over every published module's covered packages. Tagged
## modules take both tags in one pass: no file requires either tag's absence.
## The native modules are vetted for Windows too, where they refuse what they
## cannot do safely, so code no CI runner builds still compiles.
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
	$(call scoped,GOOS=windows go vet,$(NATIVE_MODULES),$(LINT_TAGS))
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

# config, its Kong provider, errcontract and slogx publish no archive check, so
# their standalone build is it.
define standalone-check
cd $(1) && GOWORK=off go mod tidy -diff && GOWORK=off go vet ./... && GOWORK=off go test -count=1 ./...
endef

config-release-check:
	$(call standalone-check,config)

kongprovider-release-check:
	$(call standalone-check,config/kongprovider)

errcontract-release-check:
	$(call standalone-check,errcontract)

slogx-release-check:
	$(call standalone-check,slogx)

## gowalker-release-check: download, test and run the quick start from a module ZIP
gowalker-release-check:
	bash tools/check-gowalker-release.sh

## httpx-release-check: module ZIPs in fresh consumers, plus the examples and benchmarks
## This also works before the HTTPx modules' first public tags exist.
httpx-release-check:
	bash tools/check-httpx-release.sh

## cookbook-check: build and test the cookbook against the working tree
cookbook-check:
	cd $(COOKBOOK) && GOWORK=off go mod tidy -diff && GOWORK=off go vet ./... && GOWORK=off go test $(RACE) -count=1 ./...

## cookbook-integration: the cookbook's tests that run against servers: the
## database recipes' on SQLite and PostgreSQL, the Vault recipe's on Vault and
## the AWS recipe's on moto. A server whose variable is unset is skipped,
## unless COOKBOOK_REQUIRE_SERVICES=1.
cookbook-integration:
	cd $(COOKBOOK) && GOWORK=off go test $(RACE) -count=1 ./internal/... ./database/... ./settingsstore/... ./vault/... ./awssecrets/...

# The cookbook's servers, as CI's cookbook-integration job provisions them.
COOKBOOK_PG_IMAGE ?= postgres:19
COOKBOOK_PG_NAME ?= cookbook-postgres
COOKBOOK_PG_PORT ?= 55433
COOKBOOK_VAULT_IMAGE ?= hashicorp/vault:2.2.3
COOKBOOK_VAULT_NAME ?= cookbook-vault
COOKBOOK_VAULT_PORT ?= 58200
COOKBOOK_AWS_IMAGE ?= motoserver/moto:5.2.7
COOKBOOK_AWS_NAME ?= cookbook-aws
COOKBOOK_AWS_PORT ?= 55000
COOKBOOK_READY_SECONDS ?= 60

## cookbook-services-up: start the cookbook's PostgreSQL, Vault and moto
## servers and print the exports that point its tests at them:
## eval "$(make -s cookbook-services-up)". Each has a target of its own.
cookbook-services-up: cookbook-postgres-up cookbook-vault-up cookbook-aws-up

# Over TCP: the entrypoint initializes the database on a server that listens
# only on its socket, so the check passes only on the server it then starts.
cookbook-postgres-up:
	@bash tools/service-up.sh --name '$(COOKBOOK_PG_NAME)' --image '$(COOKBOOK_PG_IMAGE)' \
		--port '$(COOKBOOK_PG_PORT):5432' --ready-seconds '$(COOKBOOK_READY_SECONDS)' \
		--env POSTGRES_USER=cookbook --env POSTGRES_PASSWORD=cookbook --env POSTGRES_DB=cookbook \
		-- pg_isready -q -t 1 -h 127.0.0.1 -U cookbook -d cookbook
	@echo "export COOKBOOK_POSTGRES_DSN='postgres://cookbook:cookbook@127.0.0.1:$(COOKBOOK_PG_PORT)/cookbook?sslmode=disable'"

# A dev server: in memory, unsealed, its root token cookbook. Reading the KV v2
# engine's settings passes once the engine at secret/ serves.
cookbook-vault-up:
	@bash tools/service-up.sh --name '$(COOKBOOK_VAULT_NAME)' --image '$(COOKBOOK_VAULT_IMAGE)' \
		--port '$(COOKBOOK_VAULT_PORT):8200' --ready-seconds '$(COOKBOOK_READY_SECONDS)' \
		--env VAULT_DEV_ROOT_TOKEN_ID=cookbook --env VAULT_TOKEN=cookbook --env VAULT_ADDR=http://127.0.0.1:8200 \
		-- vault read secret/config
	@echo "export COOKBOOK_VAULT_ADDR='http://127.0.0.1:$(COOKBOOK_VAULT_PORT)' COOKBOOK_VAULT_TOKEN=cookbook"

cookbook-aws-up:
	@bash tools/service-up.sh --name '$(COOKBOOK_AWS_NAME)' --image '$(COOKBOOK_AWS_IMAGE)' \
		--port '$(COOKBOOK_AWS_PORT):5000' --ready-seconds '$(COOKBOOK_READY_SECONDS)' \
		-- python -c 'import urllib.request; urllib.request.urlopen("http://127.0.0.1:5000/moto-api/", timeout=1)'
	@echo "export COOKBOOK_AWS_ENDPOINT='http://127.0.0.1:$(COOKBOOK_AWS_PORT)'"

## cookbook-services-down: stop and remove the servers cookbook-services-up
## starts.
cookbook-services-down:
	docker rm -f $(COOKBOOK_PG_NAME) $(COOKBOOK_VAULT_NAME) $(COOKBOOK_AWS_NAME)

## vulncheck: govulncheck over every published module, in the workspace, and over each
## example kept out of it on its own go.mod, against the vulnerability database as it
## stands: it fails on a vulnerability the code calls, not on one in a package it never
## reaches. The nightly workflow runs it whether main moved or not.
# govulncheck loads a workspace only from inside one of its modules, so it runs
# from the first and names every module by its import path.
vulncheck:
	cd $(firstword $(MODULES)) && $(GOVULNCHECK) $(foreach m,$(MODULES),$(MODULE_PATH)/$(m)/...)
	set -e; for m in $(VULNCHECK_PROGRAMS); do echo "vulncheck: $$m"; (cd $$m && GOWORK=off $(GOVULNCHECK) ./...); done

## egress-registry-check: the snapshots of IANA's special-purpose address registries behind
## httpx's egress policy against what IANA publishes. The nightly workflow runs it.
egress-registry-check:
	python3 -B tools/ci_egress_registries.py

## egress-registry-update: write what IANA publishes over the snapshots. httpx/transport's
## tests then name the rules to change.
egress-registry-update:
	python3 -B tools/ci_egress_registries.py --update

## docs-check: every module's Markdown, in the workspace or not, against its code: Go identifiers,
## relative links and anchors, code maps, Go blocks (doccheck, with the allow list .doccheck.json).
## Check root links and reachability of all guides and changelogs from README.md.
docs-check:
	python3 tools/ci_doc_links.py
	GOWORK=off go run $(DOCCHECK) -root . -allow .doccheck.json

go-ci-actions-pin:
	@test -n "$(GO_CI_ACTIONS_SHA)" || { echo 'no ashtonian/go-ci-actions/release-please pin in .github/workflows/release-please.yml' >&2; exit 2; }

## release-tools: go-ci-actions at the commit the release workflow pins,
## installed once per commit; prints the install's directory. The targets
## below run from it.
release-tools: go-ci-actions-pin
	@$(WITH_TOOLS) echo "$$tools"

## test-ci: the CI configuration's self-tests (tools/test_ci_*.py): the change
## scope, the workflows' gates and the release tooling. They read the workflows
## and evaluate their job gates with go-ci-actions' modules from that install.
test-ci: go-ci-actions-pin
	@$(WITH_TOOLS) PYTHONPATH="$$tools/lib" python3 -B -m unittest discover -s tools -p 'test_ci_*.py'

## release-config-check: the release-please configuration against what a release
## needs of it: the tags, any linked group, and every version a release moves.
release-config-check: go-ci-actions-pin
	@$(WITH_TOOLS) node "$$tools/release-please/check-config.mjs"

## release-pr-check: the open release PR's merge into main, as origin has both
## branches now: it is release-please's build on main's current head, its
## commits made by GitHub for release-please's account, releases something, and
## its go.work.sum holds the go.mod checksums that release requires. It changes
## nothing. It reads GitHub's API with GITHUB_TOKEN, else gh auth token's.
release-pr-check: go-ci-actions-pin
	@$(WITH_TOOLS) GITHUB_TOKEN="$${GITHUB_TOKEN:-$$(gh auth token)}" node "$$tools/release-please/check-release-sums.mjs" --pull-request --repo $(GITHUB_REPO)

## release-merge: merge the open release PR: release-pr-check's check, then a
## signed merge commit of the head it passed onto the main it read, pushed to
## release-merge/<number>, where ci.yml runs on it, and once CI has passed
## there, to main; each push under a lease on both branches. It merges nothing
## the check refuses, nothing CI has not passed on, and nothing once main or
## the release PR has moved. RELEASE_MERGE_DRY_RUN=1 prints the commit and push
## commands instead of running them.
release-merge: go-ci-actions-pin
	@$(WITH_TOOLS) GITHUB_TOKEN="$${GITHUB_TOKEN:-$$(gh auth token)}" node "$$tools/release-please/release-merge.mjs" --repo $(GITHUB_REPO) $(if $(RELEASE_MERGE_DRY_RUN),--dry-run)

## ci: everything CI runs
ci: test-ci lint lint-cookbook test release-check cookbook-check release-config-check docs-check vulncheck
