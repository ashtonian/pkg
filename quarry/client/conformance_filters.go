//go:build unit

package client

import (
	"encoding/json"
	"math"
	"net/netip"
	"time"
)

// decimalText is a decimal as an SDK may declare one: its exact text, sent
// as a JSON string, as shopspring/decimal marshals. The client marshals an
// operand's own JSON, so the value types are the SDK's to choose; these
// tests use the standard library's and text where it has none.
type decimalText string

func (d decimalText) MarshalJSON() ([]byte, error) {
	value := string(d)
	data, err := json.Marshal(value)
	return data, err
}

// confLine is an element of confEntity's lines.
type confLine struct {
	SKU string `json:"sku"`
	Qty int    `json:"qty"`
}

// confDims is confEntity's struct-typed (object) field.
type confDims struct {
	W int `json:"w"`
	H int `json:"h"`
}

// These rows distinguish the two relation targets in the corpus.
type (
	confPart  struct{}
	confOwner struct{}
)

// confCatalog is the catalog a generated SDK would declare for the filter
// corpus's resource, conf_entities.
type confCatalog[T any] struct {
	ID      Field[T, string]
	Name    Text[T]
	Status  Field[T, string]
	Count   Ordered[T, int]
	Price   Ordered[T, decimalText]
	Active  Field[T, bool]
	Created Time[T]
	Meta    Document[T, map[string]any]
	Region  Text[T]
	Note    Field[T, string]
	Lines   Elements[T, confLine, []confLine]
	Tags    TextArray[T]
	Labels  TextArray[T]
	Sizes   OrderedArray[T, int]
	Parts   Relation[T, confPart, string]
	Serial  Ordered[T, Quoted[int64]]
	Live    Field[T, Quoted[bool]]
	Big     Ordered[T, Quoted[uint64]]
	Ratio   Ordered[T, Quoted[float64]]
	Score   Ordered[T, float64]
	Day     Ordered[T, string]
	At      Ordered[T, string]
	Span    Field[T, string]
	Addr    Field[T, netip.Addr]
	Subnet  Field[T, netip.Prefix]
	Mac     Field[T, string]
	Key     Field[T, string]
	Spot    Geo[T]
	Dims    Document[T, confDims]
	Blob    Field[T, []byte]
	Owner   Reference[T, confOwner, string]

	// The element catalog of lines, and the target catalogs of parts and
	// owner.
	LineSKU   Field[confLine, string]
	LineQty   Ordered[confLine, int]
	PartState Field[confPart, string]
	OwnerName Text[confOwner]
}

func newConfCatalog[T any]() confCatalog[T] {
	catalog := confCatalog[T]{
		ID:      NewField[T, string]("id"),
		Name:    NewText[T]("name"),
		Status:  NewField[T, string]("status"),
		Count:   NewOrdered[T, int]("count"),
		Price:   NewOrdered[T, decimalText]("price"),
		Active:  NewField[T, bool]("active"),
		Created: NewTime[T]("created"),
		Meta:    NewDocument[T, map[string]any]("meta"),
		Region:  NewText[T]("meta.region"),
		Note:    NewField[T, string]("note"),
		Lines:   NewElements[T, confLine, []confLine]("lines"),
		Tags:    NewTextArray[T]("tags"),
		Labels:  NewTextArray[T]("meta.labels"),
		Sizes:   NewOrderedArray[T, int]("meta.sizes"),
		Parts:   NewRelation[T, confPart, string]("parts"),
		Serial:  NewOrdered[T, Quoted[int64]]("serial"),
		Live:    NewField[T, Quoted[bool]]("live"),
		Big:     NewOrdered[T, Quoted[uint64]]("big"),
		Ratio:   NewOrdered[T, Quoted[float64]]("ratio"),
		Score:   NewOrdered[T, float64]("score"),
		Day:     NewOrdered[T, string]("day"),
		At:      NewOrdered[T, string]("at"),
		Span:    NewField[T, string]("span"),
		Addr:    NewField[T, netip.Addr]("addr"),
		Subnet:  NewField[T, netip.Prefix]("subnet"),
		Mac:     NewField[T, string]("mac"),
		Key:     NewField[T, string]("key"),
		Spot:    NewGeo[T]("spot"),
		Dims:    NewDocument[T, confDims]("dims"),
		Blob:    NewField[T, []byte]("blob"),
		Owner:   NewReference[T, confOwner, string]("owner"),

		LineSKU:   NewField[confLine, string]("sku"),
		LineQty:   NewOrdered[confLine, int]("qty"),
		PartState: NewField[confPart, string]("state"),
		OwnerName: NewText[confOwner]("name"),
	}
	return catalog
}

// ConformanceFilters are the corpus cases the client builds; the server reads each
// as the corpus records, valid or refused with its code.
func ConformanceFilters[T any]() map[string]Cond[T] {
	f := newConfCatalog[T]()
	tag, label, size := f.Tags.Element(), f.Labels.Element(), f.Sizes.Element()
	statusActive := f.Status.Eq("active")
	built := map[string]Cond[T]{
		"eq_string":                         statusActive,
		"eq_number":                         f.Count.Eq(5),
		"eq_bool":                           f.Active.Eq(true),
		"ne_number":                         f.Count.Ne(5),
		"gt_number":                         f.Count.Gt(5),
		"gte_number":                        f.Count.Gte(5),
		"lt_number":                         f.Count.Lt(5),
		"lte_number":                        f.Count.Lte(5),
		"eq_decimal_string":                 f.Price.Eq("10.50"),
		"eq_decimal_number":                 f.Price.Eq("10.5"),
		"gt_decimal_exponent":               f.Price.Gt("1.5E-3"),
		"eq_decimal_beyond_float64":         f.Price.Eq("0.10000000000000001"),
		"in_decimal":                        f.Price.In("9.5", "2", "-0"),
		"err_decimal_beyond_digits":         f.Price.Eq("1e1000"),
		"err_decimal_word":                  f.Price.Eq("ten"),
		"err_decimal_hexadecimal":           f.Price.Eq("0x10"),
		"err_decimal_leading_plus":          f.Price.Eq("+1"),
		"err_decimal_leading_point":         f.Price.Eq(".5"),
		"err_decimal_leading_zero":          f.Price.Eq("007"),
		"err_decimal_exponent_beyond_int32": f.Price.Eq("0e2147483648"),
		"err_decimal_in_member":             f.Price.In("1", "one"),
		"in_array":                          f.Status.In("active", "offline"),
		"nin_array":                         f.Status.Nin("error"),
		"like":                              f.Name.Like("dev%"),
		"ilike":                             f.Name.ILike("DEV%"),
		"contains":                          f.Name.Contains("sensor"),
		"null_true":                         f.Name.Null(),
		"null_false":                        f.Name.NotNull(),
		"exists_true":                       f.Name.NotNull(),
		"not_null_true":                     f.Name.NotNull(),
		"not_null_false":                    f.Name.Null(),
		"null_test_capability_not_null":     f.Note.NotNull(),
		"null_test_capability_null":         f.Note.NotNull(),
		"null_test_capability_exists":       f.Note.NotNull(),
		"and_explicit":                      And(statusActive, f.Count.Gt(5)),
		"or_explicit":                       Or(statusActive, f.Status.Eq("offline")),
		"not_explicit":                      Not(f.Status.Eq("error")),
		"nested_and_or":                     And(f.Active.Eq(true), Or(statusActive, f.Status.Eq("offline"))),
		"time_token_relative":               f.Created.Gt(Ago(7 * 24 * time.Hour)),
		"empty":                             {},
		"err_invalid_enum":                  f.Status.Eq("bogus"),
		"err_nin_enum":                      f.Status.Nin("bogus"),
		"err_like_trailing_escape":          f.Name.Like(`abc\`),
		"json_eq_document":                  f.Meta.Eq(map[string]any{"env": "prod"}),
		"json_eq_dollar_keyed_document":     f.Meta.Eq(map[string]any{"$env": "prod"}),
		"json_eq_mixed_keyed_document":      f.Meta.Eq(map[string]any{"$env": "prod", "region": "eu"}),
		"json_contains":                     f.Meta.Contains(map[string]any{"env": "prod"}),
		"err_json_integer_beyond_int64":     f.Meta.Eq(map[string]any{"n": uint64(math.MaxUint64)}),
		"json_decimal":                      f.Meta.Eq(map[string]any{"n": 0.1}),
		"json_has_key":                      f.Meta.HasKey("env"),
		"path_eq":                           f.Region.Eq("eu"),
		"path_like":                         f.Region.Like("eu-%"),
		"elements_some":                     f.Lines.Some(And(f.LineSKU.Eq("a"), f.LineQty.Gt(2))),
		"elements_none":                     f.Lines.None(f.LineSKU.Eq("a")),
		"elements_every":                    f.Lines.Every(f.LineQty.Gt(2)),
		"array_some_eq":                     f.Tags.Some(tag.Eq("a")),
		"array_some_and":                    f.Sizes.Some(And(size.Gte(1), size.Lt(5))),
		"array_some_or":                     f.Labels.Some(Or(label.Like("a%"), label.Eq("b"))),
		"array_none_not":                    f.Tags.None(Not(tag.In("a", "b"))),
		"array_every_in":                    f.Tags.Every(tag.In("a", "b")),
		"array_some_any":                    f.Labels.Some(Cond[ArrayElement[string]]{}),
		"array_path_contains":               f.Labels.Contains("a", "b"),
		"array_contains_scalar":             f.Tags.Contains("a"),
		"array_path_null":                   f.Sizes.Null(),
		"err_array_element_null_test":       f.Tags.Some(tag.Null()),
		"relation_some":                     f.Parts.Some(f.PartState.Eq("worn")),
		"relation_none_any":                 f.Parts.None(Cond[confPart]{}),
		"relation_every":                    f.Parts.Every(f.PartState.Eq("worn")),
		"relation_key_shorthand":            f.Parts.Eq("p1"),
		"relation_key_list":                 f.Parts.In("p1", "p2"),
		"err_relation_target_enum":          f.Parts.Some(f.PartState.Eq("new")),
		"quoted_eq_int64_max":               f.Serial.Eq(Quote(int64(math.MaxInt64))),
		"quoted_eq_int64_min":               f.Serial.Eq(Quote(int64(math.MinInt64))),
		"quoted_gt_past_2_53":               f.Serial.Gt(Quote(int64(9007199254740992))),
		"quoted_in":                         f.Serial.In(Quote(int64(1)), Quote(int64(9007199254740993))),
		"quoted_eq_bool":                    f.Live.Eq(Quote(true)),
		"quoted_uint64_max":                 f.Big.Eq(Quote(uint64(math.MaxUint64))),
		"quoted_float":                      f.Ratio.Lt(Quote(0.5)),
		"reference_is":                      f.Owner.Is(f.OwnerName.Eq("acme")),
		"reference_is_not":                  f.Owner.IsNot(f.OwnerName.Like("ac%")),
		"reference_key_shorthand":           f.Owner.Eq("o1"),
		"float_gt":                          f.Score.Gt(0.5),
		"date_gt":                           f.Day.Gt("2026-01-01"),
		"err_date_operator":                 f.Day.Gte("2026-01-01"),
		"err_date_spelling":                 f.Day.Eq("01/02/2026"),
		"time_gte":                          f.At.Gte("09:30:00"),
		"err_time_spelling":                 f.At.Eq("half past nine"),
		"interval_in":                       f.Span.In("P1D", "PT2H30M"),
		"err_interval_spelling":             f.Span.Eq("1 day"),
		"inet_eq":                           f.Addr.Eq(netip.MustParseAddr("192.0.2.1")),
		"cidr_eq":                           f.Subnet.Eq(netip.MustParsePrefix("192.0.2.0/24")),
		"err_cidr_host_bits":                f.Subnet.Eq(netip.MustParsePrefix("192.0.2.1/24")),
		"macaddr_ne":                        f.Mac.Ne("08:00:2b:01:02:03"),
		"err_macaddr_spelling":              f.Mac.Ne("08:00:2b"),
		"uuid_in":                           f.Key.In("6ba7b810-9dad-11d1-80b4-00c04fd430c8"),
		"err_uuid_spelling":                 f.Key.Eq("not-a-uuid"),
		"geo_near":                          f.Spot.Near(Point{Lat: 40.7128, Lon: -74.006}, 1500),
		"geo_within_box":                    f.Spot.Within(Box(Point{Lat: 40.8, Lon: -74.1}, Point{Lat: 40.65, Lon: -73.7})),
		"geo_intersects_polygon":            f.Spot.Intersects(Polygon(Point{}, Point{Lat: 1, Lon: 1}, Point{Lon: 1})),
		"err_geo_intersects_two_points":     f.Spot.Intersects(Polygon(Point{}, Point{Lat: 1, Lon: 1})),
		"object_has_key":                    f.Dims.HasKey("w"),
		"object_eq_document":                f.Dims.Eq(confDims{W: 2, H: 3}),
		"err_object_operator":               f.Dims.Contains(confDims{W: 2}),
		"any_null":                          f.Blob.Null(),
		"err_any_operator":                  f.Blob.Eq([]byte("x")),
	}
	return built
}
