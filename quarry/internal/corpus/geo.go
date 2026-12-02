//go:build integration

package corpus

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/filter/filtertest"
	"github.com/ashtonian/pkg/quarry/internal/dbtest"
	"github.com/ashtonian/pkg/quarry/internal/geo"
)

// The cases holding internal/geo's measures to PostGIS's.

// Distance is what PostGIS measures between geography points, and ST_DWithin
// decides a radius as Distance <= radius does, a hair either side of it.
func distanceMatchesPostGIS(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, pg sqlBackend) {
		db := pg.db(t)
		rng := rand.New(rand.NewPCG(211, 219))
		var a, b []geo.Point
		add := func(p, q geo.Point) { a, b = append(a, p), append(b, q) }
		for range 2000 {
			add(geo.Point{Lat: rng.Float64()*180 - 90, Lon: rng.Float64()*360 - 180},
				geo.Point{Lat: rng.Float64()*180 - 90, Lon: rng.Float64()*360 - 180})
		}
		for range 200 { // nearly antipodal: the astroid start and Newton's method
			p := geo.Point{Lat: rng.Float64()*180 - 90, Lon: rng.Float64()*360 - 180}
			add(p, geo.Point{Lat: -p.Lat + rng.NormFloat64()*0.01, Lon: math.Remainder(p.Lon+180+rng.NormFloat64()*0.5, 360)})
		}
		for range 200 { // short lines, a few meters to a few kilometers
			p := geo.Point{Lat: rng.Float64()*178 - 89, Lon: rng.Float64()*360 - 180}
			add(p, geo.Point{Lat: p.Lat + rng.NormFloat64()*0.01, Lon: p.Lon + rng.NormFloat64()*0.01})
		}
		for _, pq := range [][2]geo.Point{
			{{Lat: 0, Lon: 0}, {Lat: 0, Lon: 0}},
			{{Lat: 0, Lon: 0}, {Lat: 1, Lon: 0}},
			{{Lat: 0, Lon: 0}, {Lat: 0, Lon: 1}},
			{{Lat: 0, Lon: 0}, {Lat: 0, Lon: 180}},
			{{Lat: 0, Lon: 0}, {Lat: 0, Lon: 179.5}},
			{{Lat: 90, Lon: 0}, {Lat: -90, Lon: 0}},
			{{Lat: 90, Lon: 0}, {Lat: 89, Lon: 123}},
			{{Lat: -10, Lon: 170}, {Lat: -10, Lon: -175}},
			{{Lat: 10, Lon: 10}, {Lat: 10.0000001, Lon: 10}},
		} {
			add(pq[0], pq[1])
		}

		want := dbtest.QueryRows[float64](t, db, `
			SELECT ST_Distance(ST_SetSRID(ST_MakePoint(lon1, lat1), 4326)::geography,
			                   ST_SetSRID(ST_MakePoint(lon2, lat2), 4326)::geography)
			FROM unnest($1::float8[], $2::float8[], $3::float8[], $4::float8[]) WITH ORDINALITY AS t(lat1, lon1, lat2, lon2, i)
			ORDER BY i`, lats(a), lons(a), lats(b), lons(b))
		require.Len(t, want, len(a))

		// Each pair twice, with a radius just inside and just outside its
		// distance.
		var pa, pb []geo.Point
		var radius []float64
		for i := range a {
			got := geo.Distance(a[i], b[i])
			assert.InDelta(t, want[i], got, 1e-6, "%v → %v", a[i], b[i])
			pa, pb = append(pa, a[i], a[i]), append(pb, b[i], b[i])
			radius = append(radius, got*(1-1e-9)-1e-9, got*(1+1e-9)+1e-9)
		}
		within := dbtest.QueryRows[bool](t, db, `
			SELECT ST_DWithin(ST_SetSRID(ST_MakePoint(lon1, lat1), 4326)::geography,
			                  ST_SetSRID(ST_MakePoint(lon2, lat2), 4326)::geography, r)
			FROM unnest($1::float8[], $2::float8[], $3::float8[], $4::float8[], $5::float8[]) WITH ORDINALITY AS t(lat1, lon1, lat2, lon2, r, i)
			ORDER BY i`, lats(pa), lons(pa), lats(pb), lons(pb), radius)
		require.Len(t, within, len(pa))
		for i := range pa {
			assert.Equal(t, geo.Distance(pa[i], pb[i]) <= radius[i], within[i], "%v → %v within %v", pa[i], pb[i], radius[i])
		}
	}, onPostGIS())
}

// CoveredBy is ST_CoveredBy, and ST_Intersects, of a point by a polygon:
// inside, outside, at vertices and at the midpoints of edges.
func coveredByMatchesPostGIS(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, pg sqlBackend) {
		db := pg.db(t)
		rng := rand.New(rand.NewPCG(220, 211))
		var wkbs [][]byte
		var rings [][]geo.Point
		var points []geo.Point
		var polygon []int
		for i := range 300 {
			ring := randomRing(rng, 3+rng.IntN(8), i%2 == 0)
			rings = append(rings, ring)
			wkbs = append(wkbs, geo.AppendPolygonWKB(nil, ring))
			probe := func(p geo.Point) { points, polygon = append(points, p), append(polygon, i+1) }
			for j, v := range ring {
				w := ring[(j+1)%len(ring)]
				probe(v)
				probe(geo.Point{Lat: (v.Lat + w.Lat) / 2, Lon: (v.Lon + w.Lon) / 2})
			}
			for range 10 {
				probe(geo.Point{Lat: rng.Float64()*24 - 12, Lon: rng.Float64()*24 - 12})
			}
		}

		want := dbtest.QueryRows[[]any](t, db, `
			SELECT ST_CoveredBy(pt, poly), ST_Intersects(pt, poly)
			FROM unnest($1::float8[], $2::float8[], $3::int[]) WITH ORDINALITY AS t(lat, lon, p, i),
			     LATERAL (SELECT ST_SetSRID(ST_MakePoint(lon, lat), 4326) AS pt,
			                     ST_SetSRID(ST_GeomFromWKB(($4::bytea[])[p]), 4326) AS poly) g
			ORDER BY i`, lats(points), lons(points), polygon, wkbs)
		require.Len(t, want, len(points))
		for i, p := range points {
			ring := rings[polygon[i]-1]
			got := geo.CoveredBy(p, ring)
			assert.Equal(t, want[i][0], got, "ST_CoveredBy(%v, %v)", p, ring)
			assert.Equal(t, want[i][1], got, "ST_Intersects(%v, %v)", p, ring)
		}
	}, onPostGIS())
}

// The same, in the shape a production plan has: one polygon bound once for
// every row of the statement, where PostGIS may decide the points through
// its cached, prepared polygon rather than one built per row.
func coveredByMatchesPostGISConstantPolygon(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, pg sqlBackend) {
		db := pg.db(t)
		rng := rand.New(rand.NewPCG(276, 10))
		for i := range 40 {
			ring := randomRing(rng, 3+rng.IntN(8), i%2 == 0)
			var points []geo.Point
			for j, v := range ring {
				w := ring[(j+1)%len(ring)]
				points = append(points, v, geo.Point{Lat: (v.Lat + w.Lat) / 2, Lon: (v.Lon + w.Lon) / 2})
			}
			for range 200 {
				points = append(points, geo.Point{Lat: rng.Float64()*24 - 12, Lon: rng.Float64()*24 - 12})
			}
			coveredBy := dbtest.QueryRows[bool](t, db, `
				SELECT ST_CoveredBy(ST_SetSRID(ST_MakePoint(lon, lat), 4326), ST_SetSRID(ST_GeomFromWKB($3::bytea), 4326))
				FROM unnest($1::float8[], $2::float8[]) WITH ORDINALITY AS t(lat, lon, i)
				ORDER BY i`, lats(points), lons(points), geo.AppendPolygonWKB(nil, ring))
			intersects := dbtest.QueryRows[bool](t, db, `
				SELECT ST_Intersects(ST_SetSRID(ST_MakePoint(lon, lat), 4326), ST_SetSRID(ST_GeomFromWKB($3::bytea), 4326))
				FROM unnest($1::float8[], $2::float8[]) WITH ORDINALITY AS t(lat, lon, i)
				ORDER BY i`, lats(points), lons(points), geo.AppendPolygonWKB(nil, ring))
			require.Len(t, coveredBy, len(points))
			require.Len(t, intersects, len(points))
			for k, p := range points {
				got := geo.CoveredBy(p, ring)
				assert.Equal(t, coveredBy[k], got, "ST_CoveredBy(%v, %v)", p, ring)
				assert.Equal(t, intersects[k], got, "ST_Intersects(%v, %v)", p, ring)
			}
		}
	}, onPostGIS())
}

// CockroachDB decides `$near`, `$within` and `$intersects` on a JSONB point
// as internal/geo does, which is what Evaluate and SQLite decide and what
// PostGIS measures (the cases above): random points against random
// polygons, their vertices and the midpoints of their edges, boxes whose
// edges hold points, and radii a hair either side of a point's distance,
// with latitudes beyond the poles and longitudes past the antimeridian.
func geoFiltersCockroachDecidesAsGo(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		_, db := b.open(t)
		schema, err := filtertest.GeoSchema()
		require.NoError(t, err)
		rng := rand.New(rand.NewPCG(394, 26))

		var points []geo.Point
		var rings [][]geo.Point
		for i := range 40 {
			ring := randomRing(rng, 3+rng.IntN(8), i%2 == 0)
			rings = append(rings, ring)
			for j, v := range ring {
				w := ring[(j+1)%len(ring)]
				points = append(points, v, geo.Point{Lat: (v.Lat + w.Lat) / 2, Lon: (v.Lon + w.Lon) / 2})
			}
		}
		for range 400 {
			points = append(points, geo.Point{Lat: rng.Float64()*24 - 12, Lon: rng.Float64()*24 - 12})
		}
		for range 200 {
			points = append(points, geo.Point{Lat: rng.Float64()*800 - 400, Lon: rng.Float64()*1080 - 540})
		}
		records := make([]filtertest.GeoRecord, len(points))
		for i, p := range points {
			loc, err := json.Marshal(map[string]float64{"lat": p.Lat, "lon": p.Lon})
			require.NoError(t, err)
			records[i] = filtertest.GeoRecord{ID: strconv.Itoa(i), Loc: loc}
		}
		table := schemaTable(schema)
		b.load(t, db, table, recordRows(t, table, records))
		selected := b.filterIDs(t, db, schema)
		decides := func(t *testing.T, query string, holds func(geo.Point) bool) {
			t.Helper()
			ast, err := filter.NewFilterParser(schema, nil).Parse(query)
			require.NoError(t, err, query)
			got, err := selected(t, filter.NewParsedFilter(ast))
			require.NoError(t, err, query)
			var want []string
			for i, p := range points {
				if holds(p) {
					want = append(want, strconv.Itoa(i))
				}
			}
			assert.ElementsMatch(t, want, got, query)
		}
		shape := func(ring []geo.Point) string {
			vertices := make([]map[string]float64, len(ring))
			for i, v := range ring {
				vertices[i] = map[string]float64{"lat": v.Lat, "lon": v.Lon}
			}
			text, err := json.Marshal(map[string]any{"points": vertices})
			require.NoError(t, err)
			shape := string(text)
			return shape
		}

		for i, ring := range rings {
			op := "$within"
			if i%2 == 1 {
				op = "$intersects"
			}
			decides(t, `{"loc":{"`+op+`":`+shape(ring)+`}}`, func(p geo.Point) bool {
				holds := geo.CoveredBy(p, ring)
				return holds
			})
		}
		for _, box := range []geo.Box{{South: -5, North: 5, West: -5, East: 5}, {South: rings[0][0].Lat, North: 10, West: rings[0][1].Lon, East: 11.5}} {
			if box.South > box.North {
				box.South, box.North = box.North, box.South
			}
			if box.West > box.East {
				box.West, box.East = box.East, box.West
			}
			query := fmt.Sprintf(`{"loc":{"$within":{"top_left":{"lat":%v,"lon":%v},"bottom_right":{"lat":%v,"lon":%v}}}}`, box.North, box.West, box.South, box.East)
			decides(t, query, box.Covers)
		}
		for range 30 {
			center := geo.Point{Lat: rng.Float64()*180 - 90, Lon: rng.Float64()*360 - 180}
			d := geo.Distance(geo.Geodetic(points[rng.IntN(len(points))]), center)
			for _, radius := range []float64{d * (1 - 1e-9), d * (1 + 1e-9)} {
				query := fmt.Sprintf(`{"loc":{"$near":{"lat":%v,"lon":%v,"distance":"%sm"}}}`, center.Lat, center.Lon, strconv.FormatFloat(radius, 'f', -1, 64))
				decides(t, query, func(p geo.Point) bool {
					holds := geo.Near(p, center, radius)
					return holds
				})
			}
		}
	})
}

// randomRing is a simple polygon of n vertices around the origin, in angle
// order, on a grid of eighths when grid is set; others are concave.
func randomRing(rng *rand.Rand, n int, grid bool) []geo.Point {
	ring := make([]geo.Point, n)
	for i := range n {
		angle := 2 * math.Pi * (float64(i) + rng.Float64()*0.8) / float64(n)
		r := 2 + rng.Float64()*8
		p := geo.Point{Lat: r * math.Sin(angle), Lon: r * math.Cos(angle)}
		if grid {
			p = geo.Point{Lat: math.Round(p.Lat*8) / 8, Lon: math.Round(p.Lon*8) / 8}
		}
		ring[i] = p
	}
	return ring
}

func lats(ps []geo.Point) []float64 {
	out := make([]float64, len(ps))
	for i, p := range ps {
		out[i] = p.Lat
	}
	return out
}

func lons(ps []geo.Point) []float64 {
	out := make([]float64, len(ps))
	for i, p := range ps {
		out[i] = p.Lon
	}
	return out
}
