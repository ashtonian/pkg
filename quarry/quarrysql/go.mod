// Deprecated: moved to github.com/ashtonian/quarry/quarrysql.
module github.com/ashtonian/pkg/quarry/quarrysql

go 1.27.0

require (
	github.com/ashtonian/pkg/gowalker v0.10.1
	// quarry and this module release together at one version, which
	// release-please writes here as it releases them.
	github.com/ashtonian/pkg/quarry v0.33.1 // x-release-please-version
	github.com/shopspring/decimal v1.6.0
	github.com/stretchr/testify v1.12.1
	modernc.org/sqlite v1.64.0
)

require (
	github.com/ashtonian/pkg/quarry/client v0.33.1 // indirect; x-release-please-version
	github.com/dustin/go-humanize v1.1.0 // indirect
	github.com/evanphx/json-patch/v5 v5.9.11 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/ncruces/go-strftime v1.1.0 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	github.com/vmihailenco/msgpack/v5 v5.4.1 // indirect
	github.com/vmihailenco/tagparser/v2 v2.0.0 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	golang.org/x/sys v0.49.0 // indirect
	modernc.org/libc v1.80.1 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.12.1 // indirect
)
