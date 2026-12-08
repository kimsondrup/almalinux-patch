package ghtoken

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/kimsondrup/almalinux-patch/signing/internal/jsonreply"
	"github.com/kimsondrup/almalinux-patch/signing/internal/policy"
)

// maxTokenBytes bounds the token Serve hands to verify.
const maxTokenBytes = 16 << 10

// VerifyFunc checks a token and returns its claims: Verifier.Verify, or a
// stand-in in tests.
type VerifyFunc func(ctx context.Context, token string) (policy.Claims, error)

// Serve is the front door of a function that GitHub Actions jobs call: it
// calls next with the claims of the request's bearer token once verify
// accepts it. A request without a bearer token of at most 16 KiB, or whose
// token verify refuses, gets 401 with {"error": reason}, and log gets a
// line saying so. Serve reads the Authorization header and nothing else, so the
// path and body of a request it refuses are never looked at.
func Serve(w http.ResponseWriter, r *http.Request, verify VerifyFunc, log *slog.Logger,
	next func(http.ResponseWriter, *http.Request, policy.Claims)) {
	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || raw == "" || len(raw) > maxTokenBytes {
		log.Warn("rejected a request without a bearer token", "http.response.status_code", http.StatusUnauthorized)
		jsonreply.Write(w, http.StatusUnauthorized, map[string]string{"error": "a GitHub Actions OIDC token is required"})
		return
	}
	claims, err := verify(r.Context(), raw)
	if err != nil {
		log.Warn("rejected a request with an invalid token", "error", err, "http.response.status_code", http.StatusUnauthorized)
		jsonreply.Write(w, http.StatusUnauthorized, map[string]string{"error": "invalid token: " + err.Error()})
		return
	}
	next(w, r, claims)
}
