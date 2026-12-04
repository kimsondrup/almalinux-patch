package deploy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	function "github.com/scaleway/scaleway-sdk-go/api/function/v1beta1"
	"github.com/scaleway/scaleway-sdk-go/scw"

	"github.com/kimsondrup/almalinux-patch/signing/internal/scwclient"
)

// fakeScaleway answers the Functions API calls Deploy makes, for function
// "fn", and serves the upload URL itself. It records every request.
type fakeScaleway struct {
	srv       *httptest.Server
	uploadURL string   // what GetFunctionUploadURL answers; this server by default
	calls     []string // "METHOD path", in order
	update    map[string]any
	upload    []byte
	header    http.Header
}

func newFake(t *testing.T) *fakeScaleway {
	f := &fakeScaleway{}
	const fn = "/functions/v1beta1/regions/fr-par/functions/fn"
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "PATCH " + fn:
			if err := json.Unmarshal(body, &f.update); err != nil {
				t.Errorf("UpdateFunction body: %v", err)
			}
			io.WriteString(w, `{"id":"fn","status":"pending"}`)
		case "GET " + fn:
			io.WriteString(w, `{"id":"fn","status":"ready"}`)
		case "GET " + fn + "/upload-url":
			json.NewEncoder(w).Encode(map[string]any{
				"url":     f.uploadURL,
				"headers": map[string][]string{"Content-Type": {"application/octet-stream"}},
			})
		case "PUT /upload":
			f.upload, f.header = body, r.Header
		case "POST " + fn + "/deploy":
			io.WriteString(w, `{"id":"fn","status":"pending"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	f.uploadURL = f.srv.URL + "/upload?X-Amz-Signature=0123456789abcdef"
	return f
}

func (f *fakeScaleway) functions(t *testing.T) *Functions {
	client, err := scwclient.New(
		scw.WithAPIURL(f.srv.URL),
		scw.WithAuth("SCWXXXXXXXXXXXXXXXXX", "11111111-1111-1111-1111-111111111111"),
		scw.WithDefaultRegion(scw.RegionFrPar),
	)
	if err != nil {
		t.Fatal(err)
	}
	d := New(client, scw.RegionFrPar)
	d.Pause = 0
	return d
}

func TestDeploy(t *testing.T) {
	f := newFake(t)
	vars := map[string]string{"KEEP": "kept", VersionVar: "1.0.0"}
	fn := &function.Function{ID: "fn", Name: "signer", EnvironmentVariables: vars}

	if err := f.functions(t).Deploy(context.Background(), fn, []byte("the zip"), "1.0.1", "go126"); err != nil {
		t.Fatal(err)
	}

	const p = "/functions/v1beta1/regions/fr-par/functions/fn"
	if want := []string{"PATCH " + p, "GET " + p + "/upload-url", "PUT /upload", "POST " + p + "/deploy"}; !slices.Equal(f.calls, want) {
		t.Errorf(`calls
 got %q
want %q`, f.calls, want)
	}
	// The other variables stay, and the secrets are not sent at all, so
	// they stay too. The update builds nothing: the deploy builds once,
	// with the new code and settings.
	got, _ := json.Marshal(map[string]any{"env": f.update["environment_variables"], "runtime": f.update["runtime"], "secrets": f.update["secret_environment_variables"], "redeploy": f.update["redeploy"]})
	if want := `{"env":{"CODE_VERSION":"1.0.1","KEEP":"kept"},"redeploy":false,"runtime":"go126","secrets":null}`; string(got) != want {
		t.Errorf(`UpdateFunction
 got %s
want %s`, got, want)
	}
	if string(f.upload) != "the zip" || f.header.Get("Content-Type") != "application/octet-stream" {
		t.Errorf("uploaded %q with Content-Type %q, want %q with the upload URL's header", f.upload, f.header.Get("Content-Type"), "the zip")
	}
	if vars[VersionVar] != "1.0.0" || len(vars) != 2 {
		t.Errorf("Deploy changed the function's variables it was given: %v", vars)
	}
}

// TestDeployUploadFails checks that a failed upload does not repeat the
// signed upload URL, with which anyone could upload code until it expires.
func TestDeployUploadFails(t *testing.T) {
	f := newFake(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := l.Addr().String()
	l.Close()
	f.uploadURL = "http://" + closed + "/upload?X-Amz-Credential=AK&X-Amz-Signature=0123456789abcdef"

	err = f.functions(t).Deploy(context.Background(), &function.Function{ID: "fn", Name: "signer"}, []byte("the zip"), "1.0.1", "go126")
	if err == nil {
		t.Fatal("Deploy succeeded with nothing to upload to")
	}
	if msg := err.Error(); !strings.HasPrefix(msg, "uploading the code of signer: ") || strings.Contains(msg, "X-Amz") || strings.Contains(msg, "0123456789abcdef") {
		t.Errorf("error %q: want the upload's failure without the URL's query", msg)
	}
}

// TestDeploySaysItsSteps checks that Deploy tells a person watching what
// it does: the build that follows takes minutes.
func TestDeploySaysItsSteps(t *testing.T) {
	f := newFake(t)
	d := f.functions(t)
	var said []string
	d.Say = func(format string, args ...any) { said = append(said, fmt.Sprintf(format, args...)) }

	if err := d.Deploy(context.Background(), &function.Function{ID: "fn", Name: "signer"}, []byte("the zip"), "1.0.1", "go126"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"signer: setting CODE_VERSION=1.0.1 and runtime go126, uploading the code and building it",
	}
	if !slices.Equal(said, want) {
		t.Errorf(`said
 got %q
want %q`, said, want)
	}
}

// TestSetSecrets checks that SetSecrets sends the secrets in one update,
// whose own build applies them, and starts no second build.
func TestSetSecrets(t *testing.T) {
	f := newFake(t)
	endpoint := "https://example.invalid/otlp"
	err := f.functions(t).SetSecrets(context.Background(), &function.Function{ID: "fn", Name: "signer"},
		map[string]*string{"OTEL_EXPORTER_OTLP_ENDPOINT": &endpoint, "OLD": nil})
	if err != nil {
		t.Fatal(err)
	}
	const p = "/functions/v1beta1/regions/fr-par/functions/fn"
	if want := []string{"PATCH " + p}; !slices.Equal(f.calls, want) {
		t.Errorf(`calls
 got %q
want %q`, f.calls, want)
	}
	got, _ := json.Marshal(map[string]any{"secrets": f.update["secret_environment_variables"], "redeploy": f.update["redeploy"]})
	if want := `{"redeploy":null,"secrets":[{"key":"OLD","value":null},{"key":"OTEL_EXPORTER_OTLP_ENDPOINT","value":"https://example.invalid/otlp"}]}`; string(got) != want {
		t.Errorf(`UpdateFunction
 got %s
want %s`, got, want)
	}
}
