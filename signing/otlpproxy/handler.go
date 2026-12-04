// Package otlpproxy is the telemetry function: an OTLP/HTTP endpoint for
// the GitHub Actions jobs of this repository's owner. It forwards their
// traces and logs to the OTLP endpoint configured in the function's secrets
// (Sentry), so the jobs send telemetry without holding its credentials.
//
//	POST /v1/traces, /v1/logs
//	Authorization: Bearer <GitHub Actions OIDC token, audience kmod-cachefiles-telemetry>
//	Content-Type: application/x-protobuf or application/json
//	Content-Encoding: none or gzip
//
// Every request is checked in this order and fails at the first problem:
//
//  1. telemetry is configured (503)
//  2. the Authorization header holds a token of sane size (401)
//  3. go-oidc verifies the token: GitHub's signature, issuer, audience and
//     lifetime (401)
//  4. the token's repository_owner_id is the policy's owner: any repository,
//     branch, workflow or event of that account (403)
//  5. the path is one of the two above (404), the method POST (405), and the
//     content type and encoding are OTLP's (415)
//  6. the body, read only now, is at most 4 MiB (413)
//
// Then the body goes to the configured endpoint plus the path. The request
// sent there is built here: its URL is fixed by the configuration, and its
// only headers are the content type and encoding, the configured headers
// (the credentials) and a user agent. Nothing a job sends chooses where it
// goes or what else is sent. The endpoint's status and body come back.
//
// Steps 1 to 4 are logged to stdout only. Past them, the request comes from
// one of our jobs, and refusals and failures are also exported, since they
// most likely mean a mistake of ours.
//
// Scaleway runs it with handler "otlpproxy/Handle" and these variables:
//
//	OTEL_EXPORTER_OTLP_ENDPOINT  (secret) base URL, https; /v1/traces and
//	                             /v1/logs are appended
//	OTEL_EXPORTER_OTLP_HEADERS   (secret) headers in the OpenTelemetry format,
//	                             key=value,key=value, values percent-encoded
//	CODE_VERSION                 the deployed release, set by the redeployer
//
// Without OTEL_EXPORTER_OTLP_ENDPOINT telemetry is off and every request
// gets 503.
package otlpproxy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kimsondrup/almalinux-patch/signing/internal/ghtoken"
	"github.com/kimsondrup/almalinux-patch/signing/internal/jsonreply"
	"github.com/kimsondrup/almalinux-patch/signing/internal/policy"
	"github.com/kimsondrup/almalinux-patch/signing/internal/telemetry"
)

const (
	maxTokenBytes = 16 << 10
	// MaxBodyBytes bounds one request's body, as sent (compressed or not).
	MaxBodyBytes = 4 << 20
	userAgent    = "kmod-cachefiles-telemetry"
)

// Paths are the OTLP/HTTP paths forwarded. Sentry takes no OTLP metrics.
var Paths = []string{"/v1/traces", "/v1/logs"}

var contentTypes = []string{"application/x-protobuf", "application/json"}

// Server forwards OTLP requests of the owner's jobs. Handle uses one
// configured from the environment; tests build their own with NewServer.
type Server struct {
	verify  func(ctx context.Context, token string) (policy.Claims, error)
	ownerID string
	targets map[string]*url.URL // path -> upstream URL; nil when off
	headers http.Header
	proxy   *httputil.ReverseProxy
	log     *slog.Logger // stdout
	export  *slog.Logger // stdout and OTLP
	flush   func(context.Context)
}

// Config is what NewServer needs.
type Config struct {
	Verify func(ctx context.Context, token string) (policy.Claims, error)
	// OwnerID is the repository_owner_id a token must carry.
	OwnerID string
	// Endpoint and Headers are OTEL_EXPORTER_OTLP_ENDPOINT and
	// OTEL_EXPORTER_OTLP_HEADERS. An empty Endpoint turns forwarding off.
	Endpoint, Headers string
	// Transport sends the requests upstream; nil means a default with
	// timeouts.
	Transport   http.RoundTripper
	Log, Export *slog.Logger
	Flush       func(context.Context)
}

// NewServer checks cfg. A bad Endpoint or Headers is an error.
func NewServer(cfg Config) (*Server, error) {
	s := &Server{
		verify: cfg.Verify, ownerID: cfg.OwnerID,
		log: cfg.Log, export: cfg.Export, flush: cfg.Flush,
	}
	if s.export == nil {
		s.export = s.log
	}
	if cfg.Endpoint == "" {
		return s, nil
	}
	// The errors here never hold the values: they are secrets.
	base, err := url.Parse(cfg.Endpoint)
	if err != nil {
		return nil, errors.New("OTEL_EXPORTER_OTLP_ENDPOINT is not a URL")
	}
	if base.Scheme != "https" || base.Host == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		return nil, errors.New("OTEL_EXPORTER_OTLP_ENDPOINT must be an https URL without user, query or fragment")
	}
	headers, err := ParseHeaders(cfg.Headers)
	if err != nil {
		return nil, fmt.Errorf("OTEL_EXPORTER_OTLP_HEADERS: %w", err)
	}
	s.headers = headers
	s.targets = map[string]*url.URL{}
	for _, p := range Paths {
		s.targets[p] = base.JoinPath(p)
	}
	transport := cfg.Transport
	if transport == nil {
		transport = &http.Transport{
			Proxy:                 nil,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 20 * time.Second,
			MaxIdleConnsPerHost:   4,
			IdleConnTimeout:       90 * time.Second,
		}
	}
	s.proxy = &httputil.ReverseProxy{
		Rewrite:        s.rewrite,
		Transport:      transport,
		ModifyResponse: s.response,
		ErrorHandler:   s.upstreamError,
	}
	return s, nil
}

// ParseHeaders reads headers in the format of OTEL_EXPORTER_OTLP_HEADERS:
// comma-separated key=value pairs, values percent-encoded. Errors name the
// key, never the value.
func ParseHeaders(s string) (http.Header, error) {
	h := http.Header{}
	if strings.TrimSpace(s) == "" {
		return h, nil
	}
	for pair := range strings.SplitSeq(s, ",") {
		k, v, ok := strings.Cut(pair, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" || strings.ContainsAny(k, " \t\r\n:") {
			return nil, errors.New("a pair is not key=value")
		}
		value, err := url.PathUnescape(v)
		if err != nil {
			return nil, fmt.Errorf("header %s: bad percent-encoding", k)
		}
		if strings.ContainsAny(value, "\r\n") {
			return nil, fmt.Errorf("header %s: line break in the value", k)
		}
		h.Set(k, strings.TrimSpace(value))
	}
	return h, nil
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

func fromEnv() *Server {
	tel := telemetry.New(context.Background(), "kmod-cachefiles-telemetry", os.Getenv("CODE_VERSION"))
	cfg := Config{
		Verify:   ghtoken.NewVerifier(ghtoken.TelemetryAudience, nil, nil).Verify,
		OwnerID:  policy.Default.RepositoryOwnerID,
		Endpoint: os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"),
		Headers:  os.Getenv("OTEL_EXPORTER_OTLP_HEADERS"),
		Log:      tel.Local,
		Export:   tel.Exported,
		Flush:    tel.Flush,
	}
	s, err := NewServer(cfg)
	if err != nil {
		// Never log the values: they hold the credentials.
		tel.Local.Error("telemetry off", "error", err.Error())
		cfg.Endpoint = ""
		s, _ = NewServer(cfg)
	}
	return s
}

type ctxKey struct{}

// request is what ServeHTTP hands to the proxy's callbacks.
type request struct {
	path     string
	workflow string // the job's workflow file and repository, for the log
	log      *slog.Logger
	exported bool // log has been written to
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// 1
	if s.targets == nil {
		reply(w, http.StatusServiceUnavailable, "telemetry is off")
		return
	}

	// 2 and 3: nothing else is looked at until the token is verified.
	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || raw == "" || len(raw) > maxTokenBytes {
		s.log.Warn("rejected a request without a bearer token", "http.response.status_code", http.StatusUnauthorized)
		reply(w, http.StatusUnauthorized, "a GitHub Actions OIDC token is required")
		return
	}
	claims, err := s.verify(ctx, raw)
	if err != nil {
		s.log.Warn("rejected a request with an invalid token", "error", err, "http.response.status_code", http.StatusUnauthorized)
		reply(w, http.StatusUnauthorized, "invalid token: "+err.Error())
		return
	}

	// 4
	if claims.RepositoryOwnerID != s.ownerID {
		s.log.Warn("rejected telemetry from "+claims.Repository+", which is not this repository owner's",
			"github.repository", claims.Repository, "github.repository_owner_id", claims.RepositoryOwnerID,
			"http.response.status_code", http.StatusForbidden)
		reply(w, http.StatusForbidden, "not allowed: telemetry is only taken from jobs of this repository's owner")
		return
	}
	job := telemetry.LogArgs(telemetry.JobAttributes(claims))
	local := s.log.With(job...)
	exported := s.export.With(job...)
	workflow := claims.WorkflowFile() + " in " + claims.Repository
	refuse := func(status int, reason string) {
		exported.WarnContext(ctx, fmt.Sprintf("refused telemetry from %s: %s", workflow, reason),
			"url.path", r.URL.Path, "http.response.status_code", status)
		reply(w, status, reason)
		s.flushNow(ctx, w)
	}

	// 5
	if _, ok := s.targets[r.URL.Path]; !ok {
		refuse(http.StatusNotFound, "unknown path; use POST "+strings.Join(Paths, " or "))
		return
	}
	if r.Method != http.MethodPost {
		refuse(http.StatusMethodNotAllowed, "use POST")
		return
	}
	ct, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || !slices.Contains(contentTypes, ct) {
		refuse(http.StatusUnsupportedMediaType, "Content-Type must be "+strings.Join(contentTypes, " or "))
		return
	}
	if ce := r.Header.Get("Content-Encoding"); ce != "" && ce != "gzip" {
		refuse(http.StatusUnsupportedMediaType, "Content-Encoding must be gzip or none")
		return
	}

	// 6
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBodyBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			refuse(http.StatusRequestEntityTooLarge, fmt.Sprintf("body larger than %d bytes", MaxBodyBytes))
		} else {
			refuse(http.StatusBadRequest, "reading the body: "+err.Error())
		}
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))

	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	req := &request{path: r.URL.Path, workflow: workflow, log: exported}
	local.InfoContext(ctx, fmt.Sprintf("forwarding telemetry from %s", workflow), "url.path", r.URL.Path,
		"http.request.body.size", len(body))
	s.proxy.ServeHTTP(w, r.WithContext(context.WithValue(ctx, ctxKey{}, req)))
	if req.exported {
		s.flushNow(ctx, w)
	}
}

// rewrite builds the upstream request from nothing but the target URL, the
// configured headers and the content type and encoding of the job's
// request.
func (s *Server) rewrite(pr *httputil.ProxyRequest) {
	target := s.targets[pr.In.URL.Path] // ServeHTTP checked it
	u := *target
	pr.Out.URL = &u
	pr.Out.Host = ""
	h := http.Header{}
	h.Set("Content-Type", pr.In.Header.Get("Content-Type"))
	if ce := pr.In.Header.Get("Content-Encoding"); ce != "" {
		h.Set("Content-Encoding", ce)
	}
	for k, vs := range s.headers {
		h[k] = append([]string(nil), vs...)
	}
	h.Set("User-Agent", userAgent)
	pr.Out.Header = h
	pr.Out.Trailer = nil
}

// response passes on only the status, content type and Retry-After of the
// upstream answer, and reports refusals.
func (s *Server) response(resp *http.Response) error {
	for k := range resp.Header {
		if k != "Content-Type" && k != "Retry-After" && k != "Content-Length" {
			resp.Header.Del(k)
		}
	}
	if resp.StatusCode >= 400 {
		if req, ok := resp.Request.Context().Value(ctxKey{}).(*request); ok {
			req.log.ErrorContext(resp.Request.Context(), fmt.Sprintf("the OTLP endpoint refused telemetry from %s", req.workflow),
				"url.path", req.path, "http.response.status_code", resp.StatusCode)
			req.exported = true
		}
	}
	return nil
}

func (s *Server) upstreamError(w http.ResponseWriter, r *http.Request, err error) {
	if req, ok := r.Context().Value(ctxKey{}).(*request); ok {
		req.log.ErrorContext(r.Context(), fmt.Sprintf("the OTLP endpoint did not take telemetry from %s", req.workflow),
			"url.path", req.path, "error", redact(err, s.targets[req.path]), "http.response.status_code", http.StatusBadGateway)
		req.exported = true
	}
	reply(w, http.StatusBadGateway, "the telemetry backend did not answer")
}

// redact describes err without the upstream's URL or host, which name the
// Sentry organisation and project. A transport error names the host alone
// ("dial tcp: lookup <host>: no such host").
func redact(err error, target *url.URL) string {
	msg := err.Error()
	if target == nil {
		return msg
	}
	for _, s := range []string{target.String(), target.Host, target.Hostname()} {
		if s != "" {
			msg = strings.ReplaceAll(msg, s, "<endpoint>")
		}
	}
	return msg
}

// flushNow sends the answer to the job, then the exported logs.
func (s *Server) flushNow(ctx context.Context, w http.ResponseWriter) {
	if s.flush != nil {
		_ = http.NewResponseController(w).Flush()
		s.flush(ctx)
	}
}

func reply(w http.ResponseWriter, status int, msg string) {
	jsonreply.Write(w, status, map[string]string{"error": msg})
}
