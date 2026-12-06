package setup

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	function "github.com/scaleway/scaleway-sdk-go/api/function/v1beta1"
	iam "github.com/scaleway/scaleway-sdk-go/api/iam/v1alpha1"
	key_manager "github.com/scaleway/scaleway-sdk-go/api/key_manager/v1alpha1"
	"github.com/scaleway/scaleway-sdk-go/scw"

	"github.com/kimsondrup/almalinux-patch/signing/internal/deploy"
	"github.com/kimsondrup/almalinux-patch/signing/internal/scwclient"
	"github.com/kimsondrup/almalinux-patch/signing/redeployer"
)

const org = "22222222-2222-2222-2222-222222222222"

// fakeScaleway answers the IAM and Functions API calls setup makes about
// function "fn", and the Key Manager calls about the keys it lists. The
// function is in a build for its first lookups, and, as Scaleway does, the
// fake refuses changes to it until the build ends.
type fakeScaleway struct {
	building  int               // lookups of the function before its build ends
	refused   []string          // changes refused during the build
	listedOrg string            // organization_id of the API key listing
	crons     []string          // names of the crons made
	env       map[string]string // the variables the last change of the function set
	keys      []map[string]any  // the Key Manager keys listed
	renamed   []string          // "<id> <new name>" of each key renamed
	created   []string          // names of the keys created
	apiKeys   []string          // access keys of the application's API keys listed
	deleted   []string          // access keys of the API keys deleted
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
	const keys = "/key-manager/v1alpha1/regions/fr-par/keys"
	call := r.Method + " " + r.URL.Path
	if id, ok := strings.CutPrefix(call, "PATCH "+keys+"/"); ok {
		var k struct{ Name string }
		if err := json.NewDecoder(r.Body).Decode(&k); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.renamed = append(f.renamed, id+" "+k.Name)
		json.NewEncoder(w).Encode(map[string]any{"id": id, "name": k.Name})
		return
	}
	if k, ok := strings.CutPrefix(call, "DELETE /iam/v1alpha1/api-keys/"); ok {
		f.deleted = append(f.deleted, k)
		w.WriteHeader(http.StatusNoContent)
		return
	}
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
		list := []map[string]string{}
		for _, k := range f.apiKeys {
			list = append(list, map[string]string{"access_key": k})
		}
		json.NewEncoder(w).Encode(map[string]any{"api_keys": list, "total_count": len(list)})
	case "POST /iam/v1alpha1/api-keys":
		io.WriteString(w, `{"access_key":"SCWNEWXXXXXXXXXXXXXX","secret_key":"33333333-3333-3333-3333-333333333333"}`)
	case "PATCH " + fn:
		var u struct {
			EnvironmentVariables map[string]string `json:"environment_variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&u); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if u.EnvironmentVariables != nil {
			f.env = u.EnvironmentVariables
		}
		io.WriteString(w, `{"id":"fn"}`)
	case "GET " + keys:
		json.NewEncoder(w).Encode(map[string]any{"keys": f.keys, "total_count": len(f.keys)})
	case "POST " + keys:
		var k struct{ Name string }
		if err := json.NewDecoder(r.Body).Decode(&k); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.created = append(f.created, k.Name)
		io.WriteString(w, `{"id":"new"}`)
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
	if _, err := f.setup(t).apiKey(context.Background(), &State{ProjectID: "project"}, app, fn); err != nil {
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
	if _, err := f.setup(t).apiKey(context.Background(), &State{ProjectID: "project"}, app, fn); err != nil {
		t.Fatal(err)
	}
	if len(f.refused) > 0 {
		t.Errorf("changed the function during its build: %q", f.refused)
	}
}

// TestAPIKeyKeepsTheOldKeys checks that apiKey leaves the application's
// other keys in place and returns them: the function runs with the old key
// until its rebuild with the new one ends, so deleting them here would stop
// it signing, and for good if that rebuild fails.
func TestAPIKeyKeepsTheOldKeys(t *testing.T) {
	f := &fakeScaleway{apiKeys: []string{"SCWOLDXXXXXXXXXXXXXX"}}
	s := f.setup(t)
	s.RotateAPIKeys = true
	app := &iam.Application{ID: "app", Name: SignerApp}
	old, err := s.apiKey(context.Background(), &State{ProjectID: "project"}, app, fn)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.deleted) > 0 {
		t.Errorf("deleted API keys %q before the function runs with the new one", f.deleted)
	}
	var got []string
	for _, k := range old {
		got = append(got, k.AccessKey)
	}
	if !slices.Equal(got, f.apiKeys) {
		t.Errorf("returned the old keys %q, want %q", got, f.apiKeys)
	}
	if err := s.deleteAPIKeys(context.Background(), app, old); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.deleted, f.apiKeys) {
		t.Errorf("deleteAPIKeys deleted %q, want %q", f.deleted, f.apiKeys)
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

// TestKeysRenamesAKeyUnderItsFormerName checks that keys renames the Key
// Manager key it finds under a key's former name and uses it, rather than
// create a new key pair under the new name.
func TestKeysRenamesAKeyUnderItsFormerName(t *testing.T) {
	key := func(id, name string) map[string]any {
		return map[string]any{"id": id, "name": name, "state": "enabled", "protected": true,
			"usage": map[string]any{"asymmetric_signing": "rsa_pkcs1_4096_sha256"}}
	}
	f := &fakeScaleway{keys: []map[string]any{
		key("k-rpm", "kmod-cachefiles-rpm"), key("k-module", "kmod-cachefiles-module"), key("k-release", "kmod-cachefiles-release"),
	}}
	st := &State{ProjectID: "project", Keys: map[string]*key_manager.Key{}}
	if err := f.setup(t).keys(context.Background(), st); err != nil {
		t.Fatal(err)
	}
	if want := []string{"k-release kmod-cachefiles-function-release"}; !slices.Equal(f.renamed, want) {
		t.Errorf("renamed %q, want %q", f.renamed, want)
	}
	if len(f.created) > 0 {
		t.Errorf("created keys %q", f.created)
	}
	if k := st.Keys["function-release"]; k == nil || k.ID != "k-release" {
		t.Errorf("function-release key %+v, want k-release", k)
	}
}

// TestSetEnvRemovesRetiredVariables checks that setEnv removes the
// variables setup wrote under the function-release key's former name,
// keeping the others, also when nothing else changes.
func TestSetEnvRemovesRetiredVariables(t *testing.T) {
	for _, c := range []struct {
		name     string
		had, set map[string]string
		want     map[string]string
	}{
		{"signer",
			map[string]string{"CODE_VERSION": "1.0.5", "KEY_ID_RPM": "k-rpm", "KEY_ID_RELEASE": "k-release"},
			map[string]string{"KEY_ID_RPM": "k-rpm", "KEY_ID_FUNCTION_RELEASE": "k-release"},
			map[string]string{"CODE_VERSION": "1.0.5", "KEY_ID_RPM": "k-rpm", "KEY_ID_FUNCTION_RELEASE": "k-release"}},
		{"redeployer, nothing else changes",
			map[string]string{"CODE_VERSION": "1.0.5", "FUNCTION_RELEASE_PUBLIC_KEY": "pem", "RELEASE_PUBLIC_KEY": "pem"},
			map[string]string{"FUNCTION_RELEASE_PUBLIC_KEY": "pem"},
			map[string]string{"CODE_VERSION": "1.0.5", "FUNCTION_RELEASE_PUBLIC_KEY": "pem"}},
	} {
		f := &fakeScaleway{}
		had := &function.Function{ID: "fn", Name: SignerName, EnvironmentVariables: c.had}
		if _, err := f.setup(t).setEnv(context.Background(), had, c.set); err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(f.env, c.want) {
			t.Errorf("%s: set %v, want %v", c.name, f.env, c.want)
		}
	}
}
