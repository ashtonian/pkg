package logging

import (
	"regexp"
	"strings"
)

// headerURLRedactor returns the function that redacts the URLs in a value of the
// named header, or nil when the header carries none. A URL's query and userinfo
// hold credentials there as readily as in the request URL: an OAuth callback's
// code in Location, a previous page's token in Referer, a signed next page in
// Link.
func (t *Transport) headerURLRedactor(canonicalName string) func(string) string {
	var redact func(string) string
	switch canonicalName {
	case "Referer", "Location", "Content-Location":
		redact = t.redactURLString
	case "Link":
		redact = t.redactLink
	case "Refresh":
		redact = t.redactRefresh
	}
	return redact
}

// The grammar of a Link header, RFC 8288 section 3: `<target>; name=value, …`.
const (
	httpToken        = "[!#$%&'*+\\-.^_`|~0-9A-Za-z]+"
	httpQuotedString = `"(?:[^"\\]|\\.)*"`

	linkParamPattern = `;[ \t]*(?:(` + httpToken + `)[ \t]*(?:=[ \t]*(` + httpToken + `|` + httpQuotedString + `))?)?`
	linkValuePattern = `^[ \t,]*<([^<>]*)>((?:[ \t]*` + linkParamPattern + `)*)[ \t]*(?:,[ \t,]*|$)`
)

var (
	linkParam  = regexp.MustCompile(`(?s)` + linkParamPattern)
	linkValue  = regexp.MustCompile(`(?s)` + linkValuePattern)
	quotedPair = regexp.MustCompile(`(?s)\\(.)`)
)

// redactLink redacts the target and the anchor of every link in a Link header
// and keeps the text around them. A value that is not a list of links is
// redacted whole.
func (t *Transport) redactLink(value string) string {
	var out strings.Builder
	rest := value
	for rest != "" {
		link := linkValue.FindStringSubmatchIndex(rest)
		if link == nil {
			return Redacted
		}
		end, targetStart, targetEnd, paramsStart, paramsEnd := link[1], link[2], link[3], link[4], link[5]
		out.WriteString(rest[:targetStart])
		out.WriteString(t.redactURLString(rest[targetStart:targetEnd]))
		out.WriteString(rest[targetEnd:paramsStart])
		out.WriteString(t.redactLinkAnchors(rest[paramsStart:paramsEnd]))
		out.WriteString(rest[paramsEnd:end])
		rest = rest[end:]
	}
	redacted := out.String()
	return redacted
}

// redactLinkAnchors redacts the URL of each anchor parameter. It reads every
// parameter in turn, so that text inside another one's quoted value is not
// taken for an anchor.
func (t *Transport) redactLinkAnchors(params string) string {
	redacted := linkParam.ReplaceAllStringFunc(params, func(param string) string {
		parts := linkParam.FindStringSubmatch(param)
		name, value := parts[1], parts[2]
		if value == "" || !strings.EqualFold(name, "anchor") {
			return param
		}
		before := strings.TrimSuffix(param, value)
		if value[0] != '"' {
			anchor := before + t.redactURLString(value)
			return anchor
		}
		unescaped := quotedPair.ReplaceAllString(value[1:len(value)-1], "$1")
		anchor := before + httpQuote(t.redactURLString(unescaped))
		return anchor
	})
	return redacted
}

// httpQuote writes value as an HTTP quoted-string.
func httpQuote(value string) string {
	escaper := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	quoted := `"` + escaper.Replace(value) + `"`
	return quoted
}

// refreshForm is the declarative refresh of the HTML standard: the seconds,
// then optionally a separator, `url=` and the URL.
var refreshForm = regexp.MustCompile(`(?is)^(\s*[0-9.]+(?:$|\s*[;,]\s*|\s+)(?:url\s*=\s*)?)(.*)$`)

// redactRefresh redacts the URL of a Refresh header and keeps the text around
// it. A value of another form is redacted whole.
func (t *Transport) redactRefresh(value string) string {
	parts := refreshForm.FindStringSubmatch(value)
	if parts == nil {
		return Redacted
	}
	before, target := parts[1], parts[2]
	if target == "" {
		return value
	}
	quote := target[:1]
	if quote != `"` && quote != `'` {
		redacted := before + t.redactURLString(target)
		return redacted
	}
	// A browser takes a URL whose closing quote is missing, and drops what
	// follows one that is there.
	quoted, after, closed := strings.Cut(target[1:], quote)
	dropped := strings.TrimSpace(after)
	if dropped != "" {
		return Redacted
	}
	redacted := before + quote + t.redactURLString(quoted)
	if closed {
		redacted += quote
	}
	return redacted
}
