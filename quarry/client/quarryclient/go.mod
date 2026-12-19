// Deprecated: moved to github.com/ashtonian/quarry/client/quarryclient.
module github.com/ashtonian/pkg/quarry/client/quarryclient

go 1.27.0

require (
	github.com/ashtonian/pkg/httpx v0.8.0
	// quarry/client and this module release together at one version, which
	// release-please writes here as it releases them.
	github.com/ashtonian/pkg/quarry/client v0.33.1 // x-release-please-version
)

require (
	github.com/sony/gobreaker/v2 v2.4.0 // indirect
	golang.org/x/time v0.16.0 // indirect
)
