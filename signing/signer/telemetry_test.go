package signer

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/kimsondrup/almalinux-patch/signing/internal/policy"
)

// telemetryFixture is a fixture whose server exports to buffers.
func telemetryFixture(t *testing.T) (*fixture, *bytes.Buffer, *tracetest.SpanRecorder, *int) {
	f := newFixture(t)
	var exported bytes.Buffer
	spans := tracetest.NewSpanRecorder()
	flushed := 0
	f.srv.Export = slog.New(slog.NewJSONHandler(&exported, nil))
	f.srv.Tracer = sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)).Tracer("test")
	f.srv.Flush = func(context.Context) { flushed++ }
	return f, &exported, spans, &flushed
}

// messages returns the messages of the JSON log lines in buf.
func messages(t *testing.T, buf *bytes.Buffer) []string {
	t.Helper()
	var msgs []string
	for line := range strings.Lines(buf.String()) {
		var record struct{ Msg string }
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		msgs = append(msgs, record.Msg)
	}
	return msgs
}

// spanNamed returns the one ended span called name.
func spanNamed(t *testing.T, spans *tracetest.SpanRecorder, name string) sdktrace.ReadOnlySpan {
	t.Helper()
	var found []sdktrace.ReadOnlySpan
	for _, s := range spans.Ended() {
		if s.Name() == name {
			found = append(found, s)
		}
	}
	if len(found) != 1 {
		var names []string
		for _, s := range spans.Ended() {
			names = append(names, s.Name())
		}
		t.Fatalf("%d spans named %q among %q", len(found), name, names)
	}
	return found[0]
}

// TestTelemetryOnlyForOurJobs checks that nothing leaves the signer for a
// request without a verified token of this repository's owner, and that
// everything does for one with it, refused or not: a span for the request,
// one for the token's verification, and the log lines.
func TestTelemetryOnlyForOurJobs(t *testing.T) {
	stranger := claimsFor("build.yml", "")
	stranger.Repository, stranger.RepositoryID, stranger.RepositoryOwnerID = "someone/fork", "1", "2"
	tokens["stranger"] = stranger
	t.Cleanup(func() { delete(tokens, "stranger") })

	for _, tt := range []struct {
		name, auth, path string
		status           int
		exported         string // the log message, "" for nothing exported
		span             string // the request's span
		reason           string // its status description, "" for none
	}{
		{"no token", "", "/sign/module", 401, "", "", ""},
		{"forged token", "Bearer forged", "/sign/module", 401, "", "", ""},
		{"someone else's repository", "Bearer stranger", "/sign/module", 403, "", "", ""},
		{"our pull request", "Bearer fork", "/sign/module", 403,
			"refused to sign for build.yml: ref refs/pull/7/merge (branch) is not refs/heads/main",
			"signer", "ref refs/pull/7/merge (branch) is not refs/heads/main"},
		{"our job, wrong key", "Bearer build", "/sign/rpm", 403,
			`refused to sign for build.yml: this job may sign with key "module", not "rpm"`,
			"POST /sign/{key}", `this job may sign with key "module", not "rpm"`},
		{"our job, signed", "Bearer build", "/sign/module", 200,
			"signed with the module key for build.yml", "POST /sign/{key}", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, exported, spans, flushed := telemetryFixture(t)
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
				if exported.Len() != 0 || len(ended) != 0 || *flushed != 0 {
					t.Fatalf("exported %q, %d spans, %d flushes", exported.String(), len(ended), *flushed)
				}
				if f.logs.Len() == 0 {
					t.Fatal("not logged locally")
				}
				return
			}
			if got := messages(t, exported); !slices.Contains(got, tt.exported) {
				t.Fatalf("exported %q, want the message %q", got, tt.exported)
			}
			if f.logs.Len() != 0 {
				t.Fatalf("logged locally only: %s", f.logs.String())
			}
			if *flushed != 1 {
				t.Fatalf("%d flushes", *flushed)
			}
			span := spanNamed(t, spans, tt.span)
			if span.SpanKind() != trace.SpanKindServer {
				t.Errorf("span kind %v", span.SpanKind())
			}
			if (span.Status().Code == codes.Error) != (tt.reason != "") || span.Status().Description != tt.reason {
				t.Errorf("span status %+v, want the reason %q", span.Status(), tt.reason)
			}
			attrs := attribute.NewSet(span.Attributes()...)
			if v, _ := attrs.Value("http.response.status_code"); v.AsInt64() != int64(tt.status) {
				t.Errorf("span status code %v", v)
			}
			verify := spanNamed(t, spans, "verify token")
			if verify.Parent().SpanID() != span.SpanContext().SpanID() || !verify.StartTime().Equal(span.StartTime()) {
				t.Errorf("verify token: parent %v, start %v; want %v, the request's start %v",
					verify.Parent().SpanID(), verify.StartTime(), span.SpanContext().SpanID(), span.StartTime())
			}
		})
	}
}

// TestJobAttributes checks the attributes that join a signer span to the
// CI trace of the job that asked: the run's and the job's IDs as integers,
// as the CI export sends them, on the span and in the log alike.
func TestJobAttributes(t *testing.T) {
	f, exported, spans, _ := telemetryFixture(t)
	req := httptest.NewRequest("POST", "http://signer/sign/module", strings.NewReader(body(digest)))
	req.Header.Set("Authorization", "Bearer build")
	f.srv.ServeHTTP(httptest.NewRecorder(), req)

	attrs := attribute.NewSet(spanNamed(t, spans, "POST /sign/{key}").Attributes()...)
	for key, want := range map[attribute.Key]attribute.Value{
		"cicd.pipeline.name":              attribute.StringValue("build"),
		"cicd.pipeline.run.id":            attribute.Int64Value(47386089885),
		"cicd.pipeline.task.run.id":       attribute.Int64Value(145226687303),
		"cicd.pipeline.task.run.url.full": attribute.StringValue("https://github.com/kimsondrup/almalinux-patch/actions/runs/47386089885/job/145226687303"),
		"github.run_id":                   attribute.Int64Value(47386089885),
		"github.run_attempt":              attribute.Int64Value(1),
		"signer.key":                      attribute.StringValue("module"),
		"signer.outcome":                  attribute.StringValue("signed"),
		"http.route":                      attribute.StringValue("/sign/{key}"),
	} {
		if got, _ := attrs.Value(key); got != want {
			t.Errorf("span %s = %s %q, want %s %q", key, got.Type(), got.Emit(), want.Type(), want.Emit())
		}
	}
	for _, field := range []string{`"cicd.pipeline.run.id":47386089885`, `"cicd.pipeline.task.run.id":145226687303`, `"signer.outcome":"signed"`} {
		if !strings.Contains(exported.String(), field) {
			t.Errorf("exported log %s, want %s", exported.String(), field)
		}
	}
}

// TestKeyManagerSpan checks that the call to Key Manager is a span of its
// own under the request's, failed when the call fails.
func TestKeyManagerSpan(t *testing.T) {
	for _, fail := range []bool{false, true} {
		f, _, spans, _ := telemetryFixture(t)
		if fail {
			f.srv.Backend = func() (SignFunc, error) {
				return func(context.Context, string, []byte) ([]byte, error) { return nil, io.ErrUnexpectedEOF }, nil
			}
		}
		req := httptest.NewRequest("POST", "http://signer/sign/module", strings.NewReader(body(digest)))
		req.Header.Set("Authorization", "Bearer build")
		f.srv.ServeHTTP(httptest.NewRecorder(), req)

		parent := spanNamed(t, spans, "POST /sign/{key}")
		call := spanNamed(t, spans, "Key Manager sign")
		if call.Parent().SpanID() != parent.SpanContext().SpanID() || call.SpanKind() != trace.SpanKindClient {
			t.Errorf("Key Manager span: parent %v, kind %v", call.Parent().SpanID(), call.SpanKind())
		}
		if got := call.Status().Code == codes.Error; got != fail {
			t.Errorf("failing %v: Key Manager span status %+v", fail, call.Status())
		}
	}
}

// TestColdStart checks that only an instance's first request is marked as
// a cold start, also when that request was refused before it was traced.
func TestColdStart(t *testing.T) {
	for _, tt := range []struct {
		name  string
		auths []string // the requests' Authorization headers, in order
		want  []bool   // faas.coldstart of the traced ones
	}{
		{"two requests", []string{"Bearer build", "Bearer build"}, []bool{true, false}},
		{"after a 401", []string{"", "Bearer build"}, []bool{false}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, _, spans, _ := telemetryFixture(t)
			for _, auth := range tt.auths {
				req := httptest.NewRequest("GET", "http://signer/", nil)
				if auth != "" {
					req.Header.Set("Authorization", auth)
				}
				f.srv.ServeHTTP(httptest.NewRecorder(), req)
			}
			var cold []bool
			for _, s := range spans.Ended() {
				if s.SpanKind() == trace.SpanKindServer {
					attrs := attribute.NewSet(s.Attributes()...)
					v, _ := attrs.Value("faas.coldstart")
					cold = append(cold, v.AsBool())
				}
			}
			if !slices.Equal(cold, tt.want) {
				t.Errorf("faas.coldstart of the traced requests: %v, want %v", cold, tt.want)
			}
		})
	}
}

// TestVerifySpan checks that the verify span lasts as long as verifying
// the token: the request's time is taken before the token is checked.
func TestVerifySpan(t *testing.T) {
	f, _, spans, _ := telemetryFixture(t)
	const takes = 20 * time.Millisecond
	verify := f.srv.Verify
	f.srv.Verify = func(ctx context.Context, raw string) (policy.Claims, error) {
		time.Sleep(takes)
		return verify(ctx, raw)
	}
	req := httptest.NewRequest("GET", "http://signer/", nil)
	req.Header.Set("Authorization", "Bearer build")
	f.srv.ServeHTTP(httptest.NewRecorder(), req)
	s := spanNamed(t, spans, "verify token")
	if d := s.EndTime().Sub(s.StartTime()); d < takes {
		t.Errorf("verify span lasted %v, verifying took at least %v", d, takes)
	}
}

// TestAnswerBeforeTelemetry checks that a job has the whole answer while
// the signer is still sending its telemetry.
func TestAnswerBeforeTelemetry(t *testing.T) {
	f, _, _, _ := telemetryFixture(t)
	read := make(chan struct{})
	f.srv.Flush = func(context.Context) {
		select {
		case <-read:
		case <-time.After(5 * time.Second):
		}
	}
	srv := httptest.NewServer(f.srv)
	defer srv.Close()
	req, err := http.NewRequest("POST", srv.URL+"/sign/module", strings.NewReader(body(digest)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer build")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got := make(chan error, 1)
	go func() {
		_, err := io.ReadAll(resp.Body)
		got <- err
	}()
	select {
	case err := <-got:
		close(read)
		if err != nil || resp.StatusCode != 200 {
			t.Errorf("status %d, %v", resp.StatusCode, err)
		}
	case <-time.After(2 * time.Second):
		close(read)
		t.Fatal("the answer did not end until the telemetry was sent")
	}
}
