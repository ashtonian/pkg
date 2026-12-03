package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/patch"
)

// Authentication here is the least a tenant-scoped API needs, an example
// rather than a product: a bearer token the server signs itself with
// HMAC-SHA256, naming its holder, the holder's tenant and role, and when it
// expires. A service verifies its identity provider's credentials instead
// (OIDC tokens, mTLS, API keys); what the handlers take from either is the
// principal: the tenant every request's scope holds it to, and the role its
// patch policy reads.

const (
	// tokenVersion prefixes every token, so a later format is told apart.
	tokenVersion = "v1"
	// maxTokenLen bounds a credential before any of it is decoded.
	maxTokenLen = 1024
	// minSigningKeyBytes is HMAC-SHA256's output length: a shorter key
	// weakens the MAC.
	minSigningKeyBytes = 32
	// maxNameLen bounds the tenant and user a token names, which every log
	// entry of its requests repeats.
	maxNameLen = 64
)

// role is what a principal may write.
type role string

const (
	// roleEditor writes every patchable member of a product.
	roleEditor role = "editor"
	// rolePricing writes a product's price alone.
	rolePricing role = "pricing"
)

func roles() []role {
	all := []role{roleEditor, rolePricing}
	return all
}

// principal is who a request is authenticated as.
type principal struct {
	Tenant string `json:"tenant"`
	User   string `json:"sub"`
	Role   role   `json:"role"`
}

// claims are what a token signs: its principal and when it expires.
type claims struct {
	principal
	// Expires is the Unix time, in seconds, the token is valid until.
	Expires int64 `json:"exp"`
}

// check refuses a principal no token may name: a tenant or user that is
// not 1 to maxNameLen lowercase letters, digits, '-' or '_', or an unknown
// role.
func (p principal) check() error {
	for _, name := range []struct{ field, value string }{{"tenant", p.Tenant}, {"user", p.User}} {
		invalid := name.value == "" || len(name.value) > maxNameLen || strings.IndexFunc(name.value, notNameRune) >= 0
		if invalid {
			err := fmt.Errorf("%s %q: 1 to %d of a-z, 0-9, '-' and '_'", name.field, name.value, maxNameLen)
			return err
		}
	}
	allowed := roles()
	if !slices.Contains(allowed, p.Role) {
		err := fmt.Errorf("role %q: one of %v", p.Role, allowed)
		return err
	}
	return nil
}

func notNameRune(r rune) bool {
	outside := (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '_'
	return outside
}

// The reasons a request is not authenticated, each answered 401.
var (
	errNoCredential      = errors.New("no bearer token")
	errInvalidCredential = errors.New("invalid bearer token")
	errExpiredCredential = errors.New("expired bearer token")
	// errNoSigningKey is a server without auth.signing_key: it verifies no
	// token.
	errNoSigningKey = errors.New("auth.signing_key is unset")
)

// tokens signs and verifies bearer tokens: tokenVersion, the claims as
// base64url JSON and the HMAC-SHA256 of both, joined by dots.
type tokens struct {
	key []byte
	now func() time.Time
}

// newTokens signs with keyHex, the auth.signing_key setting: hex, at least
// minSigningKeyBytes once decoded. An empty key signs and verifies nothing,
// so every authenticated route refuses every request. now is the clock
// expiry is judged by.
func newTokens(keyHex string, now func() time.Time) (*tokens, error) {
	key, err := hex.DecodeString(keyHex)
	if err != nil {
		err = fmt.Errorf("auth.signing_key: decoding hex: %w", err)
		return nil, err
	}
	if len(key) > 0 && len(key) < minSigningKeyBytes {
		err = fmt.Errorf("auth.signing_key: %d bytes, at least %d", len(key), minSigningKeyBytes)
		return nil, err
	}
	t := &tokens{key: key, now: now}
	return t, nil
}

// mint is a token naming p, valid for ttl from now.
func (t *tokens) mint(p principal, ttl time.Duration) (string, error) {
	if len(t.key) == 0 {
		return "", errNoSigningKey
	}
	if ttl <= 0 {
		err := fmt.Errorf("minting token: ttl %s is not positive", ttl)
		return "", err
	}
	err := p.check()
	if err != nil {
		err = fmt.Errorf("minting token: %w", err)
		return "", err
	}
	encoded, err := json.Marshal(claims{principal: p, Expires: t.now().Add(ttl).Unix()})
	if err != nil {
		err = fmt.Errorf("encoding claims: %w", err)
		return "", err
	}
	signed := tokenVersion + "." + base64.RawURLEncoding.EncodeToString(encoded)
	token := signed + "." + base64.RawURLEncoding.EncodeToString(t.mac(signed))
	return token, nil
}

// verify is the principal token names: one this server signed, whose
// claims it reads whole, that has not expired.
func (t *tokens) verify(token string) (principal, error) {
	if token == "" {
		return principal{}, errNoCredential
	}
	if len(t.key) == 0 {
		return principal{}, errNoSigningKey
	}
	if len(token) > maxTokenLen {
		err := fmt.Errorf("%w: longer than %d bytes", errInvalidCredential, maxTokenLen)
		return principal{}, err
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] != tokenVersion {
		err := fmt.Errorf("%w: not %s.<claims>.<mac>", errInvalidCredential, tokenVersion)
		return principal{}, err
	}
	mac, err := base64.RawURLEncoding.DecodeString(parts[2])
	forged := err != nil || !hmac.Equal(mac, t.mac(parts[0]+"."+parts[1]))
	if forged {
		err = fmt.Errorf("%w: signature", errInvalidCredential)
		return principal{}, err
	}
	// Signed by this server, the claims are still read strictly: a token
	// another version minted, with a claim this one does not know, fails
	// rather than being half read.
	encoded, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		err = fmt.Errorf("%w: claims: %w", errInvalidCredential, err)
		return principal{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(encoded))
	dec.DisallowUnknownFields()
	var c claims
	err = dec.Decode(&c)
	if err == nil {
		err = c.check()
	}
	if err != nil {
		err = fmt.Errorf("%w: claims: %w", errInvalidCredential, err)
		return principal{}, err
	}
	now := t.now()
	expires := time.Unix(c.Expires, 0)
	if !now.Before(expires) {
		return principal{}, errExpiredCredential
	}
	return c.principal, nil
}

func (t *tokens) mac(signed string) []byte {
	h := hmac.New(sha256.New, t.key)
	h.Write([]byte(signed))
	mac := h.Sum(nil)
	return mac
}

// bearerToken is the token of an Authorization header's Bearer
// credential, its scheme matched in any case (RFC 9110 §11.1); empty when
// the request carries none.
func bearerToken(header string) string {
	scheme, token, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	trimmed := strings.TrimSpace(token)
	return trimmed
}

// writePolicies are what each role may write of a product: an editor
// every patchable path, pricing /price alone. A patch writing a path its
// role may not is E2084, before it reaches the database.
func writePolicies(products *quarry.Resource[Product]) (map[role]*patch.PatchPolicyConstraints, error) {
	var paths []string
	for key := range products.PatchSchema().Paths() {
		paths = append(paths, key)
	}
	pricing, err := patch.PatchPolicyFromWritableFields(paths, map[string]bool{"/price": true})
	if err != nil {
		err = fmt.Errorf("pricing write policy: %w", err)
		return nil, err
	}
	policies := map[role]*patch.PatchPolicyConstraints{roleEditor: nil, rolePricing: pricing}
	return policies, nil
}

// principalKey carries the principal authenticate verified on a request's
// context.
type principalKey struct{}

func withPrincipal(ctx context.Context, p principal) context.Context {
	with := context.WithValue(ctx, principalKey{}, p)
	return with
}

// principalOf is the principal authenticate verified for the request ctx
// belongs to, and whether it verified one.
func principalOf(ctx context.Context) (principal, bool) {
	p, ok := ctx.Value(principalKey{}).(principal)
	return p, ok
}
