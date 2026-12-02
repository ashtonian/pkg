package filter

import (
	"fmt"
	"math"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
)

// --- Geo Types ---

// The members of a geo filter value, as the Geo types' JSON tags name them.
// A JSONB point holds its coordinates under a point's members unless its
// GeoFieldConfig names others.
const (
	geoMemberLat         = "lat"
	geoMemberLon         = "lon"
	geoMemberDistance    = "distance"
	geoMemberTopLeft     = "top_left"
	geoMemberBottomRight = "bottom_right"
	geoMemberPoints      = "points"
)

// GeoPoint represents a geographic coordinate.
type GeoPoint struct {
	Lat float64 `json:"lat"`
	Lon float64 `json:"lon"`
}

// GeoDistance specifies a center point and radius for $near queries.
type GeoDistance struct {
	Lat      float64 `json:"lat"`
	Lon      float64 `json:"lon"`
	Distance string  `json:"distance"` // "10km", "5mi", "500m"
}

// GeoBoundingBox specifies a rectangular area for $within queries.
type GeoBoundingBox struct {
	TopLeft     GeoPoint `json:"top_left"`
	BottomRight GeoPoint `json:"bottom_right"`
}

// GeoPolygon specifies a closed polygon area for $within queries.
type GeoPolygon struct {
	Points []GeoPoint `json:"points"` // min 3, auto-closed
}

// --- Storage Configuration ---

// GeoStorageType describes how geo data is stored in the database column.
type GeoStorageType string

const (
	GeoStorageJSONB     GeoStorageType = "jsonb"
	GeoStorageGeography GeoStorageType = "geography"
	GeoStorageGeometry  GeoStorageType = "geometry"
)

// GeoFieldConfig holds geo-specific metadata parsed from struct tags.
// Filter coordinates are always WGS 84 longitude/latitude (SRID 4326).
type GeoFieldConfig struct {
	StorageType GeoStorageType // jsonb, geography, geometry
	// SRID of a native geometry column; shapes are transformed into it.
	// JSONB points and geography are 4326.
	SRID   int
	LatKey string // JSONB member holding latitude (default "lat")
	LonKey string // JSONB member holding longitude (default "lon")
}

// wgs84 is the SRID of every filter coordinate.
const wgs84 = 4326

// --- Distance Parsing ---

// distanceUnits maps unit suffixes to their meter conversion factors.
var distanceUnits = map[string]float64{
	"m":  1,
	"km": 1000,
	"mi": 1609.344,
	"ft": 0.3048,
	"yd": 0.9144,
}

// maxDistanceMeters is the Earth's circumference — the upper bound for any distance.
const maxDistanceMeters = 40_075_000

// ParseDistance parses a distance string (e.g., "5km", "500m", "3mi") into meters.
func ParseDistance(s string) (float64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		err := fmt.Errorf("empty distance string")
		return 0, err
	}

	// Find where the numeric part ends and the unit begins.
	unitStart := len(s)
	for i := range s {
		c := s[i]
		if c != '.' && (c < '0' || c > '9') {
			unitStart = i
			break
		}
	}

	numStr := s[:unitStart]
	unit := strings.ToLower(s[unitStart:])

	if numStr == "" {
		err := fmt.Errorf("no numeric value in distance %q", s)
		return 0, err
	}

	value, err := strconv.ParseFloat(numStr, 64)
	if err != nil {
		err = fmt.Errorf("invalid numeric value in distance %q: %w", s, err)
		return 0, err
	}

	if value <= 0 {
		err = fmt.Errorf("distance must be positive, got %v", value)
		return 0, err
	}

	factor, ok := distanceUnits[unit]
	if !ok {
		err = fmt.Errorf("unknown distance unit %q (supported: m, km, mi, ft, yd)", unit)
		return 0, err
	}

	meters := value * factor
	if meters > maxDistanceMeters {
		err = fmt.Errorf("distance %.0fm exceeds Earth circumference (%.0fm)", meters, float64(maxDistanceMeters))
		return 0, err
	}

	return meters, nil
}

// --- Validation ---

// ValidateGeoPoint checks that lat/lon are within valid ranges.
func ValidateGeoPoint(lat, lon float64) error {
	if lat < -90 || lat > 90 {
		err := fmt.Errorf("latitude %v out of range [-90, 90]", lat)
		return err
	}
	if lon < -180 || lon > 180 {
		err := fmt.Errorf("longitude %v out of range [-180, 180]", lon)
		return err
	}
	if math.IsNaN(lat) || math.IsNaN(lon) || math.IsInf(lat, 0) || math.IsInf(lon, 0) {
		err := fmt.Errorf("latitude and longitude must be finite numbers")
		return err
	}
	return nil
}

// ValidateGeoBoundingBox checks that the bounding box is valid.
func ValidateGeoBoundingBox(bb *GeoBoundingBox) error {
	err := ValidateGeoPoint(bb.TopLeft.Lat, bb.TopLeft.Lon)
	if err != nil {
		err = fmt.Errorf("top_left: %w", err)
		return err
	}
	err = ValidateGeoPoint(bb.BottomRight.Lat, bb.BottomRight.Lon)
	if err != nil {
		err = fmt.Errorf("bottom_right: %w", err)
		return err
	}
	if bb.TopLeft.Lat <= bb.BottomRight.Lat {
		err = fmt.Errorf("top_left.lat (%v) must be greater than bottom_right.lat (%v)", bb.TopLeft.Lat, bb.BottomRight.Lat)
		return err
	}
	// Reordering the longitudes would turn a box meant to cross the
	// antimeridian into its complement; such boxes are not supported.
	if bb.TopLeft.Lon >= bb.BottomRight.Lon {
		err = fmt.Errorf("top_left.lon (%v) must be less than bottom_right.lon (%v); boxes crossing the antimeridian are not supported", bb.TopLeft.Lon, bb.BottomRight.Lon)
		return err
	}
	return nil
}

// ValidateGeoPolygon checks that the polygon has valid points.
func ValidateGeoPolygon(p *GeoPolygon) error {
	if len(p.Points) < 3 {
		err := fmt.Errorf("polygon requires at least 3 points, got %d", len(p.Points))
		return err
	}
	if len(p.Points) > 100 {
		err := fmt.Errorf("polygon exceeds maximum of 100 points, got %d", len(p.Points))
		return err
	}
	for i, pt := range p.Points {
		err := ValidateGeoPoint(pt.Lat, pt.Lon)
		if err != nil {
			err = fmt.Errorf("point[%d]: %w", i, err)
			return err
		}
	}
	return nil
}

// validateGeoValue re-checks field's geo operand at build time:
// programmatic ASTs bypass the parser, and a swapped corner or out-of-range
// point would otherwise compile to a predicate that silently means something
// else.
func validateGeoValue(field *FieldSchema, value any) error {
	var code = ECodeInvalidGeoCoords
	var err error
	switch v := value.(type) {
	case *GeoDistance:
		err = ValidateGeoPoint(v.Lat, v.Lon)
		if err == nil {
			code = ECodeInvalidDistance
			_, err = ParseDistance(v.Distance)
		}
	case *GeoBoundingBox:
		err = ValidateGeoBoundingBox(v)
	case *GeoPolygon:
		code = ECodeInvalidGeoPolygon
		err = ValidateGeoPolygon(v)
	default:
		err = fmt.Errorf("unexpected geo value %s", gowalker.TypeText(reflect.TypeOf(value)))
	}
	if err != nil {
		err = core.NewError(code, err.Error(), core.WithField(field.ExternalName), core.WithCause(err))
		return err
	}
	return nil
}

// --- Value Parsing ---

// parseGeoValue decodes a raw JSON value into a typed geo struct and validates it.
// Returns the typed value (GeoDistance, GeoBoundingBox, or GeoPolygon) or an error.
func parseGeoValue(field *FieldSchema, op FilterOperator, value any) (any, error) {
	obj, ok := value.(map[string]any)
	if !ok {
		err := fieldError(ECodeInvalidGeoCoords, field.ExternalName, fmt.Sprintf("geo operator %s requires an object value", op))
		return nil, err
	}

	switch op {
	case OpNear:
		geoValue, err := parseGeoDistanceValue(field.ExternalName, obj)
		return geoValue, err
	case OpWithin:
		geoValue, err := parseGeoWithinValue(field.ExternalName, obj)
		return geoValue, err
	case OpIntersects:
		geoValue, err := parseGeoWithinValue(field.ExternalName, obj)
		return geoValue, err
	default:
		err := fieldError(ECodeInvalidOperator, field.ExternalName, fmt.Sprintf("unknown geo operator %s", op))
		return nil, err
	}
}

func parseGeoDistanceValue(fieldName string, obj map[string]any) (*GeoDistance, error) {
	lat, ok := toFloat64(obj[geoMemberLat])
	if !ok {
		err := fieldError(ECodeInvalidGeoCoords, fieldName, "$near requires numeric 'lat'")
		return nil, err
	}
	lon, ok := toFloat64(obj[geoMemberLon])
	if !ok {
		err := fieldError(ECodeInvalidGeoCoords, fieldName, "$near requires numeric 'lon'")
		return nil, err
	}
	distStr, ok := obj[geoMemberDistance].(string)
	if !ok || distStr == "" {
		err := fieldError(ECodeInvalidDistance, fieldName, "$near requires string 'distance' (e.g., \"5km\")")
		return nil, err
	}

	err := ValidateGeoPoint(lat, lon)
	if err != nil {
		err = fieldError(ECodeInvalidGeoCoords, fieldName, err.Error())
		return nil, err
	}
	_, err = ParseDistance(distStr)
	if err != nil {
		err = fieldError(ECodeInvalidDistance, fieldName, err.Error())
		return nil, err
	}

	geoDistanceValue := &GeoDistance{Lat: lat, Lon: lon, Distance: distStr}
	return geoDistanceValue, nil
}

func parseGeoWithinValue(fieldName string, obj map[string]any) (any, error) {
	// Detect shape: bbox has "top_left"/"bottom_right", polygon has "points".
	_, hasTL := obj[geoMemberTopLeft]
	if hasTL {
		geoWithinValue, err := parseGeoBBoxValue(fieldName, obj)
		return geoWithinValue, err
	}
	_, hasPoints := obj[geoMemberPoints]
	if hasPoints {
		geoWithinValue, err := parseGeoPolygonValue(fieldName, obj)
		return geoWithinValue, err
	}
	err := fieldError(ECodeInvalidGeoCoords, fieldName, "$within requires 'top_left'/'bottom_right' (bbox) or 'points' (polygon)")
	return nil, err
}

func parseGeoBBoxValue(fieldName string, obj map[string]any) (*GeoBoundingBox, error) {
	tl, err := extractGeoPoint(obj[geoMemberTopLeft])
	if err != nil {
		err = fieldError(ECodeInvalidGeoCoords, fieldName, fmt.Sprintf("top_left: %v", err))
		return nil, err
	}
	br, err := extractGeoPoint(obj[geoMemberBottomRight])
	if err != nil {
		err = fieldError(ECodeInvalidGeoCoords, fieldName, fmt.Sprintf("bottom_right: %v", err))
		return nil, err
	}

	bb := &GeoBoundingBox{TopLeft: *tl, BottomRight: *br}
	err = ValidateGeoBoundingBox(bb)
	if err != nil {
		err = fieldError(ECodeInvalidGeoCoords, fieldName, err.Error())
		return nil, err
	}
	return bb, nil
}

func parseGeoPolygonValue(fieldName string, obj map[string]any) (*GeoPolygon, error) {
	arr, ok := obj[geoMemberPoints].([]any)
	if !ok {
		err := fieldError(ECodeInvalidGeoPolygon, fieldName, "'points' must be an array")
		return nil, err
	}

	points := make([]GeoPoint, 0, len(arr))
	for i, item := range arr {
		pt, err := extractGeoPoint(item)
		if err != nil {
			err = fieldError(ECodeInvalidGeoCoords, fieldName, fmt.Sprintf("points[%d]: %v", i, err))
			return nil, err
		}
		points = append(points, *pt)
	}

	poly := &GeoPolygon{Points: points}
	err := ValidateGeoPolygon(poly)
	if err != nil {
		err = fieldError(ECodeInvalidGeoPolygon, fieldName, err.Error())
		return nil, err
	}
	return poly, nil
}

func extractGeoPoint(v any) (*GeoPoint, error) {
	obj, ok := v.(map[string]any)
	if !ok {
		err := fmt.Errorf("expected object with lat/lon, got %s", gowalker.TypeText(reflect.TypeOf(v)))
		return nil, err
	}
	lat, ok := toFloat64(obj[geoMemberLat])
	if !ok {
		err := fmt.Errorf("missing or invalid 'lat'")
		return nil, err
	}
	lon, ok := toFloat64(obj[geoMemberLon])
	if !ok {
		err := fmt.Errorf("missing or invalid 'lon'")
		return nil, err
	}
	err := ValidateGeoPoint(lat, lon)
	if err != nil {
		return nil, err
	}
	geoPoint := &GeoPoint{Lat: lat, Lon: lon}
	return geoPoint, nil
}

func toFloat64(v any) (float64, bool) {
	if !core.IsNumber(v) {
		return 0, false
	}
	f, err := core.NormalizeFloat(v, reflect.Float64)
	ok := err == nil
	return f, ok
}

// --- Tag Parsing ---

// geoKeyRe is the JSONB member name a geo_lat or geo_lon tag may give: an
// identifier.
var geoKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// parseGeoTag reads the geo struct tags: geo (jsonb | geography | geometry),
// geo_srid (native geometry only) and geo_lat / geo_lon (`$.member` of a
// JSONB point). Invalid tags fail schema generation.
func parseGeoTag(tags *core.Tags) (*GeoFieldConfig, error) {
	cfg := &GeoFieldConfig{
		StorageType: GeoStorageType(tags.Geo),
		SRID:        wgs84,
		LatKey:      geoMemberLat,
		LonKey:      geoMemberLon,
	}
	switch cfg.StorageType {
	case GeoStorageJSONB, GeoStorageGeography, GeoStorageGeometry:
	default:
		err := fmt.Errorf("geo storage %q: want jsonb, geography or geometry", cfg.StorageType)
		return nil, err
	}
	geoSRID := tags.GeoSRID
	if geoSRID != "" {
		n, err := strconv.Atoi(geoSRID)
		if err != nil || n <= 0 {
			err = fmt.Errorf("geo_srid %q: want a positive integer", geoSRID)
			return nil, err
		}
		if n != wgs84 && cfg.StorageType != GeoStorageGeometry {
			err = fmt.Errorf("geo_srid %d: %s storage holds WGS 84 (4326) coordinates", n, cfg.StorageType)
			return nil, err
		}
		cfg.SRID = n
	}
	for _, k := range []struct {
		tag, value string
		dst        *string
	}{{"geo_lat", tags.GeoLat, &cfg.LatKey}, {"geo_lon", tags.GeoLon, &cfg.LonKey}} {
		tag := k.value
		if tag == "" {
			continue
		}
		if cfg.StorageType != GeoStorageJSONB {
			err := fmt.Errorf("%s applies to jsonb storage only", k.tag)
			return nil, err
		}
		key := strings.TrimPrefix(tag, "$.")
		if key == tag || !geoKeyRe.MatchString(key) {
			err := fmt.Errorf("%s %q: want $.member with an identifier member name", k.tag, tag)
			return nil, err
		}
		*k.dst = key
	}
	return cfg, nil
}

// polygonWKT renders a polygon as closed-ring WKT in lon/lat order.
func polygonWKT(p *GeoPolygon) string {
	var b strings.Builder
	b.WriteString("POLYGON((")
	for i := range len(p.Points) + 1 {
		pt := p.Points[i%len(p.Points)]
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(strconv.FormatFloat(pt.Lon, 'g', -1, 64))
		b.WriteByte(' ')
		b.WriteString(strconv.FormatFloat(pt.Lat, 'g', -1, 64))
	}
	b.WriteString("))")
	wkt := b.String()
	return wkt
}

// isGeoOp returns true if the operator is a geo-spatial operator.
func isGeoOp(op FilterOperator) bool {
	ok := op == OpNear || op == OpWithin || op == OpIntersects
	return ok
}
