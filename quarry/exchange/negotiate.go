package exchange

import (
	"mime"
	"strconv"
	"strings"
)

// Negotiate is which of offers, the media types a server can answer in, a
// request's Accept field values prefer (RFC 9110 §12.5.1): the index of the
// offer of the highest quality, the first of equals, so offers lists the
// server's own preference. Each offer is a Content-Type's text, parameters
// included (`application/json; charset=utf-8`).
//
// An offer's quality is that of the most specific range that matches it: a
// type before `type/*` before `*/*`, and at equal specificity the one with
// more parameters, each of which the offer must carry (a charset in any
// case). An element that is no media range is skipped, and one whose q is no
// quality is of quality 0.
//
// A request without Accept takes the first offer. When no offer is
// acceptable, or there is none, it reports false with index 0: answer 406, or
// fall back to the first offer, as RFC 9110 allows either.
func Negotiate(accept, offers []string) (int, bool) {
	if len(accept) == 0 {
		acceptable := len(offers) > 0
		return 0, acceptable
	}
	ranges := mediaRanges(accept)
	best, bestQuality := 0, 0
	for i, offer := range offers {
		q := offerQuality(ranges, offer)
		if q > bestQuality {
			best, bestQuality = i, q
		}
	}
	acceptable := bestQuality > 0
	return best, acceptable
}

// mediaRange is one element of an Accept field: a media type, "type/*" or
// "*/*", and its quality, 0 to 1000.
type mediaRange struct {
	kind, subtype string
	params        map[string]string
	quality       int
}

// mediaRanges reads every element of values, Accept fields; an element
// that does not read is skipped.
func mediaRanges(values []string) []mediaRange {
	var ranges []mediaRange
	for _, value := range values {
		for _, element := range splitOutsideQuotes(value, ',') {
			media, params, err := mime.ParseMediaType(strings.TrimSpace(element))
			if err != nil {
				continue
			}
			kind, subtype, _ := strings.Cut(media, "/")
			q := qualityValue(params["q"])
			delete(params, "q")
			ranges = append(ranges, mediaRange{kind: kind, subtype: subtype, params: params, quality: q})
		}
	}
	return ranges
}

// qualityValue is a qvalue's text in thousandths: 1000 for none, and 0 for
// text that is no qvalue.
func qualityValue(text string) int {
	if text == "" {
		return 1000
	}
	q, err := strconv.ParseFloat(text, 64)
	if err != nil || q < 0 || q > 1 {
		return 0
	}
	thousandths := int(q * 1000)
	return thousandths
}

// offerQuality is the quality ranges give offer: the most specific range's
// that matches it, 0 for none and for an offer that is no media type.
func offerQuality(ranges []mediaRange, offer string) int {
	media, params, err := mime.ParseMediaType(offer)
	if err != nil {
		return 0
	}
	kind, subtype, _ := strings.Cut(media, "/")
	best, specificity, parameters := 0, -1, 0
	for _, mr := range ranges {
		matched := 0
		switch {
		case mr.kind == kind && mr.subtype == subtype:
			matched = 2
		case mr.kind == kind && mr.subtype == "*":
			matched = 1
		case mr.kind == "*" && mr.subtype == "*":
			matched = 0
		default:
			continue
		}
		if matched < specificity || matched == specificity && len(mr.params) <= parameters {
			continue
		}
		if mr.matchesParams(params) {
			best, specificity, parameters = mr.quality, matched, len(mr.params)
		}
	}
	return best
}

func (mr mediaRange) matchesParams(params map[string]string) bool {
	for name, want := range mr.params {
		got, ok := params[name]
		if !ok {
			return false
		}
		if name == "charset" && strings.EqualFold(want, got) {
			continue
		}
		if want != got {
			return false
		}
	}
	return true
}
