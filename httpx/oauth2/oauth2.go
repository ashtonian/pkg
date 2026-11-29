// Package oauth2 adapts golang.org/x/oauth2 grants to httpx token authentication.
// Sign-in flows remain in x/oauth2 and the application.
package oauth2

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ashtonian/pkg/httpx"
	xoauth2 "golang.org/x/oauth2"
)

// Source refreshes cfg's grant even when a 401 rejects a token before expiry.
// It owns copies of cfg and tok. onRotate runs before returning a new token;
// persistence failure is returned, and the rotated token remains in memory.
// Set xoauth2.HTTPClient on request contexts to supply the token endpoint's
// httpx client. It must not use this token source, which would recurse.
func Source(cfg *xoauth2.Config, tok *xoauth2.Token, onRotate func(context.Context, *xoauth2.Token) error, opts ...httpx.TokenOption) (*httpx.RefreshingTokenSource, error) {
	if cfg == nil || tok == nil || tok.RefreshToken == "" || !bearer(tok) {
		err := fmt.Errorf("%w: oauth2 source requires config and bearer refresh token", httpx.ErrInvalidConfig)
		return nil, err
	}
	// Config contains an internal synchronization cache and must not be copied
	// after use; copy public configuration into a fresh value instead.
	config := &xoauth2.Config{ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret, Endpoint: cfg.Endpoint, RedirectURL: cfg.RedirectURL, Scopes: slices.Clone(cfg.Scopes)}
	current := *tok
	source, err := httpx.NewTokenSource(current.AccessToken, current.Expiry, func(ctx context.Context) (string, time.Time, error) {
		// An access-token-free seed forces the grant, bypassing x/oauth2's
		// still-valid cached access token on a 401.
		next, err := config.TokenSource(ctx, &xoauth2.Token{RefreshToken: current.RefreshToken}).Token()
		if err != nil {
			return "", time.Time{}, err
		}
		if !bearer(next) {
			err = fmt.Errorf("%w: oauth2 token type is not bearer", httpx.ErrAuthRefresh)
			return "", time.Time{}, err
		}
		current = *next
		if onRotate != nil {
			snapshot := current
			err = onRotate(ctx, &snapshot)
			if err != nil {
				return current.AccessToken, current.Expiry, err
			}
		}
		return current.AccessToken, current.Expiry, nil
	}, opts...)
	return source, err
}

// Reacquire obtains a fresh grant on expiry or rejection, for grants without a
// refresh token such as client credentials. newSource must return a fresh source
// bound to ctx, not a cached source retaining an earlier context.
func Reacquire(newSource func(context.Context) xoauth2.TokenSource, opts ...httpx.TokenOption) (*httpx.RefreshingTokenSource, error) {
	if newSource == nil {
		err := fmt.Errorf("%w: oauth2 grant factory is nil", httpx.ErrInvalidConfig)
		return nil, err
	}
	reacquire, err := httpx.NewTokenSource("", time.Time{}, func(ctx context.Context) (string, time.Time, error) {
		source := newSource(ctx)
		if source == nil {
			err := fmt.Errorf("%w: oauth2 grant factory returned nil", httpx.ErrAuthRefresh)
			return "", time.Time{}, err
		}
		token, err := source.Token()
		if err != nil {
			return "", time.Time{}, err
		}
		if token == nil || !bearer(token) {
			err = fmt.Errorf("%w: oauth2 grant returned no bearer token", httpx.ErrAuthRefresh)
			return "", time.Time{}, err
		}
		return token.AccessToken, token.Expiry, nil
	}, opts...)
	return reacquire, err
}

func bearer(token *xoauth2.Token) bool {
	ok := token.TokenType == "" || strings.EqualFold(token.TokenType, "Bearer")
	return ok
}
