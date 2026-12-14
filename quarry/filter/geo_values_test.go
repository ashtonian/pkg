//go:build unit

package filter

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseDistance(t *testing.T) {
	tests := []struct {
		input   string
		meters  float64
		wantErr bool
	}{
		{"500m", 500, false},
		{"5km", 5000, false},
		{"3mi", 4828.032, false},
		{"100ft", 30.48, false},
		{"50yd", 45.72, false},
		{"1.5km", 1500, false},
		{"0.5mi", 804.672, false},
		// Errors.
		{"", 0, true},
		{"km", 0, true},
		{"5", 0, true},
		{"-5km", 0, true},
		{"0km", 0, true},
		{"5parsecs", 0, true},
		{"50000000km", 0, true}, // exceeds Earth circumference
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got, err := parseDistance(tt.input)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.InDelta(t, tt.meters, got, 0.01)
		})
	}
}

func TestValidateGeoPoint(t *testing.T) {
	for _, tt := range []struct {
		name     string
		lat, lon float64
		valid    bool
	}{
		{"origin", 0, 0, true},
		{"north-east corner", 90, 180, true},
		{"south-west corner", -90, -180, true},
		{"a city", 40.7128, -74.0060, true},
		{"past the north pole", 91, 0, false},
		{"past the south pole", -91, 0, false},
		{"past the antimeridian east", 0, 181, false},
		{"past the antimeridian west", 0, -181, false},
		{"NaN latitude", math.NaN(), 0, false},
		{"infinite longitude", 0, math.Inf(1), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := validateGeoPoint(tt.lat, tt.lon)
			if tt.valid {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
		})
	}
}

func TestValidateGeoBoundingBox(t *testing.T) {
	for _, tt := range []struct {
		name  string
		box   *GeoBoundingBox
		valid bool
	}{
		{"valid", &GeoBoundingBox{TopLeft: GeoPoint{Lat: 40.80, Lon: -74.10}, BottomRight: GeoPoint{Lat: 40.65, Lon: -73.70}}, true},
		{"inverted", &GeoBoundingBox{TopLeft: GeoPoint{Lat: 40.65, Lon: -74.10}, BottomRight: GeoPoint{Lat: 40.80, Lon: -73.70}}, false},
		{"a corner off the globe", &GeoBoundingBox{TopLeft: GeoPoint{Lat: 91, Lon: 0}, BottomRight: GeoPoint{Lat: 40, Lon: 0}}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := validateGeoBoundingBox(tt.box)
			if tt.valid {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
		})
	}
}

func TestValidateGeoPolygon(t *testing.T) {
	for _, tt := range []struct {
		name    string
		polygon *GeoPolygon
		valid   bool
	}{
		{"a triangle", &GeoPolygon{Points: []GeoPoint{{Lat: 40.77, Lon: -73.98}, {Lat: 40.73, Lon: -74.02}, {Lat: 40.71, Lon: -73.95}}}, true},
		{"too few points", &GeoPolygon{Points: []GeoPoint{{Lat: 40.77, Lon: -73.98}, {Lat: 40.73, Lon: -74.02}}}, false},
		{"too many points", &GeoPolygon{Points: make([]GeoPoint, 101)}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := validateGeoPolygon(tt.polygon)
			if tt.valid {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
		})
	}
}
