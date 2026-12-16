package exchange

import (
	"fmt"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
)

// entityTag is tag, a tagger's name of a row's state, as the strong
// entity-tag an ETag field sends: in double quotes. A tag an entity-tag
// cannot hold (empty, or holding a quote, a space, a control character or
// DEL; RFC 9110 §8.8.3's etagc) is the tagger's error.
func entityTag(tag string) (string, error) {
	if tag == "" {
		err := fmt.Errorf("exchange: the tagger named a row's state with no text")
		return "", err
	}
	for i := 0; i < len(tag); i++ {
		c := tag[i]
		if c <= ' ' || c == '"' || c == 0x7f {
			err := fmt.Errorf("exchange: the tagger's tag %q holds %q, which an entity-tag cannot", tag, c)
			return "", err
		}
	}
	quoted := `"` + tag + `"`
	return quoted, nil
}

// condition is what an If-Match or If-None-Match field list names: any
// current state ("*"), or entity-tags, each with its quotes, weak ones
// marked.
type condition struct {
	any  bool
	tags []conditionTag
}

type conditionTag struct {
	tag  string
	weak bool
}

// matchesStrong reports whether the condition names etag by the strong
// comparison If-Match uses (RFC 9110 §13.1.1): a weak tag matches nothing.
func (c condition) matchesStrong(etag string) bool {
	if c.any {
		return true
	}
	for _, t := range c.tags {
		if !t.weak && t.tag == etag {
			return true
		}
	}
	return false
}

// matchesWeak reports whether the condition names etag by the weak
// comparison If-None-Match uses (RFC 9110 §13.1.2).
func (c condition) matchesWeak(etag string) bool {
	if c.any {
		return true
	}
	for _, t := range c.tags {
		if t.tag == etag {
			return true
		}
	}
	return false
}

// preconditions are a request's If-Match and If-None-Match fields.
type preconditions struct {
	match, noneMatch       condition
	hasMatch, hasNoneMatch bool
}

// conditional reports whether the request sent either field.
func (p preconditions) conditional() bool {
	sent := p.hasMatch || p.hasNoneMatch
	return sent
}

// readPreconditions reads req's If-Match and If-None-Match fields: each
// "*" or a list of entity-tags (RFC 9110 §13.1.1, §13.1.2). An If-Match
// the grammar does not read is E2067, never read as no condition, so a
// write is never made without the precondition its client sent; an
// If-None-Match is read tag by tag up to text that is no tag, as a failed
// If-None-Match only withholds an answer the request would otherwise get.
func readPreconditions(req Request) (preconditions, error) {
	var p preconditions
	for _, value := range req.header("If-Match") {
		p.hasMatch = true
		trimmed := strings.TrimSpace(value)
		if trimmed == "*" {
			p.match.any = true
			continue
		}
		tags, ok := readEntityTags(value)
		if !ok {
			err := core.NewError(filter.ECodeInvalidListParam, fmt.Sprintf("If-Match %q is not * or a list of entity-tags", value),
				core.WithDetail("header", "If-Match"))
			return preconditions{}, err
		}
		p.match.tags = append(p.match.tags, tags...)
	}
	for _, value := range req.header("If-None-Match") {
		p.hasNoneMatch = true
		trimmed := strings.TrimSpace(value)
		if trimmed == "*" {
			p.noneMatch.any = true
			continue
		}
		tags, _ := readEntityTags(value)
		p.noneMatch.tags = append(p.noneMatch.tags, tags...)
	}
	return p, nil
}

// The outcomes of evaluating a request's preconditions.
type outcome int

const (
	// proceed is preconditions that hold, or none.
	proceed outcome = iota
	// notModified is a GET or a HEAD whose If-None-Match names the
	// target's tag: 304.
	notModified
	// failed is a precondition that does not hold: 412, nothing done.
	failed
)

// evaluate holds a target that exists, whose current state is tagged
// etag ("" for a state with no tag), to p, as RFC 9110 §13.2.2 orders
// them: If-Match first, by the strong comparison, "*" holding for any
// state; then If-None-Match, by the weak comparison, "*" naming any state,
// which fails GET, HEAD or QUERY as not modified and any other method as
// failed. A
// target that does not exist is answered without its preconditions
// (§13.2.1): 404, as the request without them would be.
func (p preconditions) evaluate(method, etag string) outcome {
	if p.hasMatch {
		held := p.match.any || (etag != "" && p.match.matchesStrong(etag))
		if !held {
			return failed
		}
	}
	if p.hasNoneMatch {
		named := p.noneMatch.any || (etag != "" && p.noneMatch.matchesWeak(etag))
		safe := method == "GET" || method == "HEAD" || method == "QUERY"
		if named && safe {
			return notModified
		}
		if named {
			return failed
		}
	}
	return proceed
}

// readEntityTags reads a comma list of entity-tags, each `[W/] DQUOTE
// *etagc DQUOTE`, and reports whether all of list is tags; the tags read
// before text that is no tag come back either way. Empty elements are
// skipped (RFC 9110 §5.6.1).
func readEntityTags(list string) ([]conditionTag, bool) {
	var tags []conditionTag
	rest := list
	for {
		rest = strings.TrimLeft(rest, " \t,")
		if rest == "" {
			return tags, true
		}
		weak := strings.HasPrefix(rest, "W/")
		if weak {
			rest = rest[2:]
		}
		if !strings.HasPrefix(rest, `"`) {
			return tags, false
		}
		end := strings.IndexByte(rest[1:], '"')
		if end < 0 {
			return tags, false
		}
		tag := rest[:end+2]
		for i := 1; i < len(tag)-1; i++ {
			c := tag[i]
			if c <= ' ' || c == 0x7f {
				return tags, false
			}
		}
		tags = append(tags, conditionTag{tag: tag, weak: weak})
		rest = strings.TrimLeft(rest[end+2:], " \t")
		if rest != "" && rest[0] != ',' {
			return tags, false
		}
	}
}
