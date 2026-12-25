# config cookbook

Complete programs that use [`config`](../../README.md) the way a service does, each with a test and a page beside its code. A page's blocks are excerpts of the files it names, and `make docs-check` fails when one drifts from its file. The [config guides](../../README.md#guides) explain the options the recipes use.

| Recipe | Shows | Tested against |
|---|---|---|
| [HashiCorp Vault](vault/README.md) | A KV v2 secret as config keys, with the token a Vault Agent keeps current | A fake endpoint; a Vault dev server |
| [AWS Secrets Manager](awssecrets/README.md) | `secret` tags resolved through `SecretsFrom`, per environment | An in-memory store; moto's Secrets Manager, never AWS itself |
| [Settings in a database](database/README.md) | A settings table read on every reload through `NewMapProvider` | SQLite; PostgreSQL 19 |
| [Kubernetes ConfigMap and Secret volumes](kubernetes/README.md) | The file watch on a ConfigMap and a Secret volume; Secret keys through koanf's `k8smount` provider | Directories updated as the kubelet updates a volume, not a cluster |
| [A whole service](service/README.md) | Kong flags, validation, hot reload, appliers, admin endpoints, metrics and graceful shutdown | The service in the test's process |
| [Settings a service writes](settingsstore/README.md) | An admin API that stores `CanonicalKey` rows, checks each write with the service's own load, serializes writers across replicas and reloads the table through `WithOverrideEntries` | SQLite; PostgreSQL 19 |

This is a module of its own, so the `config` module takes none of the SDKs and drivers it uses. In this repository it builds against the working tree through `replace` directives; a recipe copied out of it gets the `config` and `kongprovider` releases its `go.mod` requires.

## Running a recipe

A recipe reads `config.yaml` from its working directory when one is there, and `APP_*` variables, beneath its own source; the whole service reads `service.yaml`, and the Kubernetes recipe requires the file in its mounted directory. A recipe that needs something before it can reach that source loads a small `BootConfig` first, from `BOOT_*` variables (`SETTINGS_*` for the settings store). Every recipe logs JSON, on stdout, or on stderr for the whole service and the settings store, and gives `config` that logger, so a refused reload is logged there too. Each recipe's page ends with a **Run** block: what the recipe needs, its variables, the command and what it logs. Build them all from this directory:

```bash
GOWORK=off go build -o bin/ ./...
```

## SQLite

The [database](database/README.md) and [settings store](settingsstore/README.md) recipes run on SQLite with their `DATABASE_DRIVER` variable set to `sqlite` and a file for their URL:

```bash
export SETTINGS_DATABASE_DRIVER=sqlite
export SETTINGS_DATABASE_URL='/var/lib/app/settings.db?_busy_timeout=10000&_journal_mode=WAL'
```

- **`_busy_timeout=10000`** makes a connection wait up to 10 seconds for another's write. Without it, a second writer fails at once with `database is locked`. The query timeout still ends a write that waits longer than it.
- **`_journal_mode=WAL`** lets reads go on during a write. The mode is kept in the file, beside which SQLite keeps `settings.db-wal` and `settings.db-shm`: the service needs write access to the directory, and a copy of `settings.db` alone can miss committed settings.
- **One host only.** Replicas may share the file as processes on one machine. Never put it on a network filesystem, such as an NFS or `ReadWriteMany` volume: WAL needs memory the processes share, and file locks there are unreliable. Replicas on several hosts need PostgreSQL.

## Build and test

Run the tests from this directory with `GOWORK=off go test ./...`, or from the repository root:

| Command | Runs |
|---|---|
| `make cookbook-check` | `go mod tidy -diff`, `go vet`, every recipe's race tests, and the tests that load koanf's `confmap` and `file` providers and YAML parser through `config`. A test whose server's variable is unset skips |
| `make lint-cookbook` | `go vet`, `go fix -diff`, staticcheck, and golangci-lint with the repository's configuration over every issue |
| `make cookbook-integration` | The tests of the recipes that have a server, and their fixtures': the database recipes on SQLite and PostgreSQL, the Vault recipe on Vault, the AWS recipe on moto |
| `eval "$(make -s cookbook-services-up)"` | Starts PostgreSQL, Vault and moto in Docker and exports the variables that name them. `cookbook-postgres-up`, `cookbook-vault-up` and `cookbook-aws-up` start one each; `make cookbook-services-down` removes them all |

| Variable | Default | Description |
|---|---|---|
| `COOKBOOK_POSTGRES_DSN` | unset | A PostgreSQL URL. Each test gets a schema of its own, the only one on its search path, dropped when the test ends, so tests share any server |
| `COOKBOOK_VAULT_ADDR`, `COOKBOOK_VAULT_TOKEN` | unset | A Vault with a KV v2 engine at `secret/`, and a token that may write secrets and policies and create tokens. Each test writes a secret and a policy of its own and removes them |
| `COOKBOOK_AWS_ENDPOINT` | unset | An AWS emulator's URL. The tests send it made-up credentials and leave secrets under a random prefix, so never name AWS itself |
| `COOKBOOK_REQUIRE_SERVICES` | unset | `1` fails a test whose server's variable is unset instead of skipping it, so a run meant to cover the servers cannot pass without them. CI sets it |
| `COOKBOOK_PG_IMAGE`, `COOKBOOK_PG_NAME`, `COOKBOOK_PG_PORT` | `postgres:19`, `cookbook-postgres`, `55433` | Make variables: PostgreSQL's image, container name and host port |
| `COOKBOOK_VAULT_IMAGE`, `COOKBOOK_VAULT_NAME`, `COOKBOOK_VAULT_PORT` | `hashicorp/vault:2.2.3`, `cookbook-vault`, `58200` | Make variables: the same for Vault |
| `COOKBOOK_AWS_IMAGE`, `COOKBOOK_AWS_NAME`, `COOKBOOK_AWS_PORT` | `motoserver/moto:5.2.7`, `cookbook-aws`, `55000` | Make variables: the same for moto |
| `COOKBOOK_READY_SECONDS` | `60` | Make variable: how many seconds from a container's start its target waits for the server to be ready. A server that stops before then, or is not ready by then, fails the target, which prints the container's log and removes the container, so a rerun starts cleanly ([tools/service-up.sh](../../../tools/service-up.sh)) |

A server that is named and unreachable fails its tests rather than skipping them. [`internal/servicetest`](internal/servicetest/servicetest.go) reads the variables, [`internal/pgtest`](internal/pgtest/pgtest.go) is the PostgreSQL fixture, and [`internal/dbtest`](internal/dbtest/dbtest.go) runs a test on both databases.

## Code map

| Path | Holds |
|---|---|
| `vault/`, `awssecrets/`, `database/`, `kubernetes/`, `service/`, `settingsstore/` | One recipe each: a `main` package, its tests and its page |
| `internal/dbtest` | The databases the database recipes' tests run on: SQLite, and PostgreSQL through `internal/pgtest` |
| `internal/pgtest` | The PostgreSQL fixture: a schema per test on the server `COOKBOOK_POSTGRES_DSN` names |
| `internal/runtest` | Runs a recipe's `run` until it logs a message, then stops it, and clears the machine's own variables under a recipe's prefix |
| `internal/servicetest` | The variables that name the tests' servers |
| `koanf_test.go` | Holds `config.Provider` and `config.Parser` to koanf's interfaces, loads koanf's `confmap` and `file` providers and YAML parser, and keeps an existing koanf loader under a reloader. Here because `config`'s own tests would put koanf in every consumer's module graph |
| `readme_test.go` | Holds this README's tables to the Makefile's cookbook variables |
