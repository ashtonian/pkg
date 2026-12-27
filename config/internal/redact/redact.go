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
// the credentials its userinfo and its query hold.
func redactURL(text string) string {
	withoutUserinfo := redactUserinfo(text)
	redacted := redactQuery(withoutUserinfo)
	return redacted
}

// redactUserinfo is text, a URL, without its userinfo's credential.
func redactUserinfo(text string) string {
	u, err := url.Parse(text)
	if err == nil {
		if u.User == nil {
			return text
		}
		// Set as a password, the marker's brackets would be percent-escaped:
		// splice it into the rendered URL instead.
		masked := Placeholder
		_, hasPassword := u.User.Password()
		if hasPassword {
			masked = url.User(u.User.Username()).String() + ":" + Placeholder
		}
		origin := "//"
		if u.Scheme != "" {
			origin = u.Scheme + "://"
		}
		rendered := u.String()
		rest, ok := strings.CutPrefix(rendered, origin+u.User.String()+"@")
		if ok {
			s := origin + masked + "@" + rest
			return s
		}
		u.User = url.User(Placeholder)
		uString := u.String()
		return uString
	}
	// An unescaped password can make URL parsing fail. Withhold the entire
	// apparent userinfo rather than echoing it in a diagnostic — unless it is
	// already redacted, which URL parsing also refuses for its brackets.
	scheme, rest, _ := strings.Cut(text, "//")
	if redactedAuthority(rest) {
		return text
	}
	at := strings.LastIndexByte(rest, '@')
	if at >= 0 {
		s := scheme + "//" + Placeholder + "@" + rest[at+1:]
		return s
	}
	return text
}

// redactQuery is rawURL with the marker in place of the value of each query
// parameter whose name is a credential's. The scan reads the text and needs no
// parse, so a URL that does not parse is redacted alike. The marker is spliced
// into the query as written: set through url.Values its brackets would be
// percent-escaped and the other parameters re-encoded and sorted.
//
// In free text the URL runs to the next space or quote, so punctuation after
// it is part of its last value and is masked with it.
func redactQuery(rawURL string) string {
	beforeFragment, fragment, hasFragment := strings.Cut(rawURL, "#")
	beforeQuery, query, hasQuery := strings.Cut(beforeFragment, "?")
	if !hasQuery {
		return rawURL
	}
	params := strings.Split(query, "&")
	masked := false
	for i, param := range params {
		name, value, hasValue := strings.Cut(param, "=")
		if !hasValue || value == "" || value == Placeholder {
			continue
		}
		if !sensitiveQueryParam(name) {
			continue
		}
		params[i] = name + "=" + Placeholder
		masked = true
	}
	if !masked {
		return rawURL
	}
	redacted := beforeQuery + "?" + strings.Join(params, "&")
	if hasFragment {
		redacted += "#" + fragment
	}
	return redacted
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

// redactedAuthority reports whether rest, a URL after its "//", begins with
// userinfo redactUserinfo wrote and the host. An @ past the host is the
// path's or the query's. One before the host's end may close an unescaped
// password that itself holds the marker and an @, so the answer is then no.
func redactedAuthority(rest string) bool {
	userinfo, afterUserinfo, found := strings.Cut(rest, "@")
	if !found || !redactedUserinfo(userinfo) {
		return false
	}
	host := afterUserinfo
	end := strings.IndexAny(afterUserinfo, "/?#")
	if end >= 0 {
		host = afterUserinfo[:end]
	}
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
