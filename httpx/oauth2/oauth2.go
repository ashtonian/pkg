// Package oauth2 adapts golang.org/x/oauth2 grants to httpx token authentication.
//
// Each constructor takes the *http.Client that carries the source's token
// endpoint requests. The source installs it as the [xoauth2.HTTPClient]
// context value for every grant, so the request that happens to start a
// refresh never chooses the client, and x/oauth2 never falls back to
// [http.DefaultClient]. Give it a bounded client of its own; a client that
// authenticates with the source it serves would recurse.
//
// Sign-in flows, consent and credential storage remain in x/oauth2 and the
// application.
package oauth2

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/auth"
	xoauth2 "golang.org/x/oauth2"
)

// Source refreshes cfg's grant even when a 401 rejects a token before expiry.
// It owns copies of cfg and tok. grantClient carries every token endpoint
// request. onRotate runs before returning a new token; persistence failure is
// returned, and the rotated token remains in memory.
func Source(grantClient *http.Client, cfg *xoauth2.Config, tok *xoauth2.Token, onRotate func(context.Context, *xoauth2.Token) error, opts ...auth.TokenOption) (*auth.RefreshingTokenSource, error) {
	if grantClient == nil {
		err := fmt.Errorf("%w: oauth2 source requires a token endpoint client", httpx.ErrInvalidConfig)
		return nil, err
	}
	if cfg == nil || tok == nil || tok.RefreshToken == "" || !bearer(tok) {
		err := fmt.Errorf("%w: oauth2 source requires config and bearer refresh token", httpx.ErrInvalidConfig)
		return nil, err
	}
	// Config contains an internal synchronization cache and must not be copied
	// after use; copy public configuration into a fresh value instead.
	config := &xoauth2.Config{ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret, Endpoint: cfg.Endpoint, RedirectURL: cfg.RedirectURL, Scopes: slices.Clone(cfg.Scopes)}
	current := *tok
	source, err := auth.NewTokenSource(current.AccessToken, current.Expiry, func(ctx context.Context) (string, time.Time, error) {
		grantCtx := context.WithValue(ctx, xoauth2.HTTPClient, grantClient)
		// An access-token-free seed forces the grant, bypassing x/oauth2's
		// still-valid cached access token on a 401.
		grant := config.TokenSource(grantCtx, &xoauth2.Token{RefreshToken: current.RefreshToken})
		next, err := grant.Token()
		if err != nil {
			return "", time.Time{}, err
		}
		if !bearer(next) {
			err = fmt.Errorf("%w: oauth2 token type is not bearer", auth.ErrRefresh)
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
// refresh token such as client credentials. grantClient carries every token
// endpoint request: newSource receives a context that names it. newSource must
// return a fresh source bound to that context, not a cached source retaining
// an earlier one.
func Reacquire(grantClient *http.Client, newSource func(context.Context) xoauth2.TokenSource, opts ...auth.TokenOption) (*auth.RefreshingTokenSource, error) {
	if grantClient == nil {
		err := fmt.Errorf("%w: oauth2 grant requires a token endpoint client", httpx.ErrInvalidConfig)
		return nil, err
	}
	if newSource == nil {
		err := fmt.Errorf("%w: oauth2 grant factory is nil", httpx.ErrInvalidConfig)
		return nil, err
	}
	reacquire, err := auth.NewTokenSource("", time.Time{}, func(ctx context.Context) (string, time.Time, error) {
		grantCtx := context.WithValue(ctx, xoauth2.HTTPClient, grantClient)
		source := newSource(grantCtx)
		if source == nil {
			err := fmt.Errorf("%w: oauth2 grant factory returned nil", auth.ErrRefresh)
			return "", time.Time{}, err
		}
		token, err := source.Token()
		if err != nil {
			return "", time.Time{}, err
		}
		if token == nil || !bearer(token) {
			err = fmt.Errorf("%w: oauth2 grant returned no bearer token", auth.ErrRefresh)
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
