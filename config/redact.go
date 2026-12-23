package config

import "github.com/ashtonian/pkg/config/internal/redact"

// RedactText removes recognizable credentials from text: URL userinfo, PEM
// blocks, credential key/value pairs, Basic/Bearer credentials and JWTs.
// URLs keep their username, host and path when a password is present,
// postgres://alice:[REDACTED]@db.internal/app; userinfo without one is
// withheld whole, https://[REDACTED]@api.internal/. A URL without a scheme,
// //alice:[REDACTED]@db.internal/app, is treated alike. Other text is
// retained. This is a diagnostic filter, not a secret detector: keep
// sensitive tags on fields whose values need protection regardless of shape.
func RedactText(text string) string {
	masked := redact.Text(text)
	return masked
}
