package redact

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"reflect"
	"regexp"
	"strings"

	"github.com/ashtonian/pkg/config/internal/credname"
)

// ByteText is v's text redacted, and whether anything was, for a byte slice or
// array.
func ByteText(v reflect.Value) (string, bool) {
	matched := !v.IsValid() || (v.Kind() != reflect.Slice && v.Kind() != reflect.Array) || v.Type().Elem().Kind() != reflect.Uint8
	if matched {
		return "", false
	}
	data := make([]byte, v.Len())
	for i := range data {
		data[i] = byte(v.Index(i).Uint())
	}
	text := string(data)
	masked := Text(text)
	ok := masked != text
	return masked, ok
}

var (
	credentialPEM  = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]+-----.*?(?:-----END [A-Z0-9 ]+-----|\z)`)
	credentialURL  = regexp.MustCompile(`(?:[A-Za-z][A-Za-z0-9+.\-]*:)?//[^\s"'<>]+`)
	credentialAuth = regexp.MustCompile(`(?i)\b(bearer|basic)(\s+)[A-Za-z0-9._~+/=\-]+`)
	credentialJWT  = regexp.MustCompile(`[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*`)
	credentialPair = regexp.MustCompile(`(?i)(["']?)([A-Za-z0-9_.\-]*(?:` +
		strings.Join(sensitivePatterns[:], "|") + `|passwd|pwd|creds|bearer|jwt|(?:tls|client)[-_]?cert)[A-Za-z0-9_.\-]*)(["']?\s*[=:]\s*)("(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.|'')*'|[^\s&;,"'<>]+)`)
)

// nestedStart matches where a URL begins within another: a scheme, or without
// one a username and password. A path can hold a bare "//", so that alone
// begins nothing.
const nestedStart = `[A-Za-z][A-Za-z0-9+.\-]*://|//[^/?#@:]*:[^/?#@]*@`

var (
	nestedURL = regexp.MustCompile(nestedStart)
	// queryMark is what a query's parameters begin and end at: the marks of
	// the URL's own syntax, or the start of another URL.
	queryMark = regexp.MustCompile(`[?&#]|` + nestedStart)
)

// Text is text with the credentials it recognises removed, as
// config.RedactText documents.
func Text(text string) string {
	text = credentialPEM.ReplaceAllString(text, Placeholder)
	text = credentialURL.ReplaceAllStringFunc(text, redactURL)
	text = credentialJWT.ReplaceAllStringFunc(text, func(token string) string {
		header, _, _ := strings.Cut(token, ".")
		decoded, err := base64.RawURLEncoding.DecodeString(header)
		if err != nil {
			return token
		}
		var fields map[string]json.RawMessage
		err = json.Unmarshal(decoded, &fields)
		if err != nil || fields["alg"] == nil {
			return token
		}
		return Placeholder
	})
	text = credentialAuth.ReplaceAllString(text, "${1}${2}"+Placeholder)
	redactText := credentialPair.ReplaceAllStringFunc(text, func(pair string) string {
		parts := credentialPair.FindStringSubmatch(pair)
		value := parts[4]
		if strings.EqualFold(parts[2], "authorization") || strings.EqualFold(parts[2], "proxy-authorization") {
			if strings.EqualFold(value, "Bearer") || strings.EqualFold(value, "Basic") || strings.Contains(value, Placeholder) {
				return pair
			}
		}
		if value == Placeholder {
			return pair
		}
		masked := Placeholder
		if value[0] == '\'' || value[0] == '"' {
			masked = value[:1] + masked + value[len(value)-1:]
		}
		repl := parts[1] + parts[2] + parts[3] + masked
		return repl
	})
	return redactText
}

// redactURL is text, a URL with or without a scheme before its "//", without
// the credentials its userinfo and its query hold, nor those of the URLs that
// follow in it: one in its path, query or fragment, or the next of a list.
//
// The userinfo goes first: an unescaped password can hold a "?", and would
// read as a query.
func redactURL(text string) string {
	withoutUserinfo := redactUserinfo(text)
	redacted := redactQuery(withoutUserinfo)
	return redacted
}

// redactUserinfo is text, a URL and those that follow in it, without the
// credential of each one's userinfo.
func redactUserinfo(text string) string {
	var out strings.Builder
	for text != "" {
		own, following := cutURL(text)
		switch {
		case parses(own, following):
			own = redactParsedUserinfo(own)
		case redactedAuthority(own):
			// URL parsing refuses the marker for its brackets.
		default:
			// An unescaped password can make URL parsing fail, and can hold
			// what reads as another URL. Withhold everything up to the last @
			// rather than echoing it in a diagnostic.
			own, following = withholdToLastAt(text), ""
		}
		out.WriteString(own)
		text = following
	}
	redacted := out.String()
	return redacted
}

// cutURL cuts text, a URL, before the next URL in it.
func cutURL(text string) (own, following string) {
	from := strings.Index(text, "//") + len("//")
	next := nestedURL.FindStringIndex(text[from:])
	if next == nil {
		return text, ""
	}
	end := from + next[0]
	own, following = text[:end], text[end:]
	return own, following
}

// parses reports whether own is a URL that parses, cut before following, the
// URL after it or "".
//
// One that begins before own's authority has ended is the next of a list when
// a separator comes before it and it has own's scheme. Otherwise it may be the
// rest of an unescaped password that holds "://", and own does not parse.
func parses(own, following string) bool {
	scheme, rest, _ := strings.Cut(own, "//")
	authority := authorityOf(rest)
	if following != "" && authority == rest {
		item := strings.TrimRight(own, ",;|")
		if item == own || !strings.HasPrefix(following, scheme+"//") {
			return false
		}
		own = item
	}
	_, err := url.Parse(own)
	ok := err == nil
	return ok
}

// redactParsedUserinfo is text, a URL that parses, without its userinfo's
// credential. The marker is spliced into the text as written: set as a
// url.URL's password its brackets would be percent-escaped.
func redactParsedUserinfo(text string) string {
	scheme, rest, _ := strings.Cut(text, "//")
	authority := authorityOf(rest)
	at := strings.LastIndexByte(authority, '@')
	if at < 0 {
		return text
	}
	masked := Placeholder
	username, _, hasPassword := strings.Cut(authority[:at], ":")
	if hasPassword {
		masked = username + ":" + Placeholder
	}
	s := scheme + "//" + masked + rest[at:]
	return s
}

// authorityOf is the userinfo and host that rest, a URL after its "//",
// begins with.
func authorityOf(rest string) string {
	end := strings.IndexAny(rest, "/?#")
	if end < 0 {
		return rest
	}
	authority := rest[:end]
	return authority
}

// withholdToLastAt is text, a URL that does not parse, with the marker in
// place of all that its last @ may end.
func withholdToLastAt(text string) string {
	scheme, rest, _ := strings.Cut(text, "//")
	at := strings.LastIndexByte(rest, '@')
	if at < 0 {
		return text
	}
	s := scheme + "//" + Placeholder + "@" + rest[at+1:]
	return s
}

// redactQuery is text, a URL and those that follow in it, with the marker in
// place of the value of each query parameter that holds a credential. The scan
// reads the text and needs no parse, so a URL that does not parse is redacted
// alike. The marker is spliced into the query as written: set through
// url.Values its brackets would be percent-escaped and the other parameters
// re-encoded and sorted.
//
// In free text the URL runs to the next space or quote, so punctuation after
// it is part of its last value and is masked with it.
func redactQuery(text string) string {
	var out strings.Builder
	inQuery, inFragment := false, false
	for {
		next := queryMark.FindStringIndex(text)
		if next == nil {
			break
		}
		mark := text[next[0]:next[1]]
		out.WriteString(text[:next[1]])
		text = text[next[1]:]
		switch mark {
		case "?":
			inQuery = !inFragment
		case "&":
		case "#":
			inQuery, inFragment = false, true
		default: // another URL begins
			inQuery, inFragment = false, false
		}
		if inQuery {
			param, rest := redactParam(text)
			out.WriteString(param)
			text = rest
		}
	}
	out.WriteString(text)
	redacted := out.String()
	return redacted
}

// redactParam cuts the query parameter text begins with, up to the next mark,
// and returns it with its value withheld when it holds a credential. A
// sensitive name's value runs to the parameter's end, over any URL in it.
func redactParam(text string) (param, rest string) {
	param = text
	next := queryMark.FindStringIndex(text)
	if next != nil {
		param, rest = text[:next[0]], text[next[0]:]
	}
	name, value, hasValue := strings.Cut(param, "=")
	if !hasValue {
		return param, rest
	}
	if sensitiveQueryParam(name) {
		end := strings.IndexAny(rest, "&#")
		if end < 0 {
			end = len(rest)
		}
		value += rest[:end]
		rest = rest[end:]
		if value == "" {
			return param, rest
		}
		param = name + "=" + Placeholder
		return param, rest
	}
	if escapedCredential(value) {
		param = name + "=" + Placeholder
	}
	return param, rest
}

// escapedCredential reports whether value, a query parameter's as the URL
// writes it, is an escaped URL that holds a credential.
func escapedCredential(value string) bool {
	unescaped, err := url.QueryUnescape(value)
	if err != nil || unescaped == value {
		return false
	}
	redacted := credentialURL.ReplaceAllStringFunc(unescaped, redactURL)
	ok := redacted != unescaped
	return ok
}

// sensitiveQueryParam reports whether name, a query parameter's as the URL
// writes it, is a credential's. It is judged unescaped, and as written when it
// does not unescape.
func sensitiveQueryParam(name string) bool {
	unescaped, err := url.QueryUnescape(name)
	if err != nil {
		unescaped = name
	}
	ok := credname.IsSensitiveQueryParam(unescaped)
	return ok
}

// redactedAuthority reports whether text, a URL, begins with userinfo
// redactUserinfo wrote and the host. An @ past the host is the path's or the
// query's. One before the host's end may close an unescaped password that
// itself holds the marker and an @, so the answer is then no.
func redactedAuthority(text string) bool {
	_, rest, _ := strings.Cut(text, "//")
	userinfo, afterUserinfo, found := strings.Cut(rest, "@")
	if !found || !redactedUserinfo(userinfo) {
		return false
	}
	host := authorityOf(afterUserinfo)
	ok := !strings.Contains(host, "@")
	return ok
}

// redactedUserinfo reports userinfo redactUserinfo wrote: the marker alone, or
// an escaped username and the marker as its password.
func redactedUserinfo(userinfo string) bool {
	if userinfo == Placeholder {
		return true
	}
	user, password, found := strings.Cut(userinfo, ":")
	ok := found && password == Placeholder && !strings.ContainsAny(user, "/?#[]@")
	return ok
}

// Placeholder stands in for a withheld value.
const Placeholder = "[REDACTED]"

// CyclePlaceholder stands in for a struct pointer, map or slice that leads
// back to one already being printed. Printing it with %v instead would
// bypass redaction, or recurse forever.
const CyclePlaceholder = "[CYCLE]"

// sensitivePatterns are the substrings that make a key in free text a
// credential's for [Text]: text is not split into words, so the
// patterns match anywhere in a key. A short credential word (pin, otp, sas,
// salt) is left out: it lies inside ordinary ones, as pin does in mapping.
// Field names, map keys and a URL's query parameters are judged by whole
// words instead (see package credname). This is a fixed-size array (not a
// slice) so it cannot be appended to or reassigned — safe for concurrent
// reads without synchronisation.
var sensitivePatterns = [...]string{ //nolint:gochecknoglobals // immutable table
	"password", "secret", "token", "key", "credential",
	"auth", "private", "apikey", "api_key", "dsn",
	"webhook", "passcode", "signature",
}
