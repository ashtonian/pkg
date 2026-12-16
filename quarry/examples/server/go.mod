module github.com/ashtonian/pkg/quarry/examples/server

go 1.27.0

require (
	github.com/alecthomas/kong v1.17.0
	github.com/ashtonian/pkg/config v0.14.1
	github.com/ashtonian/pkg/config/kongprovider v0.6.1
	github.com/ashtonian/pkg/httpx/codec/msgpack v0.3.0
	github.com/ashtonian/pkg/quarry v0.30.0 // x-release-please-version
	github.com/ashtonian/pkg/quarry/client v0.30.0 // x-release-please-version
	github.com/ashtonian/pkg/quarry/client/quarryclient v0.30.0 // x-release-please-version
	github.com/ashtonian/pkg/quarry/quarrycrdb v0.30.0 // x-release-please-version
	github.com/ashtonian/pkg/quarry/quarrypgx v0.30.0 // x-release-please-version
	github.com/ashtonian/pkg/quarry/quarrysql v0.30.0 // x-release-please-version
	github.com/goccy/go-json v0.12.0
	github.com/jackc/pgx/v5 v5.13.0
	github.com/oapi-codegen/runtime v1.10.0
	github.com/pb33f/libopenapi v0.45.2
	github.com/pb33f/libopenapi-validator v0.17.1
	github.com/prometheus/client_golang v1.25.0
	github.com/stretchr/testify v1.12.1
)

require (
	github.com/apapsch/go-jsonmerge/v2 v2.0.0 // indirect
	github.com/ashtonian/pkg/gowalker v0.10.1 // indirect
	github.com/ashtonian/pkg/httpx v0.7.0 // indirect
	github.com/ashtonian/pkg/jsonvalue v0.1.1 // indirect
	github.com/ashtonian/pkg/quarry/internal/pgxconn v0.30.0 // indirect; x-release-please-version
	github.com/bahlo/generic-list-go v0.2.0 // indirect
	github.com/basgys/goxml2json v1.1.1-0.20231018121955-e66ee54ceaad // indirect
	github.com/beorn7/perks v1.0.1 // indirect
	github.com/buger/jsonparser v1.6.1 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/dustin/go-humanize v1.1.0 // indirect
	github.com/evanphx/json-patch/v5 v5.9.11 // indirect
	github.com/fsnotify/fsnotify v1.10.1 // indirect
	github.com/gabriel-vasile/mimetype v1.4.16 // indirect
	github.com/getkin/kin-openapi v0.153.0 // indirect
	github.com/go-openapi/jsonpointer v1.0.4 // indirect
	github.com/go-playground/locales v0.14.2 // indirect
	github.com/go-playground/universal-translator v0.18.2 // indirect
	github.com/go-playground/validator/v10 v10.30.6 // indirect
	github.com/go-viper/mapstructure/v2 v2.5.0 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/puddle/v2 v2.2.3 // indirect
	github.com/knadh/koanf/maps v0.1.3 // indirect
	github.com/knadh/koanf/parsers/yaml v1.1.1 // indirect
	github.com/knadh/koanf/providers/confmap v1.0.1 // indirect
	github.com/knadh/koanf/v2 v2.4.1 // indirect
	github.com/kylelemons/godebug v1.1.0 // indirect
	github.com/leodido/go-urn v1.5.0 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/mitchellh/copystructure v1.2.0 // indirect
	github.com/mitchellh/reflectwalk v1.0.2 // indirect
	github.com/munnerz/goautoneg v0.0.0-20191010083416-a7dc8b61c822 // indirect
	github.com/ncruces/go-strftime v1.1.0 // indirect
	github.com/oapi-codegen/oapi-codegen/v2 v2.9.0 // indirect
	github.com/oasdiff/yaml v0.1.3 // indirect
	github.com/oasdiff/yaml3 v0.0.16 // indirect
	github.com/pb33f/go-yaml v0.2.0 // indirect
	github.com/pb33f/jsonpath v0.8.5 // indirect
	github.com/pb33f/jsonschema/v6 v6.1.0 // indirect
	github.com/pb33f/ordered-map/v2 v2.3.2 // indirect
	github.com/prometheus/client_model v0.6.3 // indirect
	github.com/prometheus/common v0.72.0 // indirect
	github.com/prometheus/procfs v0.22.0 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	github.com/santhosh-tekuri/jsonschema/v6 v6.0.3 // indirect
	github.com/sony/gobreaker/v2 v2.4.0 // indirect
	github.com/theory/jsonpath v0.12.3 // indirect
	github.com/vmihailenco/msgpack/v5 v5.4.1 // indirect
	github.com/vmihailenco/tagparser/v2 v2.0.0 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	go.yaml.in/yaml/v4 v4.0.0 // indirect
	golang.org/x/crypto v0.61.0 // indirect
	golang.org/x/mod v0.43.0 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	golang.org/x/time v0.16.0 // indirect
	golang.org/x/tools v0.53.0 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
	modernc.org/libc v1.80.1 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.12.1 // indirect
	modernc.org/sqlite v1.64.0 // indirect
)

// The example runs against the Quarry working tree it sits in, and its Go
// client's.
replace (
	github.com/ashtonian/pkg/quarry => ../..
	github.com/ashtonian/pkg/quarry/client => ../../client
	github.com/ashtonian/pkg/quarry/client/quarryclient => ../../client/quarryclient
	github.com/ashtonian/pkg/quarry/internal/pgxconn => ../../internal/pgxconn
	github.com/ashtonian/pkg/quarry/quarrycrdb => ../../quarrycrdb
	github.com/ashtonian/pkg/quarry/quarrypgx => ../../quarrypgx
	github.com/ashtonian/pkg/quarry/quarrysql => ../../quarrysql
)

tool github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen
