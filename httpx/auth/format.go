package auth

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/ashtonian/pkg/httpx/internal/credname"
)

// The types that hold a credential print the rest of their fields and
// credname.Redacted in its place, through fmt, log/slog and encoding/json.
//
// Each has Format because fmt calls String for some verbs only, and formats the
// fields themselves for the others. The receivers are values so that a provider
// held by value in another struct is covered too. secret covers what no method
// can: a value in an unexported field.

// secret holds a credential behind a pointer to a string. fmt calls no method on
// a value in an unexported field and formats what it holds by reflection, where
// it prints such a pointer as an address. It follows a pointer to a struct there
// when the verb is a wrong one for a pointer, such as %s, so holding the provider
// itself by pointer is not enough.
type secret struct{ value *string }

func newSecret(value string) secret {
	held := secret{value: &value}
	return held
}

// reveal returns the credential, empty for the zero secret.
func (s secret) reveal() string {
	if s.value == nil {
		return ""
	}
	return *s.value
}

// String returns the provider without its token.
func (p Bearer) String() string { return "Bearer{" + credname.Redacted + "}" }

// GoString implements fmt.GoStringer as String does.
func (p Bearer) GoString() string {
	text := p.String()
	return text
}

// Format implements fmt.Formatter: every verb prints String.
func (p Bearer) Format(state fmt.State, _ rune) { writeText(state, p) }

// LogValue implements slog.LogValuer without the token.
func (p Bearer) LogValue() slog.Value {
	group := slog.GroupValue(slog.String("token", credname.Redacted))
	return group
}

// MarshalJSON implements json.Marshaler without the token.
func (p Bearer) MarshalJSON() ([]byte, error) {
	encoded, err := json.Marshal(struct{ Token string }{credname.Redacted})
	return encoded, err
}

// String returns the provider without its password.
func (p Basic) String() string {
	text := fmt.Sprintf("Basic{Username: %q, Password: %s}", p.username, credname.Redacted)
	return text
}

// GoString implements fmt.GoStringer as String does.
func (p Basic) GoString() string {
	text := p.String()
	return text
}

// Format implements fmt.Formatter: every verb prints String.
func (p Basic) Format(state fmt.State, _ rune) { writeText(state, p) }

// LogValue implements slog.LogValuer without the password.
func (p Basic) LogValue() slog.Value {
	group := slog.GroupValue(slog.String("username", p.username), slog.String("password", credname.Redacted))
	return group
}

// MarshalJSON implements json.Marshaler without the password.
func (p Basic) MarshalJSON() ([]byte, error) {
	encoded, err := json.Marshal(struct{ Username, Password string }{p.username, credname.Redacted})
	return encoded, err
}

// String returns the provider without its key.
func (p APIKey) String() string {
	text := fmt.Sprintf("APIKey{Header: %q, Key: %s}", p.headerName(), credname.Redacted)
	return text
}

// GoString implements fmt.GoStringer as String does.
func (p APIKey) GoString() string {
	text := p.String()
	return text
}

// Format implements fmt.Formatter: every verb prints String.
func (p APIKey) Format(state fmt.State, _ rune) { writeText(state, p) }

// LogValue implements slog.LogValuer without the key.
func (p APIKey) LogValue() slog.Value {
	group := slog.GroupValue(slog.String("header", p.headerName()), slog.String("key", credname.Redacted))
	return group
}

// MarshalJSON implements json.Marshaler without the key.
func (p APIKey) MarshalJSON() ([]byte, error) {
	encoded, err := json.Marshal(struct{ Key, Header string }{credname.Redacted, p.headerName()})
	return encoded, err
}

// String returns the provider without its value.
func (p QueryParam) String() string {
	text := fmt.Sprintf("QueryParam{Key: %q, Value: %s}", p.key, credname.Redacted)
	return text
}

// GoString implements fmt.GoStringer as String does.
func (p QueryParam) GoString() string {
	text := p.String()
	return text
}

// Format implements fmt.Formatter: every verb prints String.
func (p QueryParam) Format(state fmt.State, _ rune) { writeText(state, p) }

// LogValue implements slog.LogValuer without the value.
func (p QueryParam) LogValue() slog.Value {
	group := slog.GroupValue(slog.String("key", p.key), slog.String("value", credname.Redacted))
	return group
}

// MarshalJSON implements json.Marshaler without the value.
func (p QueryParam) MarshalJSON() ([]byte, error) {
	encoded, err := json.Marshal(struct{ Key, Value string }{p.key, credname.Redacted})
	return encoded, err
}

// String returns the chain's providers as each prints itself. One of another
// package's types, or a ProviderFunc, is its type's name.
func (p Chain) String() string {
	printed := make([]string, 0, len(p.providers))
	for _, member := range p.members() {
		printed = append(printed, fmt.Sprint(member))
	}
	text := "Chain{Providers: [" + strings.Join(printed, ", ") + "]}"
	return text
}

// GoString implements fmt.GoStringer as String does.
func (p Chain) GoString() string {
	text := p.String()
	return text
}

// Format implements fmt.Formatter: every verb prints String.
func (p Chain) Format(state fmt.State, _ rune) { writeText(state, p) }

// LogValue implements slog.LogValuer, with the providers String prints.
func (p Chain) LogValue() slog.Value {
	group := slog.GroupValue(slog.Any("providers", p.members()))
	return group
}

// MarshalJSON implements json.Marshaler, with the providers String prints.
func (p Chain) MarshalJSON() ([]byte, error) {
	encoded, err := json.Marshal(struct{ Providers []any }{p.members()})
	return encoded, err
}

// members returns the providers that print themselves without their credential,
// and the type name of any other: its fields are not this package's to judge.
func (p Chain) members() []any {
	members := make([]any, 0, len(p.providers))
	for _, provider := range p.providers {
		switch provider.(type) {
		case *Bearer, *Basic, *APIKey, *QueryParam, *Chain:
			members = append(members, provider)
		default:
			members = append(members, fmt.Sprintf("%T", provider))
		}
	}
	return members
}

// String returns the source's type without the token it holds.
func (s *RefreshingTokenSource) String() string {
	return "RefreshingTokenSource{" + credname.Redacted + "}"
}

// GoString implements fmt.GoStringer as String does.
func (s *RefreshingTokenSource) GoString() string {
	text := s.String()
	return text
}

// Format implements fmt.Formatter: every verb prints String.
func (s *RefreshingTokenSource) Format(state fmt.State, _ rune) { writeText(state, s) }

// LogValue implements slog.LogValuer without the token.
func (s *RefreshingTokenSource) LogValue() slog.Value {
	group := slog.GroupValue(slog.String("token", credname.Redacted))
	return group
}

// writeText writes value's String for a Format method, which has no error to
// return: fmt's own state never fails a write.
func writeText(state fmt.State, value fmt.Stringer) {
	_, _ = io.WriteString(state, value.String())
}
