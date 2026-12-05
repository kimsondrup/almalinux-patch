package redeployer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	function "github.com/scaleway/scaleway-sdk-go/api/function/v1beta1"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/kimsondrup/almalinux-patch/signing/internal/cronmon"
	"github.com/kimsondrup/almalinux-patch/signing/internal/deploy"
	"github.com/kimsondrup/almalinux-patch/signing/internal/release"
	"github.com/kimsondrup/almalinux-patch/signing/internal/telemetry"
	"github.com/kimsondrup/almalinux-patch/signing/internal/testkeys"
)

type fakeRelease struct {
	manifest, sig, zip []byte
	zipName            string
}

type fakeGitHub map[string]*fakeRelease

func (g fakeGitHub) Versions(context.Context) ([]string, error) {
	var vs []string
	for v := range g {
		vs = append(vs, v)
	}
	return vs, nil
}

func (g fakeGitHub) Asset(_ context.Context, version, name string, max int64) ([]byte, error) {
	r, ok := g[version]
	if !ok {
		return nil, fmt.Errorf("404 %s", version)
	}
	switch name {
	case release.ManifestName:
		return r.manifest, nil
	case release.SignatureName:
		return r.sig, nil
	case r.zipName:
		return r.zip, nil
	}
	return nil, fmt.Errorf("404 %s/%s", version, name)
}

// publish adds a release signed with the test function release key; mod may change
// the manifest before it is signed.
func (g fakeGitHub) publish(t *testing.T, version string, mod func(*release.Manifest)) {
	t.Helper()
	zip := []byte("zip of " + version)
	sum := sha256.Sum256(zip)
	m := &release.Manifest{
		Version: version, Commit: strings.Repeat("a", 40), Runtime: "go126",
		Zip: release.File{Name: "signing-functions-" + version + ".zip", Size: int64(len(zip)), SHA256: hex.EncodeToString(sum[:])},
	}
	if mod != nil {
		mod(m)
	}
	data, err := m.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	sig, err := release.Sign(data, testkeys.Signer("function-release"))
	if err != nil {
		t.Fatal(err)
	}
	g[version] = &fakeRelease{manifest: data, sig: sig, zip: zip, zipName: m.Zip.Name}
}

type fakeScaleway struct {
	fns         map[string]*function.Function
	failBuild   map[string]bool // "<function ID> <zip content>" -> build fails
	log         []string
	runtimes    []*function.Runtime
	runtimesErr error
}

func (s *fakeScaleway) Runtimes(context.Context) ([]*function.Runtime, error) {
	return s.runtimes, s.runtimesErr
}

func (s *fakeScaleway) Get(_ context.Context, id string) (*function.Function, error) {
	fn, ok := s.fns[id]
	if !ok {
		return nil, errors.New("no such function")
	}
	copy := *fn
	return &copy, nil
}

func (s *fakeScaleway) Deploy(_ context.Context, fn *function.Function, zip []byte, version, runtime string) error {
	s.log = append(s.log, fmt.Sprintf("deploy %s %s %s, %s", fn.ID, version, runtime, zip))
	f := s.fns[fn.ID]
	f.EnvironmentVariables = map[string]string{deploy.VersionVar: version}
	f.Status = function.FunctionStatusReady
	if s.failBuild[fn.ID+" "+string(zip)] {
		f.Status = function.FunctionStatusError
	}
	return nil
}

func (s *fakeScaleway) WaitReady(_ context.Context, id string) (*function.Function, error) {
	s.log = append(s.log, "wait "+id)
	if s.fns[id].Status != function.FunctionStatusReady {
		return nil, errors.New(id + " is error")
	}
	return s.fns[id], nil
}

func (s *fakeScaleway) Redeploy(_ context.Context, id string) error {
	s.log = append(s.log, "redeploy "+id)
	return nil
}

// setup makes the signer and the telemetry function run version, and the
// redeployer selfVersion.
func setup(t *testing.T, version, selfVersion string) (*Updater, fakeGitHub, *fakeScaleway) {
	gh := fakeGitHub{}
	fn := func(id, name, version string) *function.Function {
		return &function.Function{ID: id, Name: name, Status: function.FunctionStatusReady, Runtime: function.FunctionRuntimeGo126,
			EnvironmentVariables: map[string]string{deploy.VersionVar: version}}
	}
	sc := &fakeScaleway{
		fns: map[string]*function.Function{
			"signer":    fn("signer", "signer", version),
			"telemetry": fn("telemetry", "telemetry", version),
			"self":      fn("self", "redeployer", selfVersion),
		},
		failBuild: map[string]bool{},
	}
	u := &Updater{
		Functions: sc, Releases: gh, ReleaseKey: &testkeys.Key("function-release").PublicKey,
		TargetIDs: []string{"signer", "telemetry"}, SelfID: "self",
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	return u, gh, sc
}

func logIs(t *testing.T, sc *fakeScaleway, want ...string) {
	t.Helper()
	if strings.Join(sc.log, "; ") != strings.Join(want, "; ") {
		t.Fatalf(`calls:
  %s
want:
  %s`, strings.Join(sc.log, "; "), strings.Join(want, "; "))
	}
}

func TestDeploysNewerRelease(t *testing.T) {
	u, gh, sc := setup(t, "1.0.0", "1.0.0")
	gh.publish(t, "1.0.0", nil)
	gh.publish(t, "1.2.0", nil)
	gh.publish(t, "1.10.0", func(m *release.Manifest) { m.Runtime = "go127" })
	res, err := u.Update(context.Background())
	if err != nil || res != "deployed 1.10.0" {
		t.Fatalf("%q, %v", res, err)
	}
	logIs(t, sc, "deploy signer 1.10.0 go127, zip of 1.10.0", "wait signer", "deploy telemetry 1.10.0 go127, zip of 1.10.0", "wait telemetry", "deploy self 1.10.0 go127, zip of 1.10.0")
}

func TestUpToDate(t *testing.T) {
	u, gh, sc := setup(t, "1.2.0", "1.2.0")
	gh.publish(t, "1.0.0", nil)
	gh.publish(t, "1.2.0", nil)
	if _, err := u.Update(context.Background()); err != nil {
		t.Fatal(err)
	}
	logIs(t, sc)
}

func TestNoDowngrade(t *testing.T) {
	u, gh, sc := setup(t, "2.0.0", "2.0.0")
	gh.publish(t, "1.9.9", nil) // newest on GitHub, older than what runs
	if _, err := u.Update(context.Background()); err != nil {
		t.Fatal(err)
	}
	logIs(t, sc)
}

func TestSelfCatchesUp(t *testing.T) {
	u, gh, sc := setup(t, "1.2.0", "1.0.0")
	gh.publish(t, "1.2.0", nil)
	if _, err := u.Update(context.Background()); err != nil {
		t.Fatal(err)
	}
	logIs(t, sc, "deploy self 1.2.0 go126, zip of 1.2.0")
}

func TestRefusesBadReleases(t *testing.T) {
	for name, tamper := range map[string]func(gh fakeGitHub){
		"signed by another key": func(gh fakeGitHub) {
			r := gh["1.1.0"]
			r.sig, _ = release.Sign(r.manifest, testkeys.Signer("rpm"))
		},
		"manifest edited after signing": func(gh fakeGitHub) {
			r := gh["1.1.0"]
			r.manifest = bytes.Replace(r.manifest, []byte("go126"), []byte("go125"), 1)
		},
		"zip swapped": func(gh fakeGitHub) {
			gh["1.1.0"].zip = []byte("zip of 1.1.0!")
		},
		"old manifest under a new tag": func(gh fakeGitHub) {
			gh["1.1.0"] = gh["1.0.0"]
		},
		"no signature": func(gh fakeGitHub) {
			gh["1.1.0"].sig = nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			u, gh, sc := setup(t, "1.0.0", "1.0.0")
			gh.publish(t, "1.0.0", nil)
			gh.publish(t, "1.1.0", nil)
			tamper(gh)
			if _, err := u.Update(context.Background()); err == nil {
				t.Fatal("deployed a bad release")
			}
			logIs(t, sc)
		})
	}
}

func TestRollsBackFailedBuild(t *testing.T) {
	u, gh, sc := setup(t, "1.0.0", "1.0.0")
	spans := tracetest.NewSpanRecorder()
	u.Tracer = sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)).Tracer("test")
	gh.publish(t, "1.0.0", nil)
	gh.publish(t, "1.1.0", nil)
	sc.failBuild["signer zip of 1.1.0"] = true
	_, err := u.Update(context.Background())
	if err == nil || !strings.Contains(err.Error(), "back on 1.0.0") {
		t.Fatalf("err = %v", err)
	}
	// The update stops: neither the telemetry function nor the redeployer
	// gets the release.
	logIs(t, sc, "deploy signer 1.1.0 go126, zip of 1.1.0", "wait signer", "deploy signer 1.0.0 go126, zip of 1.0.0", "wait signer")
	if v := sc.fns["signer"].EnvironmentVariables[deploy.VersionVar]; v != "1.0.0" {
		t.Fatalf("signer version %s", v)
	}
	var failed []string
	for _, s := range spans.Ended() {
		if s.Status().Code == codes.Error {
			failed = append(failed, s.Name())
		}
	}
	if strings.Join(failed, ",") != "wait for the build,deploy signer" {
		t.Errorf("failed spans %v", failed)
	}
	for _, s := range spans.Ended() {
		attrs := attribute.NewSet(s.Attributes()...)
		if v, _ := attrs.Value("scaleway.function.id"); s.Name() == "deploy signer" && v.AsString() != "signer" {
			t.Errorf("deploy span's function %q, want signer", v.AsString())
		}
	}
}

func TestRollsBackSecondTarget(t *testing.T) {
	u, gh, sc := setup(t, "1.0.0", "1.0.0")
	gh.publish(t, "1.0.0", nil)
	gh.publish(t, "1.1.0", nil)
	sc.failBuild["telemetry zip of 1.1.0"] = true
	_, err := u.Update(context.Background())
	if err == nil || !strings.Contains(err.Error(), "telemetry failed") || !strings.Contains(err.Error(), "back on 1.0.0") {
		t.Fatalf("err = %v", err)
	}
	logIs(t, sc, "deploy signer 1.1.0 go126, zip of 1.1.0", "wait signer", "deploy telemetry 1.1.0 go126, zip of 1.1.0", "wait telemetry",
		"deploy telemetry 1.0.0 go126, zip of 1.0.0", "wait telemetry")

	// Next time the signer is current and only the telemetry function is
	// tried again.
	sc.log = nil
	delete(sc.failBuild, "telemetry zip of 1.1.0")
	if _, err := u.Update(context.Background()); err != nil {
		t.Fatal(err)
	}
	logIs(t, sc, "deploy telemetry 1.1.0 go126, zip of 1.1.0", "wait telemetry", "deploy self 1.1.0 go126, zip of 1.1.0")
}

func TestNewFunctionCatchesUp(t *testing.T) {
	// setup created the telemetry function later, with code from a checkout.
	u, gh, sc := setup(t, "1.2.0", "1.2.0")
	sc.fns["telemetry"].EnvironmentVariables[deploy.VersionVar] = "0.0.0-local"
	gh.publish(t, "1.2.0", nil)
	if _, err := u.Update(context.Background()); err != nil {
		t.Fatal(err)
	}
	logIs(t, sc, "deploy telemetry 1.2.0 go126, zip of 1.2.0", "wait telemetry")
}

func TestBootstrapVersionCannotRollBack(t *testing.T) {
	u, gh, sc := setup(t, "0.0.0-local", "0.0.0-local")
	gh.publish(t, "1.0.0", nil)
	sc.failBuild["signer zip of 1.0.0"] = true
	if _, err := u.Update(context.Background()); err == nil || !strings.Contains(err.Error(), "no release to go back to") {
		t.Fatalf("err = %v", err)
	}
}

func TestRefresh(t *testing.T) {
	u, _, sc := setup(t, "1.0.0", "1.0.0")
	if _, err := u.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	logIs(t, sc, "redeploy signer", "wait signer", "redeploy telemetry", "wait telemetry", "redeploy self")
}

func TestDeployVersion(t *testing.T) {
	u, gh, sc := setup(t, "2.0.0", "2.0.0")
	gh.publish(t, "1.0.0", nil)
	gh.publish(t, "2.0.0", nil)
	// Recovery may go back, unlike Update.
	if err := u.DeployVersion(context.Background(), "1.0.0"); err != nil {
		t.Fatal(err)
	}
	logIs(t, sc, "deploy signer 1.0.0 go126, zip of 1.0.0", "wait signer", "deploy telemetry 1.0.0 go126, zip of 1.0.0", "wait telemetry",
		"deploy self 1.0.0 go126, zip of 1.0.0", "wait self")

	// It checks the release like Update does.
	sc.log = nil
	gh["2.0.0"].sig = gh["1.0.0"].sig
	if err := u.DeployVersion(context.Background(), "2.0.0"); err == nil {
		t.Fatal("deployed a release with a wrong signature")
	}
	logIs(t, sc)
}

func TestSkipsBadNewestRelease(t *testing.T) {
	u, gh, sc := setup(t, "1.0.0", "1.0.0")
	gh.publish(t, "1.0.0", nil)
	gh.publish(t, "1.1.0", nil)
	gh.publish(t, "1.2.0", nil)
	gh["1.2.0"].zip = []byte("swapped")
	res, err := u.Update(context.Background())
	if res != "deployed 1.1.0" || err == nil || !strings.Contains(err.Error(), "release 1.2.0") {
		t.Fatalf("%q, %v", res, err)
	}
	logIs(t, sc, "deploy signer 1.1.0 go126, zip of 1.1.0", "wait signer", "deploy telemetry 1.1.0 go126, zip of 1.1.0", "wait telemetry", "deploy self 1.1.0 go126, zip of 1.1.0")

	// Next time: nothing newer verifies, the bad release is still reported.
	sc.log = nil
	res, err = u.Update(context.Background())
	if !strings.HasPrefix(res, "up to date") || err == nil {
		t.Fatalf("%q, %v", res, err)
	}
	logIs(t, sc)
}

func TestCheckRuntime(t *testing.T) {
	const (
		available = function.RuntimeStatusAvailable
		beta      = function.RuntimeStatusBeta
		eos       = function.RuntimeStatusEndOfSupport
	)
	rt := func(name, version string, status function.RuntimeStatus) *function.Runtime {
		return &function.Runtime{Name: name, Language: "Go", Version: version, Status: status}
	}
	node := &function.Runtime{Name: "node99", Language: "Node", Version: "99", Status: available}
	legacy := rt("golang", "", function.RuntimeStatusEndOfLife)
	for name, tt := range map[string]struct {
		runtimes  []*function.Runtime
		listErr   error
		telemetry function.FunctionRuntime // the others run go126
		wantErr   []string                 // all in the error; none: no error
	}{
		"newest": {
			runtimes: []*function.Runtime{node, legacy, rt("go19", "1.9", available), rt("go125", "1.25", available), rt("go126", "1.26", available), rt("go127", "1.27", beta)},
		},
		"a newer one": {
			runtimes: []*function.Runtime{rt("go126", "1.26", available), rt("go127", "1.27", available)},
			wantErr:  []string{"Scaleway offers go127", "signer runs go126", "redeployer runs go126", "to 1.27.0", "add go127"},
		},
		"ours is no longer available": {
			runtimes: []*function.Runtime{rt("go126", "1.26", eos), rt("go127", "1.27", available)},
			wantErr:  []string{"signer runs go126, which Scaleway marks end_of_support", "go127"},
		},
		"one function behind": {
			runtimes:  []*function.Runtime{rt("go125", "1.25", available), rt("go126", "1.26", available)},
			telemetry: function.FunctionRuntimeGo125,
			wantErr:   []string{"telemetry runs go125"},
		},
		"ours is not listed": {
			runtimes:  []*function.Runtime{rt("go126", "1.26", available)},
			telemetry: "go999",
			wantErr:   []string{"telemetry runs go999, which Scaleway does not list"},
		},
		"no Go": {
			runtimes: []*function.Runtime{node, legacy, rt("go127", "1.27", beta)},
			wantErr:  []string{"no available Go runtime"},
		},
		"the list fails": {
			listErr: errors.New("403 Forbidden"),
			wantErr: []string{"listing Scaleway's runtimes: 403 Forbidden"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			u, _, sc := setup(t, "1.0.0", "1.0.0")
			sc.runtimes, sc.runtimesErr = tt.runtimes, tt.listErr
			if tt.telemetry != "" {
				sc.fns["telemetry"].Runtime = tt.telemetry
			}
			res, err := u.CheckRuntime(context.Background())
			if tt.wantErr == nil {
				if err != nil || !strings.Contains(res, "all run go126") {
					t.Fatalf("%q, %v", res, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("no error; result %q", res)
			}
			for _, want := range tt.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q lacks %q", err, want)
				}
			}
			if strings.Contains(err.Error(), "signer runs") != strings.Contains(strings.Join(tt.wantErr, " "), "signer runs") {
				t.Errorf("error %q names the signer wrongly", err)
			}
		})
	}
}

func TestServeChecksIn(t *testing.T) {
	type checkIn struct {
		slug, status, traceID string
	}
	var got []checkIn
	sentry := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Status   string `json:"status"`
			Contexts struct {
				Trace struct {
					TraceID string `json:"trace_id"`
				} `json:"trace"`
			} `json:"contexts"`
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		slug := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/7/cron/"), "/")[0]
		got = append(got, checkIn{slug, b.Status, b.Contexts.Trace.TraceID})
		w.WriteHeader(http.StatusAccepted)
	}))
	defer sentry.Close()
	monitor, err := cronmon.New(sentry.URL+"/api/7/cron/{slug}/key/", sentry.Client())
	if err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		mode       string
		status     int
		slug       string
		checkIns   []string
		exportedIs string
	}{
		{"update", 500, "kmod-cachefiles-redeployer-update", []string{"in_progress", "error"}, `"msg":"the update run failed"`},
		{"refresh", 200, "kmod-cachefiles-redeployer-refresh", []string{"in_progress", "ok"}, `"msg":"the refresh run: rebuilt 3 functions"`},
		{"go-runtime", 500, "kmod-cachefiles-redeployer-go-runtime", []string{"in_progress", "error"}, `no available Go runtime`},
		{"nonsense", 500, "", nil, `unknown mode`},
	} {
		t.Run(tt.mode, func(t *testing.T) {
			got = nil
			u, gh, _ := setup(t, "1.0.0", "1.0.0")
			gh.publish(t, "1.1.0", nil)
			gh["1.1.0"].zip = []byte("swapped") // makes update fail
			spans := tracetest.NewSpanRecorder()
			var exported bytes.Buffer
			tel := &telemetry.Telemetry{
				Local:    slog.New(slog.NewJSONHandler(io.Discard, nil)),
				Exported: slog.New(slog.NewJSONHandler(&exported, nil)),
				Tracer:   sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)).Tracer("test"),
			}
			newUpdater := func(log *slog.Logger, tracer trace.Tracer) (*Updater, error) {
				u.Log, u.Tracer = log, tracer
				return u, nil
			}
			rec := httptest.NewRecorder()
			body, err := json.Marshal(map[string]string{"mode": tt.mode})
			if err != nil {
				t.Fatal(err)
			}
			serve(rec, httptest.NewRequest("POST", "/", bytes.NewReader(body)), tel, monitor, newUpdater)
			if rec.Code != tt.status {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
			if !strings.Contains(exported.String(), tt.exportedIs) {
				t.Errorf("exported %s", exported.String())
			}
			var root sdktrace.ReadOnlySpan
			for _, s := range spans.Ended() {
				if s.Name() == "redeployer "+tt.mode {
					root = s
				}
			}
			if root == nil {
				t.Fatal("no span for the run")
			}
			if (root.Status().Code == codes.Error) != (tt.status != 200) {
				t.Errorf("span status %v", root.Status())
			}
			var answer struct{ Result string }
			if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
				t.Fatal(err)
			}
			attrs := attribute.NewSet(root.Attributes()...)
			if v, _ := attrs.Value("redeployer.result"); v.AsString() != answer.Result {
				t.Errorf("span result %q, answered %q", v.AsString(), answer.Result)
			}
			var statuses []string
			for _, c := range got {
				statuses = append(statuses, c.status)
				if c.slug != tt.slug || c.traceID != root.SpanContext().TraceID().String() {
					t.Errorf("check-in %+v, want slug %s and trace %s", c, tt.slug, root.SpanContext().TraceID())
				}
			}
			if strings.Join(statuses, ",") != strings.Join(tt.checkIns, ",") {
				t.Errorf("check-ins %v, want %v", statuses, tt.checkIns)
			}
		})
	}
}
