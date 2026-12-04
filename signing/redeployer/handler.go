// Package redeployer is the private function that keeps the signing
// functions current. Scaleway cron triggers call it, on the schedules in
// Crons:
//
//	{"mode": "update"}      deploy the newest release, if it is newer than
//	                        what runs
//	{"mode": "refresh"}     rebuild what runs, to pick up the patch release
//	                        Scaleway's runtime has now
//	{"mode": "go-runtime"}  fail while Scaleway offers a newer Go runtime
//	                        than the functions run, or no longer calls
//	                        theirs available
//
// A release is deployed only if its manifest verifies with the release key,
// its version matches its tag and is newer than the deployed one (no
// downgrades), and the zip matches the manifest. It goes to the signer,
// then the telemetry function, one at a time; if a build fails, that
// function goes back to its previous release and the update stops. Then
// the redeployer deploys the same release to itself.
//
// Each run is a trace, its logs are exported, and it checks in with Sentry
// Crons, which raises an issue when a run fails or does not happen.
//
// The function is private: Scaleway rejects calls without a valid function
// token before this code runs.
//
// Scaleway runs it with handler "redeployer/Handle" and these variables:
//
//	API_ACCESS_KEY, API_SECRET_KEY  (secret) API key allowed to deploy functions
//	SIGNER_FUNCTION_ID, TELEMETRY_FUNCTION_ID, SELF_FUNCTION_ID
//	RELEASE_PUBLIC_KEY  base64 of the release key's PEM
//	CODE_VERSION        the deployed release
//	OTEL_EXPORTER_OTLP_ENDPOINT, OTEL_EXPORTER_OTLP_HEADERS  (secret,
//	                    optional) where traces and logs go
//	CRON_MONITOR_URL    (secret, optional) Sentry Crons check-in URL with
//	                    {slug} for the monitor
package redeployer

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	goversion "go/version"
	"io"
	"log/slog"
	"net/http"
	"os"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"time"

	function "github.com/scaleway/scaleway-sdk-go/api/function/v1beta1"
	"github.com/scaleway/scaleway-sdk-go/scw"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/kimsondrup/almalinux-patch/signing/internal/cronmon"
	"github.com/kimsondrup/almalinux-patch/signing/internal/deploy"
	"github.com/kimsondrup/almalinux-patch/signing/internal/ghrelease"
	"github.com/kimsondrup/almalinux-patch/signing/internal/kms"
	"github.com/kimsondrup/almalinux-patch/signing/internal/release"
	"github.com/kimsondrup/almalinux-patch/signing/internal/scwclient"
	"github.com/kimsondrup/almalinux-patch/signing/internal/telemetry"
)

// Cron is one Scaleway cron trigger of the redeployer, and its Sentry
// Crons monitor.
type Cron struct {
	Name     string // trigger name in Scaleway
	Mode     string // the trigger's argument
	Schedule cronmon.Schedule
}

// Crons are the redeployer's cron triggers. Scaleway runs them in UTC.
var Crons = []Cron{
	{"update", "update", cronmon.Schedule{
		Slug: "kmod-cachefiles-redeployer-update", Crontab: "17 */6 * * *",
		Margin: 30 * time.Minute, MaxRuntime: 15 * time.Minute,
	}},
	{"refresh", "refresh", cronmon.Schedule{
		Slug: "kmod-cachefiles-redeployer-refresh", Crontab: "43 4 * * *",
		Margin: 30 * time.Minute, MaxRuntime: 15 * time.Minute,
	}},
	{"go-runtime", "go-runtime", cronmon.Schedule{
		Slug: "kmod-cachefiles-redeployer-go-runtime", Crontab: "13 5 * * *",
		Margin: 30 * time.Minute, MaxRuntime: 15 * time.Minute,
	}},
}

// Functions is what the updater needs from Scaleway.
type Functions interface {
	Get(ctx context.Context, id string) (*function.Function, error)
	Deploy(ctx context.Context, fn *function.Function, zip []byte, version, runtime string) error
	WaitReady(ctx context.Context, id string) (*function.Function, error)
	Redeploy(ctx context.Context, id string) error
	Runtimes(ctx context.Context) ([]*function.Runtime, error)
}

// Releases is what the updater needs from GitHub.
type Releases interface {
	Versions(ctx context.Context) ([]string, error)
	Asset(ctx context.Context, version, name string, max int64) ([]byte, error)
}

// Updater deploys releases to the functions.
type Updater struct {
	Functions  Functions
	Releases   Releases
	ReleaseKey *rsa.PublicKey
	// TargetIDs are deployed in this order, each waited for and rolled back
	// on failure; SelfID, this function, last.
	TargetIDs []string
	SelfID    string
	Log       *slog.Logger
	Tracer    trace.Tracer // nil for none
}

func (u *Updater) span(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	t := u.Tracer
	if t == nil {
		t = noop.NewTracerProvider().Tracer("")
	}
	return t.Start(ctx, name, trace.WithAttributes(attrs...))
}

// end ends span, marking it failed if err is not nil.
func end(span trace.Span, err error) {
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	span.End()
}

// get returns the target functions, then this one.
func (u *Updater) get(ctx context.Context) ([]*function.Function, error) {
	var fns []*function.Function
	for _, id := range append(slices.Clone(u.TargetIDs), u.SelfID) {
		fn, err := u.Functions.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		fns = append(fns, fn)
	}
	return fns, nil
}

func versionOf(fn *function.Function) string { return fn.EnvironmentVariables[deploy.VersionVar] }

func describe(fns []*function.Function) string {
	var parts []string
	for _, fn := range fns {
		parts = append(parts, fn.Name+" "+versionOf(fn))
	}
	return strings.Join(parts, ", ")
}

// fetch downloads and checks release version.
func (u *Updater) fetch(ctx context.Context, version string) (_ *release.Manifest, _ []byte, err error) {
	ctx, span := u.span(ctx, "fetch release", attribute.String("release.version", version))
	defer func() { end(span, err) }()
	data, err := u.Releases.Asset(ctx, version, release.ManifestName, 64<<10)
	if err != nil {
		return nil, nil, err
	}
	sig, err := u.Releases.Asset(ctx, version, release.SignatureName, 4<<10)
	if err != nil {
		return nil, nil, err
	}
	m, err := release.Verify(u.ReleaseKey, data, sig)
	if err != nil {
		return nil, nil, fmt.Errorf("release %s: %w", version, err)
	}
	if m.Version != version {
		return nil, nil, fmt.Errorf("release %s: the signed manifest is for version %s", version, m.Version)
	}
	zip, err := u.Releases.Asset(ctx, version, m.Zip.Name, release.MaxZipSize)
	if err != nil {
		return nil, nil, err
	}
	if err := m.CheckZip(zip); err != nil {
		return nil, nil, fmt.Errorf("release %s: %w", version, err)
	}
	return m, zip, nil
}

// Update deploys the newest release that verifies, where it is newer than
// what runs. A release that does not verify is skipped for the next older
// one, so one broken release cannot stop updates; it is still reported as
// an error.
func (u *Updater) Update(ctx context.Context) (string, error) {
	fns, err := u.get(ctx)
	if err != nil {
		return "", err
	}
	versions, err := u.Releases.Versions(ctx)
	if err != nil {
		return "", err
	}
	slices.SortFunc(versions, func(a, b string) int { return release.Compare(b, a) })
	var skipped []error
	for _, v := range versions {
		if !slices.ContainsFunc(fns, func(fn *function.Function) bool { return release.Compare(v, versionOf(fn)) > 0 }) {
			break
		}
		m, zip, err := u.fetch(ctx, v)
		if err != nil {
			u.Log.ErrorContext(ctx, "skipping release", "version", v, "error", err.Error())
			skipped = append(skipped, err)
			continue
		}
		result, err := u.deploy(ctx, fns, v, m, zip)
		return result, errors.Join(append(skipped, err)...)
	}
	return "up to date: " + describe(fns), errors.Join(skipped...)
}

// deploy deploys version to every function that runs an older one: the
// targets in order, then this function.
func (u *Updater) deploy(ctx context.Context, fns []*function.Function, version string, m *release.Manifest, zip []byte) (string, error) {
	u.Log.InfoContext(ctx, "deploying", "version", version, "commit", m.Commit, "runtime", m.Runtime, "was", describe(fns))
	targets, self := fns[:len(fns)-1], fns[len(fns)-1]
	for _, fn := range targets {
		previous := versionOf(fn)
		if release.Compare(version, previous) <= 0 {
			continue
		}
		if err := u.deployOne(ctx, fn, zip, version, m.Runtime, true); err != nil {
			return "", u.rollback(ctx, fn, previous, version, err)
		}
	}
	if release.Compare(version, versionOf(self)) > 0 {
		// Last, and not waited for: the build replaces the instance
		// running this code.
		if err := u.deployOne(ctx, self, zip, version, m.Runtime, false); err != nil {
			return "", err
		}
	}
	return "deployed " + version, nil
}

func (u *Updater) deployOne(ctx context.Context, fn *function.Function, zip []byte, version, runtime string, wait bool) (err error) {
	ctx, span := u.span(ctx, "deploy "+fn.Name, attribute.String("release.version", version), attribute.String("faas.runtime", runtime))
	defer func() { end(span, err) }()
	if err := u.Functions.Deploy(ctx, fn, zip, version, runtime); err != nil {
		return err
	}
	if wait {
		_, err = u.Functions.WaitReady(ctx, fn.ID)
	}
	return err
}

func (u *Updater) rollback(ctx context.Context, fn *function.Function, previous, failed string, cause error) error {
	u.Log.ErrorContext(ctx, "deploy failed", "function", fn.Name, "version", failed, "error", cause.Error())
	if !release.ValidVersion(previous) {
		return fmt.Errorf("deploying %s to %s failed (%w); it ran %q, which is no release to go back to", failed, fn.Name, cause, previous)
	}
	m, zip, err := u.fetch(ctx, previous)
	if err == nil {
		err = u.deployOne(ctx, fn, zip, previous, m.Runtime, true)
	}
	if err != nil {
		return fmt.Errorf("deploying %s to %s failed (%w), and going back to %s failed too: %v", failed, fn.Name, cause, previous, err)
	}
	return fmt.Errorf("deploying %s to %s failed (%w); it is back on %s", failed, fn.Name, cause, previous)
}

// DeployVersion deploys release version to the targets, then the
// redeployer, whatever runs now. It is for recovery by an administrator
// (signing-admin deploy --release); the crons only ever go forward.
func (u *Updater) DeployVersion(ctx context.Context, version string) error {
	m, zip, err := u.fetch(ctx, version)
	if err != nil {
		return err
	}
	fns, err := u.get(ctx)
	if err != nil {
		return err
	}
	for _, fn := range fns {
		if err := u.deployOne(ctx, fn, zip, version, m.Runtime, true); err != nil {
			return err
		}
	}
	return nil
}

// Refresh rebuilds the targets, then the redeployer, on the runtime's
// latest patches.
func (u *Updater) Refresh(ctx context.Context) (string, error) {
	for _, id := range u.TargetIDs {
		if err := u.refreshOne(ctx, id, true); err != nil {
			return "", err
		}
	}
	if err := u.refreshOne(ctx, u.SelfID, false); err != nil {
		return "", err
	}
	return fmt.Sprintf("rebuilt %d functions", len(u.TargetIDs)+1), nil
}

func (u *Updater) refreshOne(ctx context.Context, id string, wait bool) (err error) {
	ctx, span := u.span(ctx, "redeploy", attribute.String("faas.id", id))
	defer func() { end(span, err) }()
	if err := u.Functions.Redeploy(ctx, id); err != nil {
		return err
	}
	if wait {
		_, err = u.Functions.WaitReady(ctx, id)
	}
	return err
}

// CheckRuntime fails when a function's Go runtime is not the newest one
// Scaleway offers, or Scaleway no longer calls it available. Its Crons
// monitor then keeps an issue open until the go directive is raised. The
// patch release is Scaleway's to choose: refresh picks it up.
func (u *Updater) CheckRuntime(ctx context.Context) (string, error) {
	fns, err := u.get(ctx)
	if err != nil {
		return "", err
	}
	runtimes, err := u.Functions.Runtimes(ctx)
	if err != nil {
		return "", fmt.Errorf("listing Scaleway's runtimes: %w", err)
	}
	var newest *function.Runtime
	goRuntimes := map[string]*function.Runtime{}
	for _, r := range runtimes {
		if !strings.EqualFold(r.Language, "go") || !goversion.IsValid("go"+r.Version) {
			continue
		}
		goRuntimes[r.Name] = r
		if r.Status == function.RuntimeStatusAvailable && (newest == nil || goversion.Compare("go"+r.Version, "go"+newest.Version) > 0) {
			newest = r
		}
	}
	if newest == nil {
		return "", errors.New("Scaleway lists no available Go runtime")
	}
	var behind []string
	for _, fn := range fns {
		r, ok := goRuntimes[string(fn.Runtime)]
		switch {
		case !ok:
			behind = append(behind, fmt.Sprintf("%s runs %s, which Scaleway does not list", fn.Name, fn.Runtime))
		case r.Status != function.RuntimeStatusAvailable:
			behind = append(behind, fmt.Sprintf("%s runs %s, which Scaleway marks %s", fn.Name, r.Name, r.Status))
		case r.Name != newest.Name:
			behind = append(behind, fmt.Sprintf("%s runs %s", fn.Name, r.Name))
		}
	}
	if len(behind) > 0 {
		return "", fmt.Errorf("Scaleway offers %s, but %s: set the go directive in signing/go.mod to %s.0 and add %s to bundle.SupportedRuntimes",
			newest.Name, strings.Join(behind, ", "), newest.Version, newest.Name)
	}
	return fmt.Sprintf("all run %s, the newest Go runtime Scaleway offers (this one built with %s)", newest.Name, goruntime.Version()), nil
}

var (
	tel     *telemetry.Telemetry
	monitor *cronmon.Monitor
	once    sync.Once
)

// Handle is the Scaleway Serverless Functions entry point.
func Handle(w http.ResponseWriter, r *http.Request) {
	once.Do(func() {
		tel = telemetry.New(context.Background(), "kmod-cachefiles-redeployer", os.Getenv(deploy.VersionVar))
		var err error
		if monitor, err = cronmon.New(os.Getenv("CRON_MONITOR_URL"), nil); err != nil {
			tel.Local.Error("CRON_MONITOR_URL: no check-ins", "error", err.Error())
		}
	})
	serve(w, r, tel, monitor, fromEnv)
}

// serve runs one invocation. newUpdater makes the Updater from the
// environment.
func serve(w http.ResponseWriter, r *http.Request, tel *telemetry.Telemetry, monitor *cronmon.Monitor, newUpdater func(*slog.Logger, trace.Tracer) (*Updater, error)) {
	log := tel.Exported
	defer tel.Flush(r.Context())

	var req struct {
		Mode string `json:"mode"`
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<10))
	if len(strings.TrimSpace(string(body))) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			reply(w, http.StatusBadRequest, map[string]string{"error": "body: " + err.Error()})
			return
		}
	}
	if req.Mode == "" {
		req.Mode = "update"
	}
	ctx, cancel := context.WithTimeout(r.Context(), 14*time.Minute)
	defer cancel()
	ctx, span := tel.Tracer.Start(ctx, "redeployer "+req.Mode, trace.WithSpanKind(trace.SpanKindServer))

	var checkIn *cronmon.CheckIn
	if i := slices.IndexFunc(Crons, func(c Cron) bool { return c.Mode == req.Mode }); i >= 0 {
		var err error
		checkIn, err = monitor.Start(ctx, Crons[i].Schedule, span.SpanContext().TraceID().String())
		if err != nil {
			log.WarnContext(ctx, "cron check-in failed", "error", err.Error())
		}
	}

	result, err := run(ctx, req.Mode, func() (*Updater, error) { return newUpdater(log, tel.Tracer) })
	end(span, err)
	if cerr := checkIn.Finish(ctx, err != nil); cerr != nil {
		log.WarnContext(ctx, "cron check-in failed", "error", cerr.Error())
	}
	if err != nil {
		log.ErrorContext(ctx, "failed", "mode", req.Mode, "result", result, "error", err.Error())
		reply(w, http.StatusInternalServerError, map[string]string{"result": result, "error": err.Error()})
		return
	}
	log.InfoContext(ctx, "done", "mode", req.Mode, "result", result)
	reply(w, http.StatusOK, map[string]string{"result": result})
}

func run(ctx context.Context, mode string, newUpdater func() (*Updater, error)) (string, error) {
	u, err := newUpdater()
	if err != nil {
		return "", fmt.Errorf("not configured: %w", err)
	}
	switch mode {
	case "update":
		return u.Update(ctx)
	case "refresh":
		return u.Refresh(ctx)
	case "go-runtime":
		return u.CheckRuntime(ctx)
	}
	return "", fmt.Errorf("unknown mode %q", mode)
}

func fromEnv(log *slog.Logger, tracer trace.Tracer) (*Updater, error) {
	pemData, err := base64.StdEncoding.DecodeString(os.Getenv("RELEASE_PUBLIC_KEY"))
	if err != nil {
		return nil, fmt.Errorf("RELEASE_PUBLIC_KEY: %w", err)
	}
	key, err := kms.ParsePublicKey(pemData)
	if err != nil {
		return nil, fmt.Errorf("RELEASE_PUBLIC_KEY: %w", err)
	}
	signerID, telemetryID, selfID := os.Getenv("SIGNER_FUNCTION_ID"), os.Getenv("TELEMETRY_FUNCTION_ID"), os.Getenv("SELF_FUNCTION_ID")
	if signerID == "" || telemetryID == "" || selfID == "" {
		return nil, errors.New("SIGNER_FUNCTION_ID, TELEMETRY_FUNCTION_ID and SELF_FUNCTION_ID must be set")
	}
	client, err := scwclient.New(
		scw.WithAuth(os.Getenv("API_ACCESS_KEY"), os.Getenv("API_SECRET_KEY")),
		scw.WithDefaultRegion(kms.Region),
		scw.WithUserAgent("kmod-cachefiles-redeployer"),
	)
	if err != nil {
		return nil, err
	}
	return &Updater{
		Functions:  deploy.New(client, kms.Region),
		Releases:   ghrelease.New(),
		ReleaseKey: key,
		TargetIDs:  []string{signerID, telemetryID},
		SelfID:     selfID,
		Log:        log,
		Tracer:     tracer,
	}, nil
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
