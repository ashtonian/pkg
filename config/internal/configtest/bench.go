package configtest

import (
	"fmt"
)

// BenchRoute is one route of [BenchGateway].
type BenchRoute struct {
	Name    string            `koanf:"name"`
	Host    string            `koanf:"host"`
	Port    int               `koanf:"port" default:"443"`
	Enabled bool              `koanf:"enabled"`
	Limit   int               `koanf:"limit" default:"50"`
	Timeout int               `koanf:"timeout"`
	Labels  map[string]string `koanf:"labels"`
	Delays  []int             `koanf:"delays"`
}

// BenchGateway is the benchmarks' large config: a gateway's route table that
// [BenchRoutes] fills.
type BenchGateway struct {
	Name   string                `koanf:"name" default:"gateway"`
	Routes map[string]BenchRoute `koanf:"routes"`
}

// BenchRouteName names route i for [BenchRoutes].
func BenchRouteName(i int) string {
	name := fmt.Sprintf("route-%03d", i)
	return name
}

// BenchRoutes is 256 routes keyed by key, each with six scalars, a four-entry
// label map and three retry delays: 3,329 values.
func BenchRoutes(key func(int) string) map[string]any {
	routes := map[string]any{}
	for i := range 256 {
		routes[key(i)] = map[string]any{
			"name": fmt.Sprintf("upstream-%d", i), "host": "service.internal", "port": 8000 + i,
			"enabled": true, "limit": 100, "timeout": 30,
			"labels": map[string]any{"region": "us", "team": "core", "tier": "api", "zone": "a"},
			"delays": []any{1, 2, 4},
		}
	}
	tree := map[string]any{"routes": routes}
	return tree
}
