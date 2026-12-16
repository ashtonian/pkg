package core

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"time"
)

// ParserConfig holds shared configuration for filter and patch parsers.
//
// Its limits follow one rule, which Effective applies and every filter and
// patch parser reads through. Zero selects DefaultConfig's value for
// MaxDepth, MaxCost, MaxConditions, MaxArraySize, MaxDocumentDepth and
// MaxPatternLength, so no value forbids nesting altogether: the smallest
// depth is 1. Zero or less leaves MaxInputSize and MaxPatchCopyBytes
// unlimited. Zero derives MaxListBodySize from MaxInputSize
// (ListBodyLimit). A negative MaxDepth, MaxCost, MaxConditions,
// MaxArraySize, MaxDocumentDepth, MaxPatternLength or MaxListBodySize is
// invalid, as is a MaxDocumentDepth above 1,000 or a MaxPatternLength
// above 12,500 (Validate).
type ParserConfig struct {
	// MaxDepth bounds request structure depth: filter boolean nesting,
	// JSON filter document nesting and patch JSON Pointer segments.
	MaxDepth int
	// MaxCost bounds a filter's estimated cost: about 1 per indexed
	// condition, 10 per unindexed one, more for documents, relations,
	// unanchored patterns and $or.
	MaxCost int
	// MaxInputSize bounds a filter or patch body in bytes. Unlimited, a
	// request body is still bounded (ListBodyLimit, PatchBodyLimit).
	MaxInputSize int
	// MaxListBodySize bounds a list request sent as a POST body, in bytes;
	// zero derives the bound from MaxInputSize (ListBodyLimit).
	MaxListBodySize int
	// MaxConditions bounds a filter's leaf conditions.
	MaxConditions int
	// MaxArraySize bounds $in / $nin members, array $contains elements and
	// the values in a JSON filter document.
	MaxArraySize int
	// MaxDocumentDepth bounds the nesting, arrays and objects alike, of the
	// document a written value leaves at its field: a create or replace
	// member, a merge patch member, and a JSON Patch add, replace, test or
	// array_append value, counted from the field at the depth its path
	// places the value. At most 1,000, the deepest document SQLite's JSON
	// functions read.
	MaxDocumentDepth int
	// MaxPatternLength bounds, in characters, a filter's $like or $ilike
	// pattern, a string's $contains substring and a search term. At most
	// 12,500: SQLite matches no pattern longer than 50,000 bytes, and it
	// renders a character in at most 4.
	MaxPatternLength int
	// MaxPatchCopyBytes bounds the total bytes a patch's copy operations may
	// add to a document during typed apply (copy amplification guard).
	MaxPatchCopyBytes int64
	GeneratorOpts     []GeneratorOption
	// JSONDecoder decodes request documents; nil is StdlibJSON.
	JSONDecoder JSONDecoder
	// Clock is the anchor relative-time tokens (`now-7d`) resolve against,
	// read once per parse; nil is the wall clock in UTC. A parser used on
	// its own sets it here; a quarry resource takes its clock from Bind
	// (quarry.WithClock), and no Option sets it.
	Clock func() time.Time
}

// Now is the anchor relative-time tokens resolve against: Clock, or the
// wall clock in UTC when Clock is nil. A nil config reads the wall clock.
func (c *ParserConfig) Now() time.Time {
	if c == nil || c.Clock == nil {
		now := time.Now().UTC()
		return now
	}
	now := c.Clock()
	return now
}

// Decoder returns the configured JSONDecoder, StdlibJSON when none is.
func (c *ParserConfig) Decoder() JSONDecoder {
	if c != nil && c.JSONDecoder != nil {
		return c.JSONDecoder
	}
	return StdlibJSON{}
}

// listBodyHeadroom is the room a derived list body limit leaves beside the
// filter, which MaxInputSize bounds: a cursor (at most 4 KiB), the sort,
// search and name lists, and the members' JSON.
const listBodyHeadroom = 16 << 10

// defaultMaxBodySize bounds a request body when MaxInputSize is unlimited.
// It is net/http's default header limit (http.DefaultMaxHeaderBytes), which
// bounds a list request sent in a URL.
const defaultMaxBodySize = 1 << 20

// ListBodyLimit returns the bytes a list body may hold: MaxListBodySize when
// it is positive; otherwise MaxInputSize plus 16 KiB for the members beside
// the filter, or 1 MiB when MaxInputSize is unlimited. A nil configuration
// is DefaultConfig.
func (c *ParserConfig) ListBodyLimit() int {
	if c == nil {
		c = DefaultConfig()
	}
	if c.MaxListBodySize > 0 {
		return c.MaxListBodySize
	}
	bodyLimit := c.bodyLimit(listBodyHeadroom)
	return bodyLimit
}

// PatchBodyLimit returns the bytes a patch body may hold: MaxInputSize, the
// size the patch parsers hold a document to, or 1 MiB when MaxInputSize is
// unlimited. A nil configuration is DefaultConfig.
func (c *ParserConfig) PatchBodyLimit() int {
	if c == nil {
		c = DefaultConfig()
	}
	patchBodyLimit := c.bodyLimit(0)
	return patchBodyLimit
}

// bodyLimit is the one rule a request body is bounded by: MaxInputSize plus
// headroom for the members beside what MaxInputSize bounds, or
// defaultMaxBodySize when MaxInputSize is unlimited. Nothing in front of a
// handler bounds a request body as header limits bound a URL, so a body is
// always bounded, whatever the parsers are allowed.
func (c *ParserConfig) bodyLimit(headroom int) int {
	switch {
	case c.MaxInputSize <= 0:
		return defaultMaxBodySize
	case c.MaxInputSize > math.MaxInt-headroom:
		return math.MaxInt
	}
	bodyLimit := c.MaxInputSize + headroom
	return bodyLimit
}

// Effective returns the configuration a parser reads: c with each zero
// MaxDepth, MaxCost, MaxConditions, MaxArraySize, MaxDocumentDepth and
// MaxPatternLength replaced by DefaultConfig's; DefaultConfig for a nil c.
// It returns c itself when no limit needs a default, else a copy, and never
// changes c. It does not validate c.
func (c *ParserConfig) Effective() *ParserConfig {
	if c == nil {
		effective := DefaultConfig()
		return effective
	}
	defaulted := c.MaxDepth != 0 && c.MaxCost != 0 && c.MaxConditions != 0 && c.MaxArraySize != 0 &&
		c.MaxDocumentDepth != 0 && c.MaxPatternLength != 0
	if defaulted {
		return c
	}
	def := DefaultConfig()
	out := *c
	out.GeneratorOpts = slices.Clone(c.GeneratorOpts)
	for _, limit := range []struct{ value, def *int }{
		{&out.MaxDepth, &def.MaxDepth},
		{&out.MaxCost, &def.MaxCost},
		{&out.MaxConditions, &def.MaxConditions},
		{&out.MaxArraySize, &def.MaxArraySize},
		{&out.MaxDocumentDepth, &def.MaxDocumentDepth},
		{&out.MaxPatternLength, &def.MaxPatternLength},
	} {
		if *limit.value == 0 {
			*limit.value = *limit.def
		}
	}
	effective := &out
	return effective
}

// storedDocumentDepth is the deepest document every provider's database
// reads: SQLite's JSON functions refuse JSON nested more than 1,000 levels,
// while PostgreSQL's and CockroachDB's jsonb set no fixed depth.
const storedDocumentDepth = 1000

// matchedPatternLength is the longest pattern, in characters, every
// provider's database matches: SQLite refuses a LIKE or GLOB pattern longer
// than 50,000 bytes (SQLITE_MAX_LIKE_PATTERN_LENGTH), and renders each
// character in at most 4, a 4-byte character as itself, while a GLOB
// escape writes `*`, `?` or `[` in 3 and lower-casing grows none past 4.
// PostgreSQL and CockroachDB set no pattern length.
const matchedPatternLength = 50000 / 4

// Validate refuses a negative MaxDepth, MaxCost, MaxConditions,
// MaxArraySize, MaxDocumentDepth, MaxPatternLength or MaxListBodySize, a
// MaxDocumentDepth above 1,000 and a MaxPatternLength above 12,500, naming
// the option and the value of each, and a JSONDecoder CheckJSONDecoder
// does. A nil configuration is valid.
func (c *ParserConfig) Validate() error {
	if c == nil {
		return nil
	}
	var errs []error
	for _, limit := range []struct {
		option string
		value  int
	}{
		{"WithMaxDepth", c.MaxDepth},
		{"WithMaxCost", c.MaxCost},
		{"WithMaxConditions", c.MaxConditions},
		{"WithMaxArraySize", c.MaxArraySize},
		{"WithMaxDocumentDepth", c.MaxDocumentDepth},
		{"WithMaxPatternLength", c.MaxPatternLength},
		{"WithMaxListBodySize", c.MaxListBodySize},
	} {
		if limit.value < 0 {
			errs = append(errs, fmt.Errorf("%s(%d): a limit is never negative", limit.option, limit.value))
		}
	}
	if c.MaxDocumentDepth > storedDocumentDepth {
		errs = append(errs, fmt.Errorf("WithMaxDocumentDepth(%d): SQLite reads no document nested more than %d levels",
			c.MaxDocumentDepth, storedDocumentDepth))
	}
	if c.MaxPatternLength > matchedPatternLength {
		errs = append(errs, fmt.Errorf("WithMaxPatternLength(%d): SQLite matches no pattern past %d characters of 4 bytes",
			c.MaxPatternLength, matchedPatternLength))
	}
	decoder := c.Decoder()
	_, own := decoder.(StdlibJSON)
	if !own {
		err := CheckJSONDecoder(decoder)
		if err != nil {
			errs = append(errs, fmt.Errorf("WithJSONDecoder: %w", err))
		}
	}
	err := errors.Join(errs...)
	return err
}

// Option configures a Parser.
type Option func(*ParserConfig)

// DefaultConfig returns a ParserConfig with sensible defaults.
func DefaultConfig() *ParserConfig {
	defaultConfig := &ParserConfig{
		MaxDepth:          5,
		MaxCost:           50,
		MaxInputSize:      64 * 1024,
		MaxConditions:     20,
		MaxArraySize:      100,
		MaxDocumentDepth:  64,
		MaxPatternLength:  1024,
		MaxPatchCopyBytes: 1 << 20,
	}
	return defaultConfig
}

// WithMaxPatchCopyBytes bounds the bytes a patch's copy operations may add to
// a document during typed apply. Default 1 MiB; zero or less is unlimited.
func WithMaxPatchCopyBytes(n int64) Option {
	option := func(c *ParserConfig) { c.MaxPatchCopyBytes = n }
	return option
}

// WithMaxDepth sets the maximum request depth: filter boolean nesting, JSON
// filter document nesting and patch JSON Pointer segments. Zero selects the
// default; the smallest depth is 1.
func WithMaxDepth(depth int) Option {
	option := func(c *ParserConfig) { c.MaxDepth = depth }
	return option
}

// WithMaxCost sets the maximum estimated query cost; zero selects the
// default.
func WithMaxCost(cost int) Option {
	option := func(c *ParserConfig) { c.MaxCost = cost }
	return option
}

// WithMaxInputSize sets the maximum size of a filter or patch body in bytes;
// zero or less is unlimited. A list body's bound derives from it unless
// WithMaxListBodySize sets one (ListBodyLimit).
func WithMaxInputSize(size int) Option {
	option := func(c *ParserConfig) { c.MaxInputSize = size }
	return option
}

// WithMaxListBodySize bounds a list request sent as a POST body (quarry's
// Resource.ParseListBody), in bytes. Zero, the default, derives the bound
// from MaxInputSize (ListBodyLimit); a list body is never unbounded, and
// quarry.New refuses a negative size. Set it to at least MaxInputSize
// plus room for the members beside the filter, or a filter that a GET
// carries is refused in a body.
func WithMaxListBodySize(size int) Option {
	option := func(c *ParserConfig) { c.MaxListBodySize = size }
	return option
}

// WithMaxConditions sets the maximum number of filter conditions; zero
// selects the default.
func WithMaxConditions(n int) Option {
	option := func(c *ParserConfig) { c.MaxConditions = n }
	return option
}

// WithMaxArraySize bounds $in / $nin members, array $contains elements and
// the values in a JSON filter document; zero selects the default.
func WithMaxArraySize(n int) Option {
	option := func(c *ParserConfig) { c.MaxArraySize = n }
	return option
}

// WithMaxDocumentDepth bounds how deeply, arrays and objects alike, the
// document a written value leaves at its field may nest: a create or
// replace member, a merge patch member, a JSON Patch add, replace, test or
// array_append value (E2074). Zero selects the default, 64; quarry.New
// refuses one above 1,000, the deepest document SQLite reads.
func WithMaxDocumentDepth(depth int) Option {
	option := func(c *ParserConfig) { c.MaxDocumentDepth = depth }
	return option
}

// WithMaxPatternLength bounds, in characters, a filter's $like or $ilike
// pattern, a string's $contains substring (E2073 naming the field) and a
// search term (E2073 naming its parameter). Zero selects the default,
// 1,024; quarry.New refuses one above 12,500, the most SQLite matches.
func WithMaxPatternLength(n int) Option {
	option := func(c *ParserConfig) { c.MaxPatternLength = n }
	return option
}

// WithGeneratorOptions adds GeneratorOptions used by typed parsers after
// those already set; a later option overrides an earlier one it conflicts
// with.
func WithGeneratorOptions(opts ...GeneratorOption) Option {
	option := func(c *ParserConfig) { c.GeneratorOpts = slices.Concat(c.GeneratorOpts, opts) }
	return option
}

// WithJSONDecoder sets the JSON implementation that decodes request
// documents: filters, patches, and list, create and replace bodies.
// Default: StdlibJSON, which nil selects too. Validate, which a resource's
// declaration runs, refuses one CheckJSONDecoder does. The parsers read
// JSON text whatever the request's encoding: a binding carries another
// encoding to JSON before a route reads it (quarryhttp.WithCodec). Nothing
// quarry writes or reads back itself goes through it: typed patch
// application, a row's state and a cursor have encodings of their own.
func WithJSONDecoder(d JSONDecoder) Option {
	option := func(c *ParserConfig) { c.JSONDecoder = d }
	return option
}
