package httpx

import (
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

// QueryMediaRange describes an Accept-Query item. MediaType is a lower-case
// type/subtype, type/* or */*. Parameter names are lower-case.
type QueryMediaRange struct {
	MediaType string
	Params    map[string]string
}

// ErrInvalidAcceptQuery means the peer's Accept-Query field is unusable.
var ErrInvalidAcceptQuery = errors.New("httpx: invalid Accept-Query")

// ParseAcceptQuery reads all Accept-Query lines as one Structured Field
// list (RFC 10008 §3). An absent field returns nil, nil. A malformed item
// invalidates the entire list.
func ParseAcceptQuery(h http.Header) ([]QueryMediaRange, error) {
	lines := headerValuesFold(h, "Accept-Query")
	raw := strings.Join(lines, ", ")
	raw = strings.TrimLeft(raw, " ")
	var ranges []QueryMediaRange
	for raw != "" {
		item, rest, ok := parseQueryRange(raw)
		if !ok {
			return nil, ErrInvalidAcceptQuery
		}
		ranges = append(ranges, item)
		raw = strings.TrimLeft(rest, " \t")
		if raw == "" {
			break
		}
		raw, ok = strings.CutPrefix(raw, ",")
		raw = strings.TrimLeft(raw, " \t")
		if !ok || raw == "" {
			return nil, ErrInvalidAcceptQuery
		}
	}
	return ranges, nil
}

// RFC 9651 §§4.2.3–4.2.6. Only Tokens and Strings are legal here, even
// for parameter values. A quoted comma or semicolon is part of the value.
var (
	queryFieldValue = regexp.MustCompile(`^(?:[A-Za-z*][A-Za-z0-9!#$%&'*+.^_~|:/\x60-]*|"(?:[\x20-\x21\x23-\x5b\x5d-\x7e]|\\["\\])*")`)
	queryParamKey   = regexp.MustCompile(`^[a-z*][a-z0-9_.*-]*`)
)

func parseQueryRange(raw string) (QueryMediaRange, string, bool) {
	value, rest, ok := queryStringOrToken(raw)
	if !ok {
		return QueryMediaRange{}, "", false
	}
	media, err := mediaTypeKey(value)
	if err != nil || !strings.EqualFold(media, value) {
		return QueryMediaRange{}, "", false
	}
	kind, subtype, _ := strings.Cut(media, "/")
	if media != "*/*" && (strings.Contains(kind, "*") || (subtype != "*" && strings.Contains(subtype, "*"))) {
		return QueryMediaRange{}, "", false
	}

	item := QueryMediaRange{MediaType: media}
	for strings.HasPrefix(rest, ";") {
		rest = strings.TrimLeft(rest[1:], " ")
		name := queryParamKey.FindString(rest)
		if name == "" {
			return QueryMediaRange{}, "", false
		}
		rest, ok = strings.CutPrefix(rest[len(name):], "=")
		if !ok {
			return QueryMediaRange{}, "", false
		}
		value, rest, ok = queryStringOrToken(rest)
		if !ok {
			return QueryMediaRange{}, "", false
		}
		if item.Params == nil {
			item.Params = make(map[string]string)
		}
		item.Params[name] = value
	}
	return item, rest, true
}

func queryStringOrToken(raw string) (string, string, bool) {
	match := queryFieldValue.FindString(raw)
	if match == "" {
		return "", "", false
	}
	rest := raw[len(match):]
	if match[0] != '"' {
		return match, rest, true
	}
	value, err := strconv.Unquote(match)
	ok := err == nil
	return value, rest, ok
}
