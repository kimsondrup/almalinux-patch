// Package ghtoken checks GitHub Actions OIDC tokens with go-oidc (Verifier)
// and is the front door of the functions that take them (Serve).
package ghtoken

import (
	"context"
	"fmt"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"

	"github.com/kimsondrup/almalinux-patch/signing/internal/policy"
)

const (
	// Issuer is the issuer of GitHub Actions OIDC tokens.
	Issuer = "https://token.actions.githubusercontent.com"
	// JWKSURL holds GitHub's token signing keys.
	JWKSURL = Issuer + "/.well-known/jwks"
	// Audience is the audience signing jobs ask for, so tokens meant for
	// other services (cloud providers, PyPI, ...) are not accepted.
	Audience = "kmod-cachefiles-signer"
	// TelemetryAudience is the audience for the telemetry function, so a
	// token a job sends with its telemetry cannot be used to sign.
	TelemetryAudience = "kmod-cachefiles-telemetry"
)

// Verifier checks the signature, issuer, audience and lifetime of a token.
type Verifier struct {
	v *oidc.IDTokenVerifier
}

// NewVerifier returns a Verifier for tokens with the given audience. A nil
// keySet means GitHub's keys, fetched from JWKSURL (see newKeySet); tests
// pass an oidc.StaticKeySet.
//
// go-oidc checks, in this order: the token is compact JWS with exactly one
// RS256 signature; the signature verifies with one of the keys; and only
// then the issuer, audience, expiry and not-before claims. Nothing in the
// token chooses a URL: no discovery is done, and the jku/x5u headers and
// distributed claims are not followed.
func NewVerifier(audience string, keySet oidc.KeySet, now func() time.Time) *Verifier {
	if keySet == nil {
		keySet = newKeySet(JWKSURL, time.Now)
	}
	return &Verifier{v: oidc.NewVerifier(Issuer, keySet, &oidc.Config{
		ClientID:             audience,
		SupportedSigningAlgs: []string{oidc.RS256},
		Now:                  now,
	})}
}

// Verify checks raw and returns its claims.
func (v *Verifier) Verify(ctx context.Context, raw string) (policy.Claims, error) {
	var c policy.Claims
	tok, err := v.v.Verify(ctx, raw)
	if err != nil {
		return c, err
	}
	if err := tok.Claims(&c); err != nil {
		return c, fmt.Errorf("reading token claims: %w", err)
	}
	return c, nil
}
