package cache

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ashtonian/pkg/httpx/internal/semantics"
)

// cacheDirectives holds the Cache-Control directives the cache acts on
// (RFC 9111 §5.2). A duration of -1 means the directive is absent.
type cacheDirectives struct {
	noStore, noCache, mustRevalidate, onlyIfCached bool

	maxAge, minFresh     time.Duration // -1 when absent
	maxStale             time.Duration // -1 when absent; maxStaleAny covers a bare max-stale
	maxStaleAny          bool
	staleWhileRevalidate time.Duration // -1 when absent
	staleIfError         time.Duration // -1 when absent
}

func parseCacheControl(h http.Header) cacheDirectives {
	d := cacheDirectives{maxAge: -1, minFresh: -1, maxStale: -1, staleWhileRevalidate: -1, staleIfError: -1}
	for _, field := range semantics.HeaderValuesFold(h, "Cache-Control") {
		for field != "" {
			part, rest, valid := cutDirective(field)
			if !valid {
				d.noCache = true
				d.noStore = true
				break
			}
			field = rest
			name, value, _ := strings.Cut(strings.TrimSpace(part), "=")
			value = strings.TrimSpace(value)
			if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
				value = value[1 : len(value)-1]
			}
			lower := strings.ToLower(strings.TrimSpace(name))
			switch lower {
			case "no-store":
				d.noStore = true
			case "no-cache":
				d.noCache = true
			case "must-revalidate", "proxy-revalidate":
				d.mustRevalidate = true
			case "only-if-cached":
				d.onlyIfCached = true
			case "max-age":
				// RFC 9111 §4.2.1 permits the first occurrence. An
				// invalid lifetime must not fall through to Expires.
				if d.maxAge < 0 {
					age := deltaSeconds(value)
					d.maxAge = max(age, 0)
				}
			case "min-fresh":
				d.minFresh = deltaSeconds(value)
			case "max-stale":
				if value == "" {
					d.maxStaleAny = true
				} else {
					d.maxStale = deltaSeconds(value)
				}
			case "stale-while-revalidate":
				d.staleWhileRevalidate = deltaSeconds(value)
			case "stale-if-error":
				d.staleIfError = deltaSeconds(value)
			}
		}
	}
	return d
}

// A comma inside a quoted extension is part of its value (RFC 9110 §5.6.4).
func cutDirective(field string) (part, rest string, valid bool) {
	quoted := false
	for i := 0; i < len(field); i++ {
		switch field[i] {
		case '"':
			quoted = !quoted
		case '\\':
			if quoted {
				i++
			}
		case ',':
			if !quoted {
				part, rest = field[:i], field[i+1:]
				return part, rest, true
			}
		}
	}
	valid = !quoted
	return field, "", valid
}

// deltaSeconds parses a delta-seconds value (RFC 9111 §1.2.2): a
// non-negative integer that saturates rather than overflows. An invalid
// value yields -1 (absent).
func deltaSeconds(s string) time.Duration {
	if s == "" || s[0] < '0' || s[0] > '9' {
		return -1
	}
	n, err := strconv.ParseInt(s, 10, 64)
	switch {
	case errors.Is(err, strconv.ErrRange):
		return time.Duration(math.MaxInt64)
	case err != nil:
		return -1
	case n > int64(math.MaxInt64/time.Second):
		return time.Duration(math.MaxInt64)
	}
	seconds := time.Duration(n) * time.Second
	return seconds
}

// freshness is a stored response's freshness at one instant.
type freshness struct {
	lifetime time.Duration // freshness lifetime (RFC 9111 §4.2.1)
	age      time.Duration // current age (§4.2.3)
}

func (f freshness) fresh() bool {
	fresh := f.lifetime > f.age
	return fresh
}

// staleness is how long the response has been stale; zero while fresh.
func (f freshness) staleness() time.Duration {
	staleness := max(f.age-f.lifetime, 0)
	return staleness
}

// computeFreshness evaluates entry at now as a private cache: s-maxage is
// ignored and there is no heuristic freshness.
func computeFreshness(entry *Response, cc cacheDirectives, now time.Time) freshness {
	date := entry.ResponseTime
	d, err := http.ParseTime(entry.Header.Get("Date"))
	if err == nil {
		date = d
	}

	apparentAge := max(entry.ResponseTime.Sub(date), 0)
	ageValue := max(deltaSeconds(entry.Header.Get("Age")), 0)
	responseDelay := max(entry.ResponseTime.Sub(entry.RequestTime), 0)
	correctedInitialAge := max(apparentAge, addAge(ageValue, responseDelay))
	age := addAge(correctedInitialAge, max(now.Sub(entry.ResponseTime), 0))

	var lifetime time.Duration
	switch {
	case cc.noCache:
		lifetime = 0
	case cc.maxAge >= 0:
		lifetime = cc.maxAge
	default:
		exp, parseTimeErr := http.ParseTime(entry.Header.Get("Expires"))
		if parseTimeErr == nil {
			lifetime = max(exp.Sub(date), 0)
		}
	}
	f := freshness{lifetime: lifetime, age: age}
	return f
}

// addAge adds two non-negative ages, saturating: an Age near the largest
// duration must stay ancient, not wrap around to fresh.
func addAge(a, b time.Duration) time.Duration {
	if a > time.Duration(math.MaxInt64)-b {
		return time.Duration(math.MaxInt64)
	}
	age := a + b
	return age
}

// reusePath is how a stored response would reach the caller.
type reusePath int

const (
	reuseDirect            reusePath = iota // as-is, without contacting the origin
	reuseWhileRevalidating                  // stale, while a background request refreshes it
	reuseOnError                            // stale, because validation failed
)

// reusePolicy is one request's freshness decision for one stored response
// (RFC 9111 §4.2.4, §5.2; RFC 5861). Every reuse path consults it, evaluated
// at the instant that path would serve. Precedence, strongest first:
//
//  1. no-cache, in the request or the response, allows no reuse without
//     a successful validation.
//  2. The request's max-age (age at most N) and min-fresh (at least N of
//     freshness left, so never a stale response) are requirements that no
//     stale permission relaxes.
//  3. A stale response needs a permission covering its staleness: the
//     request's max-stale on any path, otherwise the path's own window — the
//     larger of the response's stale-while-revalidate or stale-if-error and
//     the configured one. must-revalidate withdraws every permission.
type reusePolicy struct {
	entry     *Response
	resp, req cacheDirectives

	// Configured stale windows.
	staleWhileRevalidate, staleIfError time.Duration
}

// freshness evaluates the stored response at now.
func (p reusePolicy) freshness(now time.Time) freshness {
	f := computeFreshness(p.entry, p.resp, now)
	return f
}

// allows reports whether path may serve the stored response at freshness f.
func (p reusePolicy) allows(path reusePath, f freshness) bool {
	if p.req.noCache || p.resp.noCache {
		return false
	}
	if p.req.maxAge >= 0 && f.age > p.req.maxAge {
		return false
	}
	if p.req.minFresh >= 0 {
		allows := f.fresh() && f.lifetime-f.age >= p.req.minFresh
		return allows
	}
	if f.fresh() {
		return true
	}
	if p.resp.mustRevalidate {
		return false
	}
	matched := p.req.maxStaleAny || (p.req.maxStale >= 0 && f.staleness() <= p.req.maxStale)
	if matched {
		return true
	}
	var window time.Duration
	switch path {
	case reuseWhileRevalidating:
		window = max(p.resp.staleWhileRevalidate, p.staleWhileRevalidate)
	case reuseOnError:
		window = max(p.resp.staleIfError, p.staleIfError)
	}
	allows := window > 0 && f.staleness() <= window
	return allows
}

// hasValidator reports whether h carries a validator a conditional request
// can use.
func hasValidator(h http.Header) bool {
	ok := h.Get("ETag") != "" || h.Get("Last-Modified") != ""
	return ok
}
