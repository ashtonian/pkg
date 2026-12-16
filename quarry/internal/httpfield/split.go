// Package httpfield parses HTTP field syntax shared by Quarry bindings.
package httpfield

// Split splits s at each sep outside a quoted string.
func Split(s string, sep byte) []string {
	var parts []string
	start := 0
	quoted, escaped := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case escaped:
			escaped = false
		case quoted && c == '\\':
			escaped = true
		case c == '"':
			quoted = !quoted
		case !quoted && c == sep:
			parts = append(parts, s[start:i])
			start = i + 1
		}
	}
	parts = append(parts, s[start:])
	return parts
}
