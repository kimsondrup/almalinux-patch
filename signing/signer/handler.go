// Package signer is the signing function: it signs SHA-256 digests with
// the Key Manager keys, for GitHub Actions jobs the policy allows.
//
//	POST /sign/<key>   Authorization: Bearer <GitHub Actions OIDC token>
//	                   {"digest": "<base64 SHA-256>"}
//	               ->  {"key": "<key>", "signature": "<base64>"}
//	GET  /             same header -> {"version": "<deployed version>",
//	                                   "go": "<Go it was built with>"}
//
// Every request is checked in this order and fails at the first problem:
//
//  1. the Authorization header holds a token of sane size (401)
//  2. go-oidc verifies the token: GitHub's signature, issuer, audience and
//     lifetime (401)
//  3. the token's claims name a job the policy gives a key to: this
//     repository, main, a GitHub-hosted runner, and the workflow file and
//     environment of one of the signing jobs (403)
//  4. the route exists, and the key in the path is that job's key (404,
//     405, 403)
//  5. the body, read only now and at most 1 KiB, is a SHA-256 digest (400)
//  6. Key Manager signs it (502)
//
// Steps 1 to 3 read one header and nothing else; a request that fails them
// never has its path or body looked at. The Key Manager client does not
// exist until a request has passed step 5.
//
// Scaleway runs it with handler "signer/Handle" and these variables:
//
//	API_ACCESS_KEY, API_SECRET_KEY  (secret) API key allowed to sign
//	KEY_ID_<KEY>  the Key Manager ID of each key the policy gives out (KeyIDVar)
//	CODE_VERSION  the deployed release, set by the redeployer
//	OTEL_EXPORTER_OTLP_ENDPOINT, OTEL_EXPORTER_OTLP_HEADERS  (secret,
//	              optional) where traces and logs of our own jobs' requests go
//	              (signing-admin telemetry)
//
// Which requests become spans and exported logs: ServeHTTP, where it decides.
package signer

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"

	"github.com/scaleway/scaleway-sdk-go/scw"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/kimsondrup/almalinux-patch/signing/internal/ghtoken"
	"github.com/kimsondrup/almalinux-patch/signing/internal/kms"
	"github.com/kimsondrup/almalinux-patch/signing/internal/policy"
	"github.com/kimsondrup/almalinux-patch/signing/internal/scwclient"
	"github.com/kimsondrup/almalinux-patch/signing/internal/signapi"
	"github.com/kimsondrup/almalinux-patch/signing/internal/telemetry"
)

const (
	maxTokenBytes = 16 << 10
	maxBodyBytes  = 1 << 10
)

// SignFunc signs a SHA-256 digest with the Key Manager key keyID.
type SignFunc func(ctx context.Context, keyID string, digest []byte) ([]byte, error)

// Server answers signing requests. Handle uses one configured from the
// environment; tests build their own.
type Server struct {
	Verify  func(ctx context.Context, token string) (policy.Claims, error)
	Policy  policy.Policy
	KeyIDs  map[string]string // key name -> Key Manager key ID
	Backend func() (SignFunc, error)
	Version string
	// Log writes to stdout only. Export (stdout and OTLP), Tracer and Flush
	// are for the requests ServeHTTP exports, and may be nil.
	Log    *slog.Logger
	Export *slog.Logger
	Tracer trace.Tracer
	Flush  func(context.Context)
}

var (
	server     *Server
	serverOnce sync.Once
)

// Handle is the Scaleway Serverless Functions entry point.
func Handle(w http.ResponseWriter, r *http.Request) {
	serverOnce.Do(func() { server = fromEnv() })
	server.ServeHTTP(w, r)
}

// fromEnv needs no credentials: the token verifier is ready before any
// request, while the Key Manager client is made on first use (Backend).
func fromEnv() *Server {
	var (
		once sync.Once
		sign SignFunc
		err  error
	)
	version := os.Getenv("CODE_VERSION")
	tel := telemetry.New(context.Background(), "kmod-cachefiles-signer", version)
	return &Server{
		Verify: ghtoken.NewVerifier(ghtoken.Audience, nil, nil).Verify,
		Policy: policy.Default,
		KeyIDs: keyIDs(policy.Default),
		Backend: func() (SignFunc, error) {
			once.Do(func() {
				var client *scw.Client
				client, err = scwclient.New(
					scw.WithAuth(os.Getenv("API_ACCESS_KEY"), os.Getenv("API_SECRET_KEY")),
					scw.WithDefaultRegion(kms.Region),
					scw.WithUserAgent("kmod-cachefiles-signer"),
				)
				if err == nil {
					sign = kms.New(client, kms.Region).Sign
				}
			})
			return sign, err
		},
		Version: version,
		Log:     tel.Local,
		Export:  tel.Exported,
		Tracer:  tel.Tracer,
		Flush:   tel.Flush,
	}
}

// KeyIDVar is the environment variable that holds the Key Manager ID of
// the key the policy calls name: KEY_ID_RPM for rpm.
func KeyIDVar(name string) string { return "KEY_ID_" + strings.ToUpper(name) }

// keyIDs reads the Key Manager ID of each key p gives out.
func keyIDs(p policy.Policy) map[string]string {
	ids := map[string]string{}
	for _, r := range p.Rules {
		ids[r.Key] = os.Getenv(KeyIDVar(r.Key))
	}
	return ids
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// 1 and 2: nothing else is looked at until the token is verified.
	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || raw == "" || len(raw) > maxTokenBytes {
		s.Log.Warn("rejected", "reason", "no bearer token", "status", http.StatusUnauthorized)
		reply(w, http.StatusUnauthorized, signapi.Error{Error: "a GitHub Actions OIDC token is required"})
		return
	}
	claims, err := s.Verify(ctx, raw)
	if err != nil {
		s.Log.Warn("rejected", "reason", "invalid token", "error", err.Error(), "status", http.StatusUnauthorized)
		reply(w, http.StatusUnauthorized, signapi.Error{Error: "invalid token: " + err.Error()})
		return
	}
	log := s.Log
	if claims.RepositoryOwnerID == s.Policy.RepositoryOwnerID && s.Export != nil && s.Tracer != nil {
		// A verified token from a job of this repository's owner: from here
		// on everything is a span and exported logs, whether the policy then
		// allows the job or not, as a refusal of one of our own jobs is most
		// likely our mistake. Anything else is logged to stdout only, so
		// nobody else can send anything through to the OTLP endpoint.
		var span trace.Span
		ctx, span = s.Tracer.Start(ctx, "signer "+r.Method, trace.WithSpanKind(trace.SpanKindServer),
			trace.WithAttributes(claimAttributes(claims)...))
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		w = rec
		log = s.Export
		defer func() {
			span.SetAttributes(attribute.Int("http.response.status_code", rec.status))
			if rec.status >= 400 {
				span.SetStatus(codes.Error, http.StatusText(rec.status))
			}
			span.End()
			if s.Flush != nil {
				// Answer the job first, then send the telemetry.
				_ = http.NewResponseController(rec).Flush()
				s.Flush(ctx)
			}
		}()
	}
	log = log.With(
		"repository", claims.Repository, "workflow_ref", claims.WorkflowRef,
		"job_workflow_ref", claims.JobWorkflowRef, "environment", claims.Environment,
		"event", claims.EventName, "ref", claims.Ref, "sha", claims.SHA,
		"run_id", claims.RunID, "run_attempt", claims.RunAttempt, "actor", claims.Actor,
	)

	// 3
	allowed, err := s.Policy.KeyFor(claims)
	if err != nil {
		log.WarnContext(ctx, "denied", "reason", err.Error(), "status", http.StatusForbidden)
		reply(w, http.StatusForbidden, signapi.Error{Error: "not allowed: " + err.Error()})
		return
	}
	log = log.With("key", allowed)

	// 4
	if r.URL.Path == "/" {
		if r.Method != http.MethodGet {
			reply(w, http.StatusMethodNotAllowed, signapi.Error{Error: "use GET"})
			return
		}
		reply(w, http.StatusOK, map[string]string{"version": s.Version, "go": runtime.Version()})
		return
	}
	key, ok := strings.CutPrefix(r.URL.Path, "/sign/")
	if !ok || key == "" || strings.Contains(key, "/") {
		reply(w, http.StatusNotFound, signapi.Error{Error: "unknown path; use POST /sign/<key>"})
		return
	}
	if r.Method != http.MethodPost {
		reply(w, http.StatusMethodNotAllowed, signapi.Error{Error: "use POST"})
		return
	}
	if key != allowed {
		log.WarnContext(ctx, "denied", "reason", "asked for key "+key, "status", http.StatusForbidden)
		reply(w, http.StatusForbidden, signapi.Error{Error: fmt.Sprintf("not allowed: this job may sign with key %q, not %q", allowed, key)})
		return
	}

	// 5
	digest, err := readDigest(r.Body)
	if err != nil {
		log.WarnContext(ctx, "bad request", "error", err.Error(), "status", http.StatusBadRequest)
		reply(w, http.StatusBadRequest, signapi.Error{Error: err.Error()})
		return
	}
	log = log.With("digest", hex.EncodeToString(digest))

	// 6
	keyID := s.KeyIDs[allowed]
	sign, err := s.Backend()
	if keyID == "" || err != nil {
		log.ErrorContext(ctx, "not configured", "error", fmt.Sprint(err), "status", http.StatusInternalServerError)
		reply(w, http.StatusInternalServerError, signapi.Error{Error: "the signer is not configured for key " + allowed})
		return
	}
	sig, err := sign(ctx, keyID, digest)
	if err != nil {
		log.ErrorContext(ctx, "signing failed", "error", err.Error(), "status", http.StatusBadGateway)
		reply(w, http.StatusBadGateway, signapi.Error{Error: "signing failed"})
		return
	}
	log.InfoContext(ctx, "signed", "status", http.StatusOK)
	reply(w, http.StatusOK, signapi.Response{Key: allowed, Signature: sig})
}

// claimAttributes are the token's claims as span attributes.
func claimAttributes(c policy.Claims) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String("github.repository", c.Repository),
		attribute.String("github.repository_id", c.RepositoryID),
		attribute.String("github.workflow_ref", c.WorkflowRef),
		attribute.String("github.job_workflow_ref", c.JobWorkflowRef),
		attribute.String("github.environment", c.Environment),
		attribute.String("github.event_name", c.EventName),
		attribute.String("github.ref", c.Ref),
		attribute.String("github.sha", c.SHA),
		attribute.String("github.run_id", c.RunID),
		attribute.String("github.run_attempt", c.RunAttempt),
		attribute.String("github.actor", c.Actor),
		attribute.String("github.runner_environment", c.RunnerEnvironment),
	}
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func readDigest(body io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxBodyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("reading the request: %w", err)
	}
	if len(data) > maxBodyBytes {
		return nil, errors.New("request body too large")
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	var req signapi.Request
	if err := dec.Decode(&req); err != nil {
		return nil, fmt.Errorf("request body: %w", err)
	}
	if dec.More() {
		return nil, errors.New("request body: trailing data")
	}
	if len(req.Digest) != 32 {
		return nil, fmt.Errorf("digest is %d bytes, want a 32-byte SHA-256 digest in base64", len(req.Digest))
	}
	return req.Digest, nil
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
