// Deprecated: quarrymem gets no further releases. Use quarrysql, whose
// default database is SQLite in memory.
module github.com/ashtonian/pkg/quarry/quarrymem

go 1.27.0

require (
	// quarry and this module release together at one version, which
	// release-please writes here as it releases them.
	github.com/ashtonian/pkg/quarry v0.27.0 // x-release-please-version
	github.com/stretchr/testify v1.12.1
	github.com/tidwall/btree v1.8.2
)

require (
	github.com/ashtonian/pkg/gowalker v0.10.0 // indirect
	github.com/ashtonian/pkg/jsonvalue v0.1.0 // indirect
	github.com/ashtonian/pkg/quarry/client v0.27.0 // indirect; x-release-please-version
	github.com/evanphx/json-patch/v5 v5.9.11 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/shopspring/decimal v1.6.0 // indirect
	github.com/vmihailenco/msgpack/v5 v5.4.1 // indirect
	github.com/vmihailenco/tagparser/v2 v2.0.0 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
)
