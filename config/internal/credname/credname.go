// Package credname decides, by its name, whether a field, a map key or a URL's
// query parameter holds a credential.
//
// It imports no other package of config.
package credname

import (
	"iter"
	"strings"
	"unicode"
	"unicode/utf8"
)

// credentialWords are the words that make a field name or map key a
// credential's. A name matches when one of its words (see IsSensitiveName) is
// one of them or its plural, or — for the words of compoundSuffixMin letters or
// more — ends with one, as an unsplit compound such as dbpassword or
// accesstoken does. Shorter words match only whole, so Monkey and Keyspace are
// not keys. A word that names ordinary settings as often (session, cookie,
// cert, seed) is left to a sensitive tag. This is a fixed-size array, not a
// slice, so no caller can append to or reassign the set.
var credentialWords = [...]string{ //nolint:gochecknoglobals // immutable table
	"password", "passwd", "pwd", "pass", "passphrase",
	"secret", "token", "key", "apikey", "accesskey", "secretkey", "privatekey",
	"credential", "cred", "auth", "authorization",
	"private", "dsn",
	"jwt", "bearer", "webhook", "signature", "hmac", "sas", "salt",
	"otp", "totp", "passcode", "pin", "license", "assertion",
}

// queryParamWords are the words that, with credentialWords, make a URL's query
// parameter a credential's. They name ordinary settings in a field name
// (cookie_name) and credentials in an HTTP message. httpx judges the URLs it
// logs by the same words: tools/test_ci_credential_words.py holds the two
// modules' tables to each other.
var queryParamWords = [...]string{ //nolint:gochecknoglobals // immutable table
	"sig", "session", "sessionid", "sid", "cookie",
}

// queryParamNames make a URL's query parameter a credential's as its whole
// name only, in any letter case, and are no word of a longer one: code is the
// name OAuth gives an authorization code, and a word of country_code. Each is
// one of httpx's QueryParams, which tools/test_ci_credential_words.py holds.
var queryParamNames = [...]string{ //nolint:gochecknoglobals // immutable table
	"code",
}

// compoundSuffixMin is the shortest credential word an unsplit compound may
// end with and still match. Below it, suffixes are ordinary words: monkey,
// turkey.
const compoundSuffixMin = 5

// IsSensitiveName reports whether name, a Go field name or a map key, names a
// credential: whether one of its words is a credential word. A name splits at
// every character that is neither a letter nor a digit. Each run between is
// judged whole, so that APIkey is apikey, and then by the words its letter case
// spells (see caseWords). It allocates nothing: map keys are judged on every
// diff and redacted print.
func IsSensitiveName(name string) bool {
	ok := hasCredentialWord(name, nil)
	return ok
}

// IsSensitiveQueryParam reports whether name, a URL query parameter's name
// unescaped, names a credential: whether it is one of queryParamNames, or one
// of its words, split as IsSensitiveName splits them, is a credential word or
// one of queryParamWords. It allocates nothing.
func IsSensitiveQueryParam(name string) bool {
	for _, whole := range queryParamNames {
		if strings.EqualFold(name, whole) {
			return true
		}
	}
	ok := hasCredentialWord(name, queryParamWords[:])
	return ok
}

// hasCredentialWord reports whether one of name's words is one of
// credentialWords or of more.
func hasCredentialWord(name string, more []string) bool {
	for run := range strings.FieldsFuncSeq(name, separatesWords) {
		if credentialWord(run, more) {
			return true
		}
		for word := range caseWords(run) {
			if credentialWord(word, more) {
				return true
			}
		}
	}
	return false
}

func separatesWords(r rune) bool {
	ok := !unicode.IsLetter(r) && !unicode.IsDigit(r)
	return ok
}

// credentialWord reports whether word, in any case, is one of credentialWords
// or of more, or its plural, or ends with one of compoundSuffixMin letters or
// more.
func credentialWord(word string, more []string) bool {
	singular, plural := word, false
	n := len(word)
	if n > 1 && (word[n-1] == 's' || word[n-1] == 'S') {
		singular, plural = word[:n-1], true
	}
	for _, words := range [...][]string{credentialWords[:], more} {
		for _, w := range words {
			if strings.EqualFold(word, w) || plural && strings.EqualFold(singular, w) {
				return true
			}
			if len(w) >= compoundSuffixMin && (hasSuffixFold(word, w) || plural && hasSuffixFold(singular, w)) {
				return true
			}
		}
	}
	return false
}

// hasSuffixFold reports whether s ends with suffix, an ASCII word, in any
// case. A cut inside a multi-byte character cannot equal ASCII.
func hasSuffixFold(s, suffix string) bool {
	ok := len(s) >= len(suffix) && strings.EqualFold(s[len(s)-len(suffix):], suffix)
	return ok
}

// caseWords yields the words of run, letters and digits only, as substrings of
// it: run splits between a lower-case letter and an upper-case one, between a
// letter and a digit, and before the last letter of an upper-case run that a
// lower-case letter follows, unless that letter is the s of a plural acronym.
// HTTPAuthMode is HTTP Auth Mode, APIKey is API Key, UserJWTs is User JWTs and
// S3Secret is S 3 Secret; an all-capitals run such as APIKEY stays one word.
func caseWords(run string) iter.Seq[string] {
	words := func(yield func(string) bool) {
		start := 0
		var prev rune
		for i, r := range run {
			rest := run[i+utf8.RuneLen(r):]
			if i > 0 && wordBoundary(prev, r, rest) {
				if !yield(run[start:i]) {
					return
				}
				start = i
			}
			prev = r
		}
		yield(run[start:])
	}
	return words
}

// wordBoundary reports whether a word starts at r, a letter or digit after
// prev, another one, with rest the text after r.
func wordBoundary(prev, r rune, rest string) bool {
	switch {
	case unicode.IsDigit(prev) != unicode.IsDigit(r):
		return true
	case unicode.IsLower(prev) && unicode.IsUpper(r):
		return true
	case unicode.IsUpper(prev) && unicode.IsUpper(r):
		next, size := utf8.DecodeRuneInString(rest)
		afterNext, _ := utf8.DecodeRuneInString(rest[size:])
		pluralAcronym := next == 's' && !unicode.IsLower(afterNext)
		ok := unicode.IsLower(next) && !pluralAcronym
		return ok
	}
	return false
}
