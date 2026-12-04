package otlpproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/kimsondrup/almalinux-patch/signing/internal/policy"
)

const owner = "8328984"

var tokens = map[string]policy.Claims{
	"ours": {Repository: "kimsondrup/almalinux-patch", RepositoryOwnerID: owner, RunID: "42",
		WorkflowRef: "kimsondrup/almalinux-patch/.github/workflows/build.yml@refs/pull/3/merge"},
	"other-repo": {Repository: "kimsondrup/dotfiles", RepositoryOwnerID: owner},
	"stranger":   {Repository: "someone/almalinux-patch", RepositoryOwnerID: "2"},
}

func verify(_ context.Context, raw string) (policy.Claims, error) {
	c, ok := tokens[raw]
	if !ok {
		return policy.Claims{}, errors.New("oidc: malformed jwt")
	}
	return c, nil
}

// upstream stands in for Sentry and records what reaches it.
type upstream struct {
	srv    *httptest.Server
	mu     sync.Mutex
	got    []*http.Request
	bodies [][]byte
	status int
}

func newUpstream(t *testing.T) *upstream {
	u := &upstream{status: http.StatusOK}
	u.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.got = append(u.got, r)
		u.bodies = append(u.bodies, b)
		u.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", "session=1")
		w.Header().Set("X-Sentry-Rate-Limits", "60::organization")
		w.WriteHeader(u.status)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(u.srv.Close)
	return u
}

type fixture struct {
	srv      *Server
	up       *upstream
	local    bytes.Buffer
	exported bytes.Buffer
	flushes  int
}

func newFixture(t *testing.T, endpoint string) *fixture {
	f := &fixture{up: newUpstream(t)}
	if endpoint == "default" {
		endpoint = f.up.srv.URL + "/api/7/integration/otlp"
	}
	srv, err := NewServer(Config{
		Verify: verify, OwnerID: owner,
		Endpoint:  endpoint,
		Headers:   "x-sentry-auth=sentry%20sentry_key=abc123",
		Transport: f.up.srv.Client().Transport,
		Log:       slog.New(slog.NewJSONHandler(&f.local, nil)),
		Export:    slog.New(slog.NewJSONHandler(&f.exported, nil)),
		Flush:     func(context.Context) { f.flushes++ },
	})
	if err != nil {
		t.Fatal(err)
	}
	f.srv = srv
	return f
}

// tattleBody fails the test if the handler reads the body.
type tattleBody struct {
	t      *testing.T
	r      io.Reader
	strict bool
}

func (b *tattleBody) Read(p []byte) (int, error) {
	if b.strict {
		b.t.Error("the request body was read")
	}
	return b.r.Read(p)
}

func TestFailFast(t *testing.T) {
	for _, tt := range []struct {
		name, endpoint, auth, method, path, contentType, encoding string
		body                                                      string
		status                                                    int
		exported                                                  bool
		reason                                                    string // in the answer's error
	}{
		{"off", "", "Bearer ours", "POST", "/v1/traces", "application/x-protobuf", "", "x", 503, false, "telemetry is off"},
		{"no token", "default", "", "POST", "/v1/traces", "application/x-protobuf", "", "x", 401, false, "OIDC token is required"},
		{"not bearer", "default", "Basic dXNlcjpwYXNz", "POST", "/v1/traces", "application/x-protobuf", "", "x", 401, false, "OIDC token is required"},
		{"huge token", "default", "Bearer " + strings.Repeat("a", maxTokenBytes+1), "POST", "/v1/traces", "application/x-protobuf", "", "x", 401, false, "OIDC token is required"},
		{"forged token", "default", "Bearer forged", "POST", "/v1/traces", "application/x-protobuf", "", "x", 401, false, "invalid token"},
		{"forged token, other path", "default", "Bearer forged", "GET", "/../../etc/passwd", "", "", "x", 401, false, "invalid token"},
		{"someone else's job", "default", "Bearer stranger", "POST", "/v1/traces", "application/x-protobuf", "", "x", 403, false, "only taken from jobs of this repository's owner"},
		{"metrics", "default", "Bearer ours", "POST", "/v1/metrics", "application/x-protobuf", "", "x", 404, true, "unknown path"},
		{"path escape", "default", "Bearer ours", "POST", "/v1/traces/../../../api/1/store/", "application/json", "", "x", 404, true, "unknown path"},
		{"absolute URL path", "default", "Bearer ours", "POST", "//evil.example/v1/traces", "application/json", "", "x", 404, true, "unknown path"},
		{"GET", "default", "Bearer ours", "GET", "/v1/logs", "application/x-protobuf", "", "x", 405, true, "use POST"},
		{"text", "default", "Bearer ours", "POST", "/v1/logs", "text/plain", "", "x", 415, true, "Content-Type must be"},
		{"no content type", "default", "Bearer ours", "POST", "/v1/logs", "", "", "x", 415, true, "Content-Type must be"},
		{"brotli", "default", "Bearer ours", "POST", "/v1/logs", "application/json", "br", "x", 415, true, "Content-Encoding must be gzip or none"},
		{"too large", "default", "Bearer ours", "POST", "/v1/logs", "application/json", "", strings.Repeat("a", MaxBodyBytes+1), 413, true, "body larger than"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t, tt.endpoint)
			b := &tattleBody{t: t, r: strings.NewReader(tt.body), strict: tt.status != 413}
			req := httptest.NewRequest(tt.method, "http://telemetry/", b)
			req.URL.Path = tt.path
			if tt.auth != "" {
				req.Header.Set("Authorization", tt.auth)
			}
			if tt.contentType != "" {
				req.Header.Set("Content-Type", tt.contentType)
			}
			if tt.encoding != "" {
				req.Header.Set("Content-Encoding", tt.encoding)
			}
			rec := httptest.NewRecorder()
			f.srv.ServeHTTP(rec, req)
			if rec.Code != tt.status {
				t.Errorf("status %d, want %d: %s", rec.Code, tt.status, rec.Body)
			}
			var answer struct{ Error string }
			if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil || !strings.Contains(answer.Error, tt.reason) {
				t.Errorf("answer %s, want an error naming %q", rec.Body, tt.reason)
			}
			if len(f.up.got) != 0 {
				t.Error("the request reached the endpoint")
			}
			if got := f.exported.Len() > 0; got != tt.exported {
				t.Errorf("exported %q", f.exported.String())
			}
			if tt.exported && f.flushes == 0 {
				t.Error("not flushed")
			}
		})
	}
}

func TestForward(t *testing.T) {
	f := newFixture(t, "default")
	payload := []byte("\x0a\x02protobuf")
	req := httptest.NewRequest("POST", "http://telemetry/v1/traces?endpoint=https://evil.example", bytes.NewReader(payload))
	req.Host = "evil.example"
	req.Header.Set("Authorization", "Bearer other-repo")
	req.Header.Set("Content-Type", "application/x-protobuf")
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set("Cookie", "a=b")
	req.Header.Set("X-Forwarded-For", "10.0.0.1")
	req.Header.Set("X-Sentry-Auth", "sentry sentry_key=attacker")
	req.Header.Set("Connection", "X-Custom")
	req.Header.Set("X-Custom", "1")
	rec := httptest.NewRecorder()
	f.srv.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if len(f.up.got) != 1 {
		t.Fatalf("%d requests upstream", len(f.up.got))
	}
	got := f.up.got[0]
	if got.URL.Path != "/api/7/integration/otlp/v1/traces" || got.URL.RawQuery != "" {
		t.Errorf("upstream URL %s", got.URL)
	}
	if got.Host != strings.TrimPrefix(f.up.srv.URL, "https://") {
		t.Errorf("upstream Host %q", got.Host)
	}
	if !bytes.Equal(f.up.bodies[0], payload) {
		t.Errorf("body %q", f.up.bodies[0])
	}
	var names []string
	for k := range got.Header {
		names = append(names, k)
	}
	slices.Sort(names)
	want := []string{"Accept-Encoding", "Content-Encoding", "Content-Length", "Content-Type", "User-Agent", "X-Sentry-Auth"}
	if !slices.Equal(names, want) {
		t.Errorf("upstream headers %v, want %v", names, want)
	}
	if v := got.Header.Values("X-Sentry-Auth"); len(v) != 1 || v[0] != "sentry sentry_key=abc123" {
		t.Errorf("X-Sentry-Auth %q", v)
	}
	if got.Header.Get("Content-Encoding") != "gzip" || got.Header.Get("User-Agent") != userAgent {
		t.Errorf("headers %v", got.Header)
	}
	if rec.Header().Get("Set-Cookie") != "" || rec.Header().Get("X-Sentry-Rate-Limits") != "" || rec.Header().Get("Content-Type") != "application/json" {
		t.Errorf("response headers %v", rec.Header())
	}
	if f.flushes != 0 {
		t.Errorf("%d flushes", f.flushes)
	}
	if f.exported.Len() != 0 || !strings.Contains(f.local.String(), `"msg":"forwarding telemetry from  in kimsondrup/dotfiles"`) || !strings.Contains(f.local.String(), "kimsondrup/dotfiles") {
		t.Errorf("logs: local %s exported %s", f.local.String(), f.exported.String())
	}
}

func TestUpstreamRefuses(t *testing.T) {
	f := newFixture(t, "default")
	f.up.status = http.StatusTooManyRequests
	req := httptest.NewRequest("POST", "http://telemetry/v1/logs", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer ours")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d", rec.Code)
	}
	if !strings.Contains(f.exported.String(), "the OTLP endpoint refused telemetry from build.yml in kimsondrup/almalinux-patch") || !strings.Contains(f.exported.String(), `"github.run_id":42`) {
		t.Errorf("exported %s", f.exported.String())
	}
	if f.flushes != 1 {
		t.Errorf("%d flushes", f.flushes)
	}
}

func TestUpstreamDown(t *testing.T) {
	f := newFixture(t, "default")
	f.up.srv.Close()
	req := httptest.NewRequest("POST", "http://telemetry/v1/logs", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer ours")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status %d", rec.Code)
	}
	logged := f.exported.String()
	host := strings.TrimPrefix(f.up.srv.URL, "http://") // what the connection error names
	if !strings.Contains(logged, "the OTLP endpoint did not take telemetry from build.yml") || !strings.Contains(logged, "<endpoint>") ||
		strings.Contains(logged, host) || strings.Contains(rec.Body.String(), host) {
		t.Errorf("exported %s, answered %s: want the failure with %s replaced by <endpoint>", logged, rec.Body, host)
	}
	if f.flushes != 1 {
		t.Errorf("%d flushes", f.flushes)
	}
}

func TestConfig(t *testing.T) {
	for _, endpoint := range []string{
		"http://o1.ingest.sentry.io/api/7/integration/otlp",
		"https://user:pass@o1.ingest.sentry.io/api/7/integration/otlp",
		"https://o1.ingest.sentry.io/api/7/integration/otlp?x=1",
		"https:///api/7",
		"://",
	} {
		if _, err := NewServer(Config{Verify: verify, Endpoint: endpoint}); err == nil {
			t.Errorf("%q accepted", endpoint)
		}
	}
	if _, err := NewServer(Config{Verify: verify, Endpoint: "https://o1.ingest.sentry.io/api/7/integration/otlp", Headers: "nonsense"}); err == nil {
		t.Error("bad headers accepted")
	}
	for _, cfg := range []Config{
		{Endpoint: "https://secret\x7f.example/"},
		{Endpoint: "https://o1.example/otlp", Headers: "x-sentry-auth=secret%zz"},
	} {
		if _, err := NewServer(cfg); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("error %v repeats the value", err)
		}
	}
}

func TestParseHeaders(t *testing.T) {
	for in, want := range map[string]http.Header{
		"":                                    {},
		"x-sentry-auth=sentry%20sentry_key=a": {"X-Sentry-Auth": {"sentry sentry_key=a"}},
		"a=1, b = 2 ,c=x%2Cy":                 {"A": {"1"}, "B": {"2"}, "C": {"x,y"}},
	} {
		got, err := ParseHeaders(in)
		if err != nil {
			t.Errorf("%q: %v", in, err)
			continue
		}
		if len(got) != len(want) {
			t.Errorf("%q: %v", in, got)
		}
		for k, v := range want {
			if !slices.Equal(got[k], v) {
				t.Errorf("%q: %s = %q, want %q", in, k, got[k], v)
			}
		}
	}
	for _, in := range []string{"novalue", "=x", "a=%zz", "a=b%0d%0aHost: evil", "bad key=1", "a:b=1"} {
		if _, err := ParseHeaders(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}
