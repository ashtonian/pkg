// Deprecated: moved to github.com/ashtonian/quarry.
module github.com/ashtonian/pkg/quarry

go 1.27.0

// SDK development dependencies may contain Go sources at any depth.
ignore node_modules

require (
	github.com/ashtonian/pkg/gowalker v0.10.1
	// quarry/client and this module release together at one version, which
	// release-please writes here as it releases them.
	github.com/ashtonian/pkg/quarry/client v0.33.1 // x-release-please-version
	github.com/evanphx/json-patch/v5 v5.9.11
	github.com/google/uuid v1.6.0
	github.com/santhosh-tekuri/jsonschema/v6 v6.0.3
	github.com/shopspring/decimal v1.6.0
	github.com/stretchr/testify v1.12.1
	github.com/vmihailenco/msgpack/v5 v5.4.1
)

require (
	github.com/vmihailenco/tagparser/v2 v2.0.0 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	golang.org/x/text v0.14.0 // indirect
)
