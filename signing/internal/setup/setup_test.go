package setup

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	function "github.com/scaleway/scaleway-sdk-go/api/function/v1beta1"
	iam "github.com/scaleway/scaleway-sdk-go/api/iam/v1alpha1"
	"github.com/scaleway/scaleway-sdk-go/scw"

	"github.com/kimsondrup/almalinux-patch/signing/internal/deploy"
	"github.com/kimsondrup/almalinux-patch/signing/internal/scwclient"
	"github.com/kimsondrup/almalinux-patch/signing/redeployer"
)

const org = "22222222-2222-2222-2222-222222222222"

// fakeScaleway answers the IAM and Functions API calls setup makes about
// function "fn". The function is in a build for its first lookups, and,
// as Scaleway does, the fake refuses changes to it until the build ends.
type fakeScaleway struct {
	building  int      // lookups of the function before its build ends
	refused   []string // changes refused during the build
	listedOrg string   // organization_id of the API key listing
	crons     []string // names of the crons made
}

// setup returns a Setup that talks to the fake.
func (f *fakeScaleway) setup(t *testing.T) *Setup {
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	client, err := scwclient.New(
		scw.WithAPIURL(srv.URL),
		scw.WithAuth("SCWXXXXXXXXXXXXXXXXX", "11111111-1111-1111-1111-111111111111"),
		scw.WithDefaultRegion(scw.RegionFrPar),
	)
	if err != nil {
		t.Fatal(err)
	}
	poll := time.Millisecond
	s := &Setup{Client: client, OrganizationID: org, Region: scw.RegionFrPar, Out: io.Discard, poll: &poll}
	s.init()
	return s
}

func (f *fakeScaleway) serve(w http.ResponseWriter, r *http.Request) {
	const fn = "/functions/v1beta1/regions/fr-par/functions/fn"
	const crons = "/functions/v1beta1/regions/fr-par/crons"
	w.Header().Set("Content-Type", "application/json")
	call := r.Method + " " + r.URL.Path
	if f.building > 0 && (call == "PATCH "+fn || call == "POST "+crons) {
		f.refused = append(f.refused, call)
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, `{"message":"Function is in a blocking state"}`)
		return
	}
	switch call {
	case "GET " + fn:
		status := function.FunctionStatusError // a build without code
		if f.building > 0 {
			f.building--
			status = function.FunctionStatusPending
		}
		json.NewEncoder(w).Encode(map[string]any{"id": "fn", "status": status})
	case "GET /iam/v1alpha1/api-keys":
		f.listedOrg = r.URL.Query().Get("organization_id")
		if f.listedOrg == "" {
			// What the API answered signing-admin setup without one.
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"type":"invalid_arguments","message":"invalid argument(s)","details":[{"argument_name":"organization_id","reason":"required"}]}`)
			return
		}
		io.WriteString(w, `{"api_keys":[],"total_count":0}`)
	case "POST /iam/v1alpha1/api-keys":
		io.WriteString(w, `{"access_key":"SCWNEWXXXXXXXXXXXXXX","secret_key":"33333333-3333-3333-3333-333333333333"}`)
	case "PATCH " + fn:
		io.WriteString(w, `{"id":"fn"}`)
	case "GET " + crons:
		io.WriteString(w, `{"crons":[],"total_count":0}`)
	case "POST " + crons:
		var c struct{ Name string }
		if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.crons = append(f.crons, c.Name)
		io.WriteString(w, `{"id":"cron"}`)
	default:
		http.NotFound(w, r)
	}
}

var fn = &function.Function{ID: "fn", Name: SignerName, Status: function.FunctionStatusPending}

// TestAPIKeyListsInTheOrganization checks that apiKey names the
// organization when it lists an application's keys: the API refuses the
// listing without one, and the SDK does not fill it in.
func TestAPIKeyListsInTheOrganization(t *testing.T) {
	f := &fakeScaleway{}
	app := &iam.Application{ID: "app", Name: SignerApp}
	if err := f.setup(t).apiKey(context.Background(), &State{ProjectID: "project"}, app, fn); err != nil {
		t.Fatal(err)
	}
	if f.listedOrg != org {
		t.Errorf("listed the API keys in organization %q, want %q", f.listedOrg, org)
	}
}

// TestAPIKeyWaitsOutABuild checks that apiKey puts the key in the
// function's secrets only once the function is out of a build, such as the
// one that setting its variables started.
func TestAPIKeyWaitsOutABuild(t *testing.T) {
	f := &fakeScaleway{building: 2}
	app := &iam.Application{ID: "app", Name: SignerApp}
	if err := f.setup(t).apiKey(context.Background(), &State{ProjectID: "project"}, app, fn); err != nil {
		t.Fatal(err)
	}
	if len(f.refused) > 0 {
		t.Errorf("changed the function during its build: %q", f.refused)
	}
}

// TestCronsWaitOutABuild checks that crons makes the redeployer's crons
// only once the function is out of a build.
func TestCronsWaitOutABuild(t *testing.T) {
	f := &fakeScaleway{building: 2}
	if err := f.setup(t).crons(context.Background(), fn); err != nil {
		t.Fatal(err)
	}
	if len(f.refused) > 0 {
		t.Errorf("changed the function during its build: %q", f.refused)
	}
	if len(f.crons) != len(redeployer.Crons) {
		t.Errorf("made crons %q, want one for each of redeployer.Crons", f.crons)
	}
}

// TestDeployed checks how setup tells a function that still needs its
// first code: a function whose settings changed before it had code is in
// error, which a status of created does not catch.
func TestDeployed(t *testing.T) {
	for _, c := range []struct {
		name string
		fn   *function.Function
		want bool
	}{
		{"new", &function.Function{Status: function.FunctionStatusCreated}, false},
		{"settings changed without code", &function.Function{Status: function.FunctionStatusError, EnvironmentVariables: map[string]string{"SELF_FUNCTION_ID": "fn"}}, false},
		{"deployed", &function.Function{Status: function.FunctionStatusReady, EnvironmentVariables: map[string]string{deploy.VersionVar: "1.0.0"}}, true},
		{"deployed, build failed", &function.Function{Status: function.FunctionStatusError, EnvironmentVariables: map[string]string{deploy.VersionVar: "1.0.0"}}, true},
	} {
		if got := deployed(c.fn); got != c.want {
			t.Errorf("%s: deployed = %v, want %v", c.name, got, c.want)
		}
	}
}
