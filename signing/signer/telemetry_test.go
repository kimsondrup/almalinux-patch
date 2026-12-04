package signer

import (
	"bytes"
	"context"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// TestTelemetryOnlyForOurJobs checks that nothing leaves the signer for a
// request without a verified token of this repository's owner, and that
// everything does for one with it, refused or not.
func TestTelemetryOnlyForOurJobs(t *testing.T) {
	stranger := claimsFor("build.yml", "")
	stranger.Repository, stranger.RepositoryID, stranger.RepositoryOwnerID = "someone/fork", "1", "2"
	tokens["stranger"] = stranger
	t.Cleanup(func() { delete(tokens, "stranger") })

	for _, tt := range []struct {
		name, auth, path string
		status           int
		exported         string // "" for nothing exported
		spanError        bool
	}{
		{"no token", "", "/sign/module", 401, "", false},
		{"forged token", "Bearer forged", "/sign/module", 401, "", false},
		{"someone else's repository", "Bearer stranger", "/sign/module", 403, "", false},
		{"our pull request", "Bearer fork", "/sign/module", 403, `"msg":"denied"`, true},
		{"our job, wrong key", "Bearer build", "/sign/rpm", 403, `"msg":"denied"`, true},
		{"our job, signed", "Bearer build", "/sign/module", 200, `"msg":"signed"`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			var exported bytes.Buffer
			spans := tracetest.NewSpanRecorder()
			flushed := 0
			f.srv.Export = slog.New(slog.NewJSONHandler(&exported, nil))
			f.srv.Tracer = sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)).Tracer("test")
			f.srv.Flush = func(context.Context) { flushed++ }

			req := httptest.NewRequest("POST", "http://signer"+tt.path, strings.NewReader(body(digest)))
			if tt.auth != "" {
				req.Header.Set("Authorization", tt.auth)
			}
			rec := httptest.NewRecorder()
			f.srv.ServeHTTP(rec, req)
			if rec.Code != tt.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, tt.status, rec.Body)
			}

			ended := spans.Ended()
			if tt.exported == "" {
				if exported.Len() != 0 || len(ended) != 0 || flushed != 0 {
					t.Fatalf("exported %q, %d spans, %d flushes", exported.String(), len(ended), flushed)
				}
				if f.logs.Len() == 0 {
					t.Fatal("not logged locally")
				}
				return
			}
			if !strings.Contains(exported.String(), tt.exported) || !strings.Contains(exported.String(), `"run_id"`) {
				t.Fatalf("exported log %s", exported.String())
			}
			if f.logs.Len() != 0 {
				t.Fatalf("logged locally only: %s", f.logs.String())
			}
			if len(ended) != 1 || flushed != 1 {
				t.Fatalf("%d spans, %d flushes", len(ended), flushed)
			}
			span := ended[0]
			if got := span.Status().Code == codes.Error; got != tt.spanError {
				t.Errorf("span status %v", span.Status())
			}
			attrs := attribute.NewSet(span.Attributes()...)
			if v, _ := attrs.Value("http.response.status_code"); v.AsInt64() != int64(tt.status) {
				t.Errorf("span status code %v", v)
			}
			if v, _ := attrs.Value("github.repository"); v.AsString() != "kimsondrup/almalinux-patch" {
				t.Errorf("span repository %v", v)
			}
		})
	}
}
