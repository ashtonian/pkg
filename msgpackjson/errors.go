package msgpackjson

import (
	"errors"
	"strconv"
	"strings"
)

// ErrUnknownField is matched by the error of a codec made with
// [WithDisallowUnknownFields] for a map key no field of the destination
// takes. The document itself is well formed.
var ErrUnknownField = errors.New("msgpackjson: unknown field")

// UnknownFieldError is the refusal of a map key no field of the destination
// takes. It matches [ErrUnknownField].
type UnknownFieldError struct {
	// Pointer locates the key in the document as an RFC 6901 JSON Pointer,
	// such as /items/2/colour.
	Pointer string
}

// Error names the key by its pointer.
func (e *UnknownFieldError) Error() string {
	message := ErrUnknownField.Error() + " " + e.Pointer
	return message
}

// Unwrap returns [ErrUnknownField].
func (e *UnknownFieldError) Unwrap() error { return ErrUnknownField }

// span is a range of the document.
type span struct {
	start, end int
}

// openContainer is an array or map on the way to a place in the document.
// A map's keys and values count as elements alike.
type openContainer struct {
	kind  wireKind
	count uint64
	taken uint64
	key   span // the last key taken
}

// pointerTo returns the JSON Pointer of the value or map key at target in a
// checked document. Decoding keeps no path, so only an error pays for one:
// a single walk up to the target, whatever the nesting.
func pointerTo(data []byte, target int) string {
	var open []openContainer
	for pos := 0; pos < target; {
		h, next, err := readHead(data, pos)
		if err != nil {
			break
		}
		if len(open) > 0 {
			parent := &open[len(open)-1]
			if parent.kind == wireMap && parent.taken%2 == 0 {
				parent.key = span{start: next, end: next + int(h.n)}
			}
			parent.taken++
		}
		switch h.kind {
		case wireArray:
			open = append(open, openContainer{kind: wireArray, count: h.n})
		case wireMap:
			open = append(open, openContainer{kind: wireMap, count: 2 * h.n})
		default:
			next = skip(data, pos)
		}
		pos = next
		for len(open) > 0 && open[len(open)-1].taken == open[len(open)-1].count {
			open = open[:len(open)-1]
		}
	}
	if len(open) == 0 {
		return ""
	}
	// Every container but the innermost has taken the element that leads to
	// the target. The innermost is about to: the target is its next element.
	innermost := &open[len(open)-1]
	if innermost.kind == wireMap && innermost.taken%2 == 0 {
		h, next, err := readHead(data, target)
		if err == nil {
			innermost.key = span{start: next, end: next + int(h.n)}
		}
	}
	innermost.taken++
	var pointer strings.Builder
	escaper := strings.NewReplacer("~", "~0", "/", "~1")
	for _, container := range open {
		pointer.WriteByte('/')
		if container.kind == wireArray {
			pointer.WriteString(strconv.FormatUint(container.taken-1, 10))
			continue
		}
		key := string(data[container.key.start:container.key.end])
		pointer.WriteString(escaper.Replace(key))
	}
	path := pointer.String()
	return path
}
