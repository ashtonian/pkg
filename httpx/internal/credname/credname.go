// Package credname decides, by its name, whether a header or query parameter
// holds a credential.
package credname

import (
	"iter"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"github.com/ashtonian/pkg/httpx/internal/semantics"
)

// Redacted stands in for a credential wherever the httpx packages print one.
const Redacted = "[REDACTED]"

// credentialWords are the words that make a header's or a query parameter's
// name a credential's (see IsCredential). When tuning the list, lean
// towards redacting: a value wrongly hidden costs a debugging session, one
// wrongly shown costs a credential.
//
// Up to assertion they are the words config takes for a credential's in a
// field name. The rest name ordinary settings there (cookie_name) and
// credentials in an HTTP message.
var credentialWords = [...]string{ //nolint:gochecknoglobals // immutable table
	"password", "passwd", "pwd", "pass", "passphrase",
	"secret", "token", "key", "apikey", "accesskey", "secretkey", "privatekey",
	"credential", "cred", "auth", "authorization",
	"private", "dsn",
	"jwt", "bearer", "webhook", "signature", "hmac", "sas", "salt",
	"otp", "totp", "passcode", "pin", "license", "assertion",
	"sig", "session", "sessionid", "sid", "cookie",
}

// compoundSuffixMin is the shortest credential word that a name run together
// may end with and still match, as csrftoken does. Shorter ones end ordinary
// words: monkey, bypass, basalt.
const compoundSuffixMin = 5

// Headers always hold a credential. The words cover them too; being
// listed keeps logging.WithLoggedHeaders from showing one. Names are canonical MIME
// header keys.
var Headers = [...]string{ //nolint:gochecknoglobals // immutable table
	"Authorization",
	"Proxy-Authorization",
	"Cookie",
	"Set-Cookie",
	"X-Api-Key",
	"X-Auth-Token",
	"X-Access-Token",
	"X-Refresh-Token",
	"X-Csrf-Token",
	"X-Amz-Security-Token",
}

// nonCredentialHeaders have a credential word in their name and no credential
// in their value.
var nonCredentialHeaders = [...]string{ //nolint:gochecknoglobals // immutable table
	semantics.IdempotencyKeyHeader,
	"Access-Control-Allow-Credentials",
}

// QueryParams always hold a credential, in any case: OAuth tokens
// and codes, API keys and presigned-URL signatures. The words cover all but
// code, which names a credential only as the whole name.
var QueryParams = [...]string{ //nolint:gochecknoglobals // immutable table
	"access_token",
	"id_token",
	"refresh_token",
	"token",
	"code",
	"client_secret",
	"api_key",
	"apikey",
	"key",
	"password",
	"secret",
	"sig",
	"signature",
	"x-amz-signature",
	"x-amz-credential",
	"x-amz-security-token",
	"x-goog-signature",
	"x-goog-credential",
}

// HeaderMemo remembers IsCredentialHeader's answers. The zero value is ready
// to use.
type HeaderMemo struct{ memo memo }

func (m *HeaderMemo) IsCredentialHeader(canonicalName string) bool {
	credential := m.memo.judge(canonicalName, IsCredentialHeader)
	return credential
}

// ParamMemo remembers IsCredentialParam's answers. The zero value is ready to
// use.
type ParamMemo struct{ memo memo }

func (m *ParamMemo) IsCredentialParam(name string) bool {
	credential := m.memo.judge(name, IsCredentialParam)
	return credential
}

// NameMemo remembers IsCredential's answers. The zero value is ready to use.
type NameMemo struct{ memo memo }

func (m *NameMemo) IsCredential(name string) bool {
	credential := m.memo.judge(name, IsCredential)
	return credential
}

// Bounds of a memo. Names beyond either are judged each time.
const (
	maxRememberedNames   = 256
	maxRememberedNameLen = 64
)

// memo remembers a rule's answers. A client sends and receives the same few
// names on every request, and the word rule costs far more than a map lookup.
type memo struct {
	known atomic.Pointer[map[string]bool] // replaced, never changed
	mu    sync.Mutex                      // serializes the replacements
}

func (m *memo) judge(name string, rule func(string) bool) bool {
	known := m.known.Load()
	if known != nil {
		credential, ok := (*known)[name]
		if ok {
			return credential
		}
	}
	credential := rule(name)
	m.remember(name, credential)
	return credential
}

func (m *memo) remember(name string, credential bool) {
	if len(name) > maxRememberedNameLen {
		return
	}
	known := m.known.Load()
	if known != nil && len(*known) >= maxRememberedNames {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	next := map[string]bool{}
	known = m.known.Load()
	if known != nil {
		if len(*known) >= maxRememberedNames {
			return
		}
		next = maps.Clone(*known)
	}
	next[strings.Clone(name)] = credential
	m.known.Store(&next)
}

// IsCredentialHeader reports whether the header canonicalName, a canonical MIME
// header key, holds a credential by its name. logging.Transport redacts such
// headers and cache.Transport partitions on them.
func IsCredentialHeader(canonicalName string) bool {
	if slices.Contains(nonCredentialHeaders[:], canonicalName) {
		return false
	}
	ok := IsCredential(canonicalName)
	return ok
}

// IsCredentialParam reports whether the query parameter name, in any case, holds
// a credential by its name.
func IsCredentialParam(name string) bool {
	lower := strings.ToLower(name)
	if slices.Contains(QueryParams[:], lower) {
		return true
	}
	ok := IsCredential(name) // the name's case tells its words apart
	return ok
}

// IsCredential reports whether name, a header's or a query parameter's,
// is a credential's: whether one of its words is a credential word. Each run
// of letters and digits is judged whole, so that APIkey is apikey, and then
// by the words its letter case spells.
func IsCredential(name string) bool {
	separator := func(r rune) bool {
		ok := !unicode.IsLetter(r) && !unicode.IsDigit(r)
		return ok
	}
	for run := range strings.FieldsFuncSeq(name, separator) {
		if isCredentialWord(run) {
			return true
		}
		for word := range caseWords(run) {
			if isCredentialWord(word) {
				return true
			}
		}
	}
	return false
}

// isCredentialWord reports whether word, in any case, is a credential word or
// its plural, or ends with one of compoundSuffixMin letters or more.
func isCredentialWord(word string) bool {
	word = strings.ToLower(word)
	singular := strings.TrimSuffix(word, "s")
	for _, credential := range credentialWords {
		if word == credential || singular == credential {
			return true
		}
		if len(credential) < compoundSuffixMin {
			continue
		}
		if strings.HasSuffix(word, credential) || strings.HasSuffix(singular, credential) {
			return true
		}
	}
	return false
}

// caseWords yields the words of run, letters and digits only. A word starts
// at an upper-case letter after a lower-case one, where letters meet digits,
// and at the last letter of an upper-case run that a lower-case letter
// follows, unless that letter is the s of a plural acronym: AWSAccessKeyId is
// AWS Access Key Id, userJWTs is user JWTs and key2 is key 2.
func caseWords(run string) iter.Seq[string] {
	words := func(yield func(string) bool) {
		start := 0
		var previous rune
		for i, r := range run {
			rest := run[i+utf8.RuneLen(r):]
			if i > 0 && startsWord(previous, r, rest) {
				if !yield(run[start:i]) {
					return
				}
				start = i
			}
			previous = r
		}
		yield(run[start:])
	}
	return words
}

// startsWord reports whether a word starts at r, which follows previous and
// precedes rest.
func startsWord(previous, r rune, rest string) bool {
	if unicode.IsDigit(previous) != unicode.IsDigit(r) {
		return true
	}
	if !unicode.IsUpper(r) {
		return false
	}
	if unicode.IsLower(previous) {
		return true
	}
	next, size := utf8.DecodeRuneInString(rest)
	afterNext, _ := utf8.DecodeRuneInString(rest[size:])
	pluralAcronym := next == 's' && !unicode.IsLower(afterNext)
	ok := unicode.IsUpper(previous) && unicode.IsLower(next) && !pluralAcronym
	return ok
}
