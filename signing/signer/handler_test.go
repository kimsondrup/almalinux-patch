package signer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/kimsondrup/almalinux-patch/signing/internal/policy"
	"github.com/kimsondrup/almalinux-patch/signing/internal/pubkeys"
	"github.com/kimsondrup/almalinux-patch/signing/internal/signapi"
)

// tattleBody fails the test if the handler reads the body.
type tattleBody struct {
	t      *testing.T
	r      io.Reader
	strict bool
	read   bool
}

func (b *tattleBody) Read(p []byte) (int, error) {
	b.read = true
	if b.strict {
		b.t.Error("the request body was read")
	}
	return b.r.Read(p)
}

func claimsFor(workflow, env string) policy.Claims {
	ref := "kimsondrup/almalinux-patch/.github/workflows/" + workflow + "@refs/heads/main"
	return policy.Claims{
		Repository: "kimsondrup/almalinux-patch", RepositoryID: "1482236917", RepositoryOwnerID: "8328984",
		Ref: "refs/heads/main", RefType: "branch", WorkflowRef: ref, JobWorkflowRef: ref,
		Environment: env, EventName: "push", RunnerEnvironment: "github-hosted",
		Workflow: "build", RunID: "47386089885", RunAttempt: "1", CheckRunID: "145226687303",
	}
}

// tokens stands in for go-oidc: each valid token string maps to claims.
var tokens = map[string]policy.Claims{
	"build":   claimsFor("build.yml", ""),
	"publish": claimsFor("build.yml", "publish"),
	"release": claimsFor("function-release.yml", ""),
	"pages":   claimsFor("build.yml", "github-pages"),
	"fork": func() policy.Claims {
		c := claimsFor("build.yml", "")
		c.Ref, c.EventName = "refs/pull/7/merge", "pull_request"
		return c
	}(),
}

type fixture struct {
	srv          *Server
	backendCalls int
	signed       []string
	logs         bytes.Buffer
}

func newFixture(t *testing.T) *fixture {
	f := &fixture{}
	f.srv = &Server{
		Verify: func(_ context.Context, raw string) (policy.Claims, error) {
			c, ok := tokens[raw]
			if !ok {
				return policy.Claims{}, errors.New("oidc: malformed jwt")
			}
			return c, nil
		},
		Policy: policy.Default,
		KeyIDs: map[string]string{"rpm": "id-rpm", "module": "id-module", "function-release": "id-function-release"},
		Backend: func() (SignFunc, error) {
			f.backendCalls++
			return func(_ context.Context, keyID string, digest []byte) ([]byte, error) {
				f.signed = append(f.signed, keyID)
				return append([]byte("sig:"), digest...), nil
			}, nil
		},
		Version: "1.2.3",
		Log:     slog.New(slog.NewJSONHandler(&f.logs, nil)),
	}
	return f
}

var digest = bytes.Repeat([]byte{0xab}, 32)

func body(d []byte) string {
	b, _ := json.Marshal(signapi.Request{Digest: d})
	return string(b)
}

func TestFailFast(t *testing.T) {
	// None of these may read the body or create the Key Manager client.
	// The 401s show that every route answers before the policy is asked;
	// the cases of the header are in ghtoken's TestServe, as ServeHTTP
	// hands it to ghtoken.Serve.
	for _, tt := range []struct {
		name, auth, method, path string
		status                   int
		reason                   string // in the answer's error
	}{
		{"no header", "", "POST", "/sign/module", 401, "OIDC token is required"},
		{"invalid token", "Bearer forged", "POST", "/sign/module", 401, "invalid token"},
		{"invalid token, unknown path", "Bearer forged", "DELETE", "/../../etc", 401, "invalid token"},
		{"invalid token, version", "Bearer forged", "GET", "/", 401, "invalid token"},
		{"pull request", "Bearer fork", "POST", "/sign/module", 403, "ref refs/pull/7/merge (branch) is not refs/heads/main"},
		{"pages deploy job", "Bearer pages", "POST", "/sign/rpm", 403, `in environment "github-pages"`},
		{"pages deploy job, version", "Bearer pages", "GET", "/", 403, `in environment "github-pages"`},
		{"build job asks for rpm key", "Bearer build", "POST", "/sign/rpm", 403, `may sign with key "module", not "rpm"`},
		{"publish job asks for module key", "Bearer publish", "POST", "/sign/module", 403, `may sign with key "rpm", not "module"`},
		{"build job asks for function-release key", "Bearer build", "POST", "/sign/function-release", 403, `may sign with key "module", not "function-release"`},
		{"release job asks for module key", "Bearer release", "POST", "/sign/module", 403, `may sign with key "function-release", not "module"`},
		{"unknown key", "Bearer build", "POST", "/sign/ssh", 403, `may sign with key "module", not "ssh"`},
		{"unknown path", "Bearer build", "POST", "/sign", 404, "unknown path"},
		{"wrong method", "Bearer build", "GET", "/sign/module", 405, "use POST"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			b := &tattleBody{t: t, r: strings.NewReader(body(digest)), strict: true}
			req := httptest.NewRequest(tt.method, "http://signer"+tt.path, b)
			if tt.auth != "" {
				req.Header.Set("Authorization", tt.auth)
			}
			rec := httptest.NewRecorder()
			f.srv.ServeHTTP(rec, req)
			if rec.Code != tt.status {
				t.Errorf("status %d, want %d: %s", rec.Code, tt.status, rec.Body)
			}
			var answer signapi.Error
			if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil || !strings.Contains(answer.Error, tt.reason) {
				t.Errorf("answer %s, want an error naming %q", rec.Body, tt.reason)
			}
			if f.backendCalls != 0 {
				t.Error("the Key Manager backend was created")
			}
		})
	}
}

// TestRejectionLog checks the line a 401 logs: Serve's, with the signer's
// outcome.
func TestRejectionLog(t *testing.T) {
	for _, tt := range []struct {
		name, auth string
		want       map[string]any // the record, without its time
	}{
		{"no header", "", map[string]any{"level": "WARN", "msg": "rejected a request without a bearer token",
			"signer.outcome": "rejected", "http.response.status_code": 401.0}},
		{"invalid token", "Bearer forged", map[string]any{"level": "WARN", "msg": "rejected a request with an invalid token",
			"signer.outcome": "rejected", "error": "oidc: malformed jwt", "http.response.status_code": 401.0}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			req := httptest.NewRequest("POST", "http://signer/sign/module", strings.NewReader(body(digest)))
			if tt.auth != "" {
				req.Header.Set("Authorization", tt.auth)
			}
			f.srv.ServeHTTP(httptest.NewRecorder(), req)
			var got map[string]any
			if err := json.Unmarshal(f.logs.Bytes(), &got); err != nil {
				t.Fatalf("log %q: %v", f.logs.String(), err)
			}
			delete(got, "time")
			if !maps.EqualFunc(got, tt.want, func(a, b any) bool { return a == b }) {
				t.Errorf("logged %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSign(t *testing.T) {
	for _, tt := range []struct{ token, key, keyID string }{
		{"build", "module", "id-module"},
		{"publish", "rpm", "id-rpm"},
		{"release", "function-release", "id-function-release"},
	} {
		f := newFixture(t)
		req := httptest.NewRequest("POST", "http://signer/sign/"+tt.key, strings.NewReader(body(digest)))
		req.Header.Set("Authorization", "Bearer "+tt.token)
		rec := httptest.NewRecorder()
		f.srv.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("%s: status %d: %s", tt.key, rec.Code, rec.Body)
		}
		var resp signapi.Response
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Key != tt.key || !bytes.Equal(resp.Signature, append([]byte("sig:"), digest...)) {
			t.Fatalf("%s: response %+v", tt.key, resp)
		}
		if len(f.signed) != 1 || f.signed[0] != tt.keyID {
			t.Fatalf("%s: signed with %v", tt.key, f.signed)
		}
		if !strings.Contains(f.logs.String(), `"signer.outcome":"signed"`) || !strings.Contains(f.logs.String(), `"signer.digest":"abab`) {
			t.Fatalf("%s: log %s", tt.key, f.logs.String())
		}
	}
}

func TestVersion(t *testing.T) {
	f := newFixture(t)
	req := httptest.NewRequest("GET", "http://signer/", nil)
	req.Header.Set("Authorization", "Bearer build")
	rec := httptest.NewRecorder()
	f.srv.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"version":"1.2.3"`) || !strings.Contains(rec.Body.String(), `"go":"`+runtime.Version()+`"`) {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
}

func TestBadBodies(t *testing.T) {
	jsonOf := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for name, tt := range map[string]struct{ body, reason string }{
		"short digest":  {body(digest[:20]), "digest is 20 bytes"},
		"long digest":   {body(append(digest, 0)), "digest is 33 bytes"},
		"no digest":     {`{}`, "digest is 0 bytes"},
		"not base64":    {`{"digest":"%%%"}`, "illegal base64"},
		"unknown field": {jsonOf(map[string]any{"digest": digest, "key": "rpm"}), `unknown field "key"`},
		"trailing data": {body(digest) + `{}`, "trailing data"},
		"too large":     {jsonOf(map[string]string{"digest": strings.Repeat("A", maxBodyBytes)}), "request body too large"},
		"not json":      {`digest=abc`, "invalid character"},
		"empty":         {``, "request body: EOF"},
	} {
		f := newFixture(t)
		req := httptest.NewRequest("POST", "http://signer/sign/module", strings.NewReader(tt.body))
		req.Header.Set("Authorization", "Bearer build")
		rec := httptest.NewRecorder()
		f.srv.ServeHTTP(rec, req)
		var answer signapi.Error
		if rec.Code != 400 || json.Unmarshal(rec.Body.Bytes(), &answer) != nil || !strings.Contains(answer.Error, tt.reason) {
			t.Errorf("%s: %d %s, want 400 and an error naming %q", name, rec.Code, rec.Body, tt.reason)
		}
		if f.backendCalls != 0 {
			t.Errorf("%s: backend created", name)
		}
	}
}

func TestBackendFailure(t *testing.T) {
	f := newFixture(t)
	f.srv.Backend = func() (SignFunc, error) {
		return func(context.Context, string, []byte) ([]byte, error) { return nil, errors.New("kms down") }, nil
	}
	req := httptest.NewRequest("POST", "http://signer/sign/module", strings.NewReader(body(digest)))
	req.Header.Set("Authorization", "Bearer build")
	rec := httptest.NewRecorder()
	f.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), "kms down") {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}

	f = newFixture(t)
	f.srv.KeyIDs["module"] = ""
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("POST", "http://signer/sign/module", strings.NewReader(body(digest)))
	req.Header.Set("Authorization", "Bearer build")
	f.srv.ServeHTTP(rec, req)
	if rec.Code != 500 || len(f.signed) != 0 {
		t.Fatalf("status %d, signed %v", rec.Code, f.signed)
	}
}

// TestKeyIDs checks that the signer reads a Key Manager ID for every key
// setup writes one for (pubkeys.Names), from the variable it writes it to,
// and that the names are those deployed functions have once setup has run.
func TestKeyIDs(t *testing.T) {
	want := map[string]string{}
	for _, k := range pubkeys.Names {
		t.Setenv(KeyIDVar(k), "id-"+k)
		want[k] = "id-" + k
	}
	if got := keyIDs(policy.Default); !maps.Equal(got, want) {
		t.Errorf("keyIDs = %v, want %v", got, want)
	}
	if got := KeyIDVar("rpm") + " " + KeyIDVar("module") + " " + KeyIDVar("function-release"); got != "KEY_ID_RPM KEY_ID_MODULE KEY_ID_FUNCTION_RELEASE" {
		t.Errorf("variables %s", got)
	}
}
