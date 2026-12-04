package signerclient

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kimsondrup/almalinux-patch/signing/internal/policy"
	"github.com/kimsondrup/almalinux-patch/signing/signer"
)

// TestWithTheSigner takes the client to the signer's own handler, so the
// two agree on the wire format: the request, a signature, and a refusal's
// reason.
func TestWithTheSigner(t *testing.T) {
	ref := "kimsondrup/almalinux-patch/.github/workflows/build.yml@refs/heads/main"
	build := policy.Claims{
		Repository: "kimsondrup/almalinux-patch", RepositoryID: "1482236917", RepositoryOwnerID: "8328984",
		Ref: "refs/heads/main", RefType: "branch", WorkflowRef: ref, JobWorkflowRef: ref,
		EventName: "push", RunnerEnvironment: "github-hosted",
	}
	var signed []string
	srv := httptest.NewServer(&signer.Server{
		Verify: func(_ context.Context, raw string) (policy.Claims, error) {
			if raw != "build-token" {
				return policy.Claims{}, errors.New("unknown token")
			}
			return build, nil
		},
		Policy: policy.Default,
		KeyIDs: map[string]string{"module": "id-module"},
		Backend: func() (signer.SignFunc, error) {
			return func(_ context.Context, keyID string, digest []byte) ([]byte, error) {
				signed = append(signed, keyID)
				return append([]byte("sig:"), digest...), nil
			}, nil
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	defer srv.Close()
	c := New(srv.URL)
	c.Token = func(context.Context, string) (string, error) { return "build-token", nil }
	digest := bytes.Repeat([]byte{0xab}, 32)

	sig, err := c.SignFunc("module")(context.Background(), digest)
	if err != nil {
		t.Fatal(err)
	}
	if want := append([]byte("sig:"), digest...); !bytes.Equal(sig, want) || strings.Join(signed, ",") != "id-module" {
		t.Errorf("signature %q with keys %q, want %q with id-module", sig, signed, want)
	}

	// 4xx answers are final, so this makes one request.
	_, err = c.SignFunc("rpm")(context.Background(), digest)
	if want := `signer: 403 Forbidden: not allowed: this job may sign with key "module", not "rpm"`; err == nil || err.Error() != want {
		t.Errorf("error %v, want %s", err, want)
	}
}

func TestToken(t *testing.T) {
	var asked []string // "authorization audience" of each request
	runtime := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.Header.Get("Authorization")+" "+r.URL.Query().Get("audience"))
		if r.URL.Query().Get("audience") == "empty" {
			io.WriteString(w, `{"value":""}`)
			return
		}
		io.WriteString(w, `{"value":"the-oidc-token"}`)
	}))
	defer runtime.Close()

	for _, tt := range []struct {
		name, url, audience, token, err string
	}{
		{"token", runtime.URL + "/?api-version=2.0", "kmod-cachefiles-signer", "the-oidc-token", ""},
		{"no id-token permission", "", "kmod-cachefiles-signer", "", "the job needs 'permissions: id-token: write'"},
		{"empty answer", runtime.URL + "/?api-version=2.0", "empty", "", "the runtime answered without a token"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			asked = nil
			t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", tt.url)
			t.Setenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "runtime-token")
			token, err := Token(context.Background(), tt.audience)
			if token != tt.token || (err == nil) != (tt.err == "") || (err != nil && !strings.Contains(err.Error(), tt.err)) {
				t.Errorf("got %q, %v; want %q and an error naming %q", token, err, tt.token, tt.err)
			}
			if want := "Bearer runtime-token " + tt.audience; tt.url != "" && strings.Join(asked, ";") != want {
				t.Errorf("asked %q, want %q", asked, want)
			}
		})
	}
}
