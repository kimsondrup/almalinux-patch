// Package setup creates and updates the Scaleway resources of the signing
// service with the Scaleway SDK, in place of infrastructure-as-code: there
// is no state file, Scaleway itself is the state. Every resource is found
// by name and created when missing, or corrected when it differs.
//
//	project            almalinux-patch-signing
//	Key Manager keys   kmod-cachefiles-<name> for each of pubkeys.Names:
//	                   RSA 4096, PKCS#1 v1.5 with SHA-256, software,
//	                   protected; one found under its former name
//	                   (formerKeyNames) is renamed
//	IAM applications   almalinux-patch-signer      KeyManagerKeySign
//	and policies       almalinux-patch-redeployer  FunctionsFullAccess
//	                   (both limited to the project)
//	namespace          kmod-cachefiles-signing (fr-par)
//	functions          signer (public), telemetry (public, no API key),
//	                   redeployer (private)
//	cron triggers      the redeployer's, as redeployer.Crons lists them
//
// API keys for the two applications are created here and written straight
// into the functions' secret variables; they are not printed or stored
// anywhere else, and the SDK's debug log, which would print them, is off
// (internal/scwclient). The telemetry secrets are set by signing-admin
// telemetry (cmd/signing-admin: runTelemetry), from a Sentry DSN.
package setup

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"time"

	account "github.com/scaleway/scaleway-sdk-go/api/account/v3"
	function "github.com/scaleway/scaleway-sdk-go/api/function/v1beta1"
	iam "github.com/scaleway/scaleway-sdk-go/api/iam/v1alpha1"
	key_manager "github.com/scaleway/scaleway-sdk-go/api/key_manager/v1alpha1"
	"github.com/scaleway/scaleway-sdk-go/scw"

	"github.com/kimsondrup/almalinux-patch/signing/internal/deploy"
	"github.com/kimsondrup/almalinux-patch/signing/internal/kms"
	"github.com/kimsondrup/almalinux-patch/signing/internal/pubkeys"
	"github.com/kimsondrup/almalinux-patch/signing/redeployer"
	"github.com/kimsondrup/almalinux-patch/signing/signer"
)

// Names of the resources.
const (
	ProjectName    = "almalinux-patch-signing"
	NamespaceName  = "kmod-cachefiles-signing"
	SignerName     = "signer"
	TelemetryName  = "telemetry"
	RedeployerName = "redeployer"
	SignerApp      = "almalinux-patch-signer"
	RedeployerApp  = "almalinux-patch-redeployer"
	KeyPrefix      = "kmod-cachefiles-"
)

// Setup holds the clients and options.
type Setup struct {
	Client         *scw.Client
	OrganizationID string
	Region         scw.Region
	DryRun         bool
	RotateAPIKeys  bool
	// ReleaseKey is the function release public key
	// (keys/function-release-signing-key.pem),
	// or nil before the keys are exported.
	ReleaseKey *rsa.PublicKey
	// Runtime of newly created functions, e.g. go126.
	Runtime string
	// FirstCode returns the code and version for a function that has never
	// been deployed.
	FirstCode func(ctx context.Context) (zip []byte, version string, err error)
	Out       io.Writer

	redeploy map[string]bool // functions whose settings changed
	poll     *time.Duration  // how often settled looks; nil for the SDK's default

	acct *account.ProjectAPI
	km   *key_manager.API
	iam  *iam.API
	fn   *function.API
}

// State is what Run found or made.
type State struct {
	ProjectID  string
	Keys       map[string]*key_manager.Key
	Signer     *function.Function
	Telemetry  *function.Function
	Redeployer *function.Function
}

// changed notes that fn needs a deployment for new settings to apply. A
// function that was never deployed gets them with its first code.
func (s *Setup) changed(fn *function.Function) {
	if fn != nil && deployed(fn) {
		s.redeploy[fn.ID] = true
	}
}

// deployed reports whether fn has had code deployed: every deployment sets
// its CODE_VERSION. Its status does not tell: a change to the settings of a
// function without code starts a build, which ends in error, not created.
func deployed(fn *function.Function) bool {
	return fn.EnvironmentVariables[deploy.VersionVar] != ""
}

func (s *Setup) init() {
	s.redeploy = map[string]bool{}
	s.acct = account.NewProjectAPI(s.Client)
	s.km = key_manager.NewAPI(s.Client)
	s.iam = iam.NewAPI(s.Client)
	s.fn = function.NewAPI(s.Client)
}

func (s *Setup) say(format string, args ...any) {
	prefix := ""
	if s.DryRun {
		prefix = "[dry run] "
	}
	fmt.Fprintf(s.Out, prefix+format+"\n", args...)
}

// do runs a change, or only describes it in a dry run.
func (s *Setup) do(what string, change func() error) error {
	s.say("%s", what)
	if s.DryRun {
		return nil
	}
	if err := change(); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

var errDryRun = errors.New("does not exist yet (dry run)")

// Run makes the resources match. In a dry run it stops at the first
// resource whose children it cannot look up because it does not exist.
func (s *Setup) Run(ctx context.Context) (*State, error) {
	s.init()
	st := &State{Keys: map[string]*key_manager.Key{}}
	opt := scw.WithContext(ctx)

	// project
	projects, err := s.acct.ListProjects(&account.ProjectAPIListProjectsRequest{OrganizationID: s.OrganizationID, Name: scw.StringPtr(ProjectName)}, opt, scw.WithAllPages())
	if err != nil {
		return nil, err
	}
	if i := slices.IndexFunc(projects.Projects, func(p *account.Project) bool { return p.Name == ProjectName }); i >= 0 {
		st.ProjectID = projects.Projects[i].ID
		s.say("project %s: %s", ProjectName, st.ProjectID)
	} else if err := s.do("create project "+ProjectName, func() error {
		p, err := s.acct.CreateProject(&account.ProjectAPICreateProjectRequest{
			Name: ProjectName, OrganizationID: s.OrganizationID,
			Description: "Signing service of github.com/kimsondrup/almalinux-patch",
		}, opt)
		if err == nil {
			st.ProjectID = p.ID
		}
		return err
	}); err != nil {
		return nil, err
	}
	if st.ProjectID == "" {
		return st, errDryRun
	}

	if err := s.keys(ctx, st); err != nil {
		return nil, err
	}
	signerApp, err := s.application(ctx, st, SignerApp, "Signs digests for GitHub Actions jobs (the signer function)", "KeyManagerKeySign")
	if err != nil {
		return nil, err
	}
	redeployerApp, err := s.application(ctx, st, RedeployerApp, "Deploys releases of the signing functions (the redeployer function)", "FunctionsFullAccess")
	if err != nil {
		return nil, err
	}
	nsID, err := s.namespace(ctx, st)
	if err != nil || nsID == "" {
		return st, errors.Join(err, errDryRun)
	}

	// functions
	signerEnv := map[string]string{}
	for _, k := range pubkeys.Names {
		if key := st.Keys[k]; key != nil {
			signerEnv[signer.KeyIDVar(k)] = key.ID
		}
	}
	st.Signer, err = s.function(ctx, nsID, SignerName, function.FunctionPrivacyPublic, "signer/Handle", 128, 30*time.Second, 2, signerEnv)
	if err != nil {
		return nil, err
	}
	st.Telemetry, err = s.function(ctx, nsID, TelemetryName, function.FunctionPrivacyPublic, "otlpproxy/Handle", 128, 30*time.Second, 2, nil)
	if err != nil {
		return nil, err
	}
	st.Redeployer, err = s.function(ctx, nsID, RedeployerName, function.FunctionPrivacyPrivate, "redeployer/Handle", 256, 15*time.Minute, 1, nil)
	if err != nil {
		return nil, err
	}
	if st.Signer == nil || st.Telemetry == nil || st.Redeployer == nil {
		return st, errDryRun
	}
	redeployerEnv := map[string]string{
		"SIGNER_FUNCTION_ID":    st.Signer.ID,
		"TELEMETRY_FUNCTION_ID": st.Telemetry.ID,
		"SELF_FUNCTION_ID":      st.Redeployer.ID,
	}
	if s.ReleaseKey != nil {
		der, err := x509.MarshalPKIXPublicKey(s.ReleaseKey)
		if err != nil {
			return nil, err
		}
		redeployerEnv[redeployer.ReleaseKeyVar] = base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	} else {
		s.say("keys/%s is missing: run export-keys, commit the keys, then run setup again", pubkeys.Files[pubkeys.FunctionRelease])
	}
	if st.Redeployer, err = s.setEnv(ctx, st.Redeployer, redeployerEnv); err != nil {
		return nil, err
	}

	// secrets, first code, crons
	signerOld, err := s.apiKey(ctx, st, signerApp, st.Signer)
	if err != nil {
		return nil, err
	}
	redeployerOld, err := s.apiKey(ctx, st, redeployerApp, st.Redeployer)
	if err != nil {
		return nil, err
	}
	d := s.deployer()
	for _, fn := range []*function.Function{st.Signer, st.Telemetry, st.Redeployer} {
		switch {
		case !deployed(fn) && s.FirstCode != nil:
			if err := s.firstDeploy(ctx, fn); err != nil {
				return nil, err
			}
		case s.redeploy[fn.ID]:
			if err := s.do("redeploy function "+fn.Name+" for the new settings", func() error {
				if _, err := s.settled(ctx, fn.ID); err != nil {
					return err
				}
				if err := d.Redeploy(ctx, fn.ID); err != nil {
					return err
				}
				_, err := d.WaitReady(ctx, fn.ID)
				return err
			}); err != nil {
				return nil, err
			}
		}
	}
	// Until a function's rebuild with its new key ends, it still runs with
	// the old one; a failed rebuild has returned above and left it.
	if err := s.deleteAPIKeys(ctx, signerApp, signerOld); err != nil {
		return nil, err
	}
	if err := s.deleteAPIKeys(ctx, redeployerApp, redeployerOld); err != nil {
		return nil, err
	}
	// A cron runs the redeployer's code, which it has from here on.
	if err := s.crons(ctx, st.Redeployer); err != nil {
		return nil, err
	}
	return st, nil
}

// settled waits until the function id is out of any build, whatever the
// build's outcome, and returns it: Scaleway refuses a change to a function
// or its crons while one runs (409 "Function is in a blocking state"), and
// every change to a function's settings, variables or secrets starts one.
func (s *Setup) settled(ctx context.Context, id string) (*function.Function, error) {
	fn, err := s.fn.GetFunction(&function.GetFunctionRequest{Region: kms.Region, FunctionID: id}, scw.WithContext(ctx))
	if err != nil || !building(fn.Status) {
		return fn, err
	}
	start := time.Now()
	s.say("  %s: %s, waiting until its build ends", fn.Name, fn.Status)
	fn, err = s.fn.WaitForFunction(&function.WaitForFunctionRequest{Region: kms.Region, FunctionID: id, RetryInterval: s.poll}, scw.WithContext(ctx))
	if err == nil {
		s.say("  %s: %s after %s", fn.Name, fn.Status, time.Since(start).Round(time.Second))
	}
	return fn, err
}

// building reports whether a function in status st is in a build: the
// statuses the SDK's WaitForFunction waits out.
func building(st function.FunctionStatus) bool {
	return st == function.FunctionStatusPending || st == function.FunctionStatusCreating || st == function.FunctionStatusDeleting
}

// deployer returns a deploy.Functions that tells its steps under the step
// of setup that uses it.
func (s *Setup) deployer() *deploy.Functions {
	d := deploy.New(s.Client, s.Region)
	d.Say = func(format string, args ...any) { s.say("  "+format, args...) }
	return d
}

// formerKeyNames maps a key to the name its Key Manager key was created
// under, where that differs. keys renames such a Key Manager key rather
// than create one under the new name, which would be a new key pair that
// no signature made so far verifies with.
var formerKeyNames = map[string]string{pubkeys.FunctionRelease: "release"}

func (s *Setup) keys(ctx context.Context, st *State) error {
	opt := scw.WithContext(ctx)
	alg := key_manager.KeyAlgorithmAsymmetricSigningRsaPkcs1_4096Sha256
	list, err := s.km.ListKeys(&key_manager.ListKeysRequest{Region: kms.Region, ProjectID: &st.ProjectID}, opt, scw.WithAllPages())
	if err != nil {
		return err
	}
	find := func(name string) int {
		return slices.IndexFunc(list.Keys, func(k *key_manager.Key) bool {
			return k.Name == name && k.State != key_manager.KeyStateScheduledForDeletion
		})
	}
	for _, name := range pubkeys.Names {
		full := KeyPrefix + name
		i := find(full)
		if former, ok := formerKeyNames[name]; ok && i < 0 {
			if i = find(KeyPrefix + former); i >= 0 {
				k := list.Keys[i]
				if err := s.do(fmt.Sprintf("rename key %s (%s) to %s", k.Name, k.ID, full), func() error {
					_, err := s.km.UpdateKey(&key_manager.UpdateKeyRequest{Region: kms.Region, KeyID: k.ID, Name: scw.StringPtr(full)}, opt)
					return err
				}); err != nil {
					return err
				}
			}
		}
		if i >= 0 {
			k := list.Keys[i]
			if k.Usage == nil || k.Usage.AsymmetricSigning == nil || *k.Usage.AsymmetricSigning != alg {
				return fmt.Errorf("key %s (%s) is not %s; fix or delete it by hand", full, k.ID, alg)
			}
			if k.State != key_manager.KeyStateEnabled {
				return fmt.Errorf("key %s (%s) is %s", full, k.ID, k.State)
			}
			if !k.Protected {
				if err := s.do("protect key "+full, func() error {
					_, err := s.km.ProtectKey(&key_manager.ProtectKeyRequest{Region: kms.Region, KeyID: k.ID}, opt)
					return err
				}); err != nil {
					return err
				}
			}
			st.Keys[name] = k
			s.say("key %s: %s (%s, %s)", full, k.ID, alg, k.ProtectionLevel)
			continue
		}
		if err := s.do("create key "+full, func() error {
			k, err := s.km.CreateKey(&key_manager.CreateKeyRequest{
				Region:          kms.Region,
				ProjectID:       st.ProjectID,
				Name:            scw.StringPtr(full),
				Usage:           &key_manager.KeyUsage{AsymmetricSigning: &alg},
				Description:     scw.StringPtr("kmod-cachefiles " + name + " signing key, used by the signer function"),
				Unprotected:     false,
				Origin:          key_manager.KeyOriginScalewayKms,
				ProtectionLevel: key_manager.KeyProtectionLevelSoftware,
			}, opt)
			if err == nil {
				st.Keys[name] = k
			}
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Setup) application(ctx context.Context, st *State, name, description, permissionSet string) (*iam.Application, error) {
	opt := scw.WithContext(ctx)
	apps, err := s.iam.ListApplications(&iam.ListApplicationsRequest{OrganizationID: s.OrganizationID, Name: scw.StringPtr(name)}, opt, scw.WithAllPages())
	if err != nil {
		return nil, err
	}
	var app *iam.Application
	if i := slices.IndexFunc(apps.Applications, func(a *iam.Application) bool { return a.Name == name }); i >= 0 {
		app = apps.Applications[i]
		s.say("application %s: %s", name, app.ID)
	} else if err := s.do("create application "+name, func() error {
		app, err = s.iam.CreateApplication(&iam.CreateApplicationRequest{Name: name, OrganizationID: s.OrganizationID, Description: description}, opt)
		return err
	}); err != nil {
		return nil, err
	}
	if app == nil {
		return nil, nil
	}

	rules := []*iam.RuleSpecs{{PermissionSetNames: &[]string{permissionSet}, ProjectIDs: &[]string{st.ProjectID}}}
	policies, err := s.iam.ListPolicies(&iam.ListPoliciesRequest{OrganizationID: s.OrganizationID, ApplicationIDs: []string{app.ID}}, opt, scw.WithAllPages())
	if err != nil {
		return nil, err
	}
	if len(policies.Policies) == 0 {
		return app, s.do(fmt.Sprintf("create policy %s: %s on project %s", name, permissionSet, ProjectName), func() error {
			_, err := s.iam.CreatePolicy(&iam.CreatePolicyRequest{
				Name: name, Description: description, OrganizationID: s.OrganizationID,
				ApplicationID: &app.ID, Rules: rules,
			}, opt)
			return err
		})
	}
	for _, p := range policies.Policies {
		if p.Name != name {
			return nil, fmt.Errorf("application %s has an unexpected policy %s (%s); remove it by hand", name, p.Name, p.ID)
		}
		current, err := s.iam.ListRules(&iam.ListRulesRequest{PolicyID: p.ID}, opt, scw.WithAllPages())
		if err != nil {
			return nil, err
		}
		if len(current.Rules) == 1 && current.Rules[0].PermissionSetNames != nil && current.Rules[0].ProjectIDs != nil &&
			slices.Equal(*current.Rules[0].PermissionSetNames, []string{permissionSet}) &&
			slices.Equal(*current.Rules[0].ProjectIDs, []string{st.ProjectID}) && current.Rules[0].Condition == "" && !current.Rules[0].Deny {
			s.say("policy %s: %s on project %s", name, permissionSet, ProjectName)
			continue
		}
		if err := s.do("reset the rules of policy "+name+" to "+permissionSet+" on the project", func() error {
			_, err := s.iam.SetRules(&iam.SetRulesRequest{PolicyID: p.ID, Rules: rules}, opt)
			return err
		}); err != nil {
			return nil, err
		}
	}
	return app, nil
}

func (s *Setup) namespace(ctx context.Context, st *State) (string, error) {
	opt := scw.WithContext(ctx)
	list, err := s.fn.ListNamespaces(&function.ListNamespacesRequest{Region: kms.Region, ProjectID: &st.ProjectID, Name: scw.StringPtr(NamespaceName)}, opt, scw.WithAllPages())
	if err != nil {
		return "", err
	}
	if i := slices.IndexFunc(list.Namespaces, func(n *function.Namespace) bool { return n.Name == NamespaceName }); i >= 0 {
		s.say("namespace %s: %s", NamespaceName, list.Namespaces[i].ID)
		return list.Namespaces[i].ID, nil
	}
	var id string
	err = s.do("create namespace "+NamespaceName, func() error {
		ns, err := s.fn.CreateNamespace(&function.CreateNamespaceRequest{Region: kms.Region, ProjectID: st.ProjectID, Name: NamespaceName}, opt)
		if err != nil {
			return err
		}
		ns, err = s.fn.WaitForNamespace(&function.WaitForNamespaceRequest{Region: kms.Region, NamespaceID: ns.ID}, opt)
		if err == nil {
			id = ns.ID
		}
		return err
	})
	return id, err
}

func (s *Setup) function(ctx context.Context, nsID, name string, privacy function.FunctionPrivacy, handler string, memory uint32, timeout time.Duration, maxScale uint32, env map[string]string) (*function.Function, error) {
	opt := scw.WithContext(ctx)
	list, err := s.fn.ListFunctions(&function.ListFunctionsRequest{Region: kms.Region, NamespaceID: nsID, Name: scw.StringPtr(name)}, opt, scw.WithAllPages())
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(list.Functions, func(f *function.Function) bool { return f.Name == name })
	if i < 0 {
		var fn *function.Function
		err := s.do(fmt.Sprintf("create function %s (%s, %s)", name, privacy, s.Runtime), func() error {
			e := maps.Clone(env)
			var err error
			fn, err = s.fn.CreateFunction(&function.CreateFunctionRequest{
				Region: kms.Region, NamespaceID: nsID, Name: name,
				Runtime: function.FunctionRuntime(s.Runtime), Handler: &handler, Privacy: privacy,
				MemoryLimit: &memory, Timeout: scw.NewDurationFromTimeDuration(timeout),
				MinScale: scw.Uint32Ptr(0), MaxScale: &maxScale,
				HTTPOption: function.FunctionHTTPOptionRedirected, EnvironmentVariables: &e,
			}, opt)
			return err
		})
		return fn, err
	}
	fn := list.Functions[i]
	s.say("function %s: %s, %s, version %q, https://%s", name, fn.ID, fn.Status, fn.EnvironmentVariables[deploy.VersionVar], fn.DomainName)
	same := fn.Privacy == privacy && fn.Handler == handler && fn.MemoryLimit == memory && fn.MaxScale == maxScale &&
		fn.MinScale == 0 && fn.HTTPOption == function.FunctionHTTPOptionRedirected &&
		fn.Timeout != nil && *fn.Timeout.ToTimeDuration() == timeout
	if !same {
		if err := s.do("update the settings of function "+name, func() error {
			if _, err := s.settled(ctx, fn.ID); err != nil {
				return err
			}
			var err error
			fn, err = s.fn.UpdateFunction(&function.UpdateFunctionRequest{
				Region: kms.Region, FunctionID: fn.ID, Runtime: fn.Runtime, Privacy: privacy, Handler: &handler,
				MemoryLimit: &memory, Timeout: scw.NewDurationFromTimeDuration(timeout),
				MinScale: scw.Uint32Ptr(0), MaxScale: &maxScale, HTTPOption: function.FunctionHTTPOptionRedirected,
			}, opt)
			return err
		}); err != nil {
			return nil, err
		}
		s.changed(fn)
	}
	return s.setEnv(ctx, fn, env)
}

// retiredVars are variables setup wrote under names the functions no
// longer read.
var retiredVars = []string{"KEY_ID_RELEASE", "RELEASE_PUBLIC_KEY"}

// setEnv sets the variables in env on fn and removes retiredVars, keeping
// the others (such as CODE_VERSION).
func (s *Setup) setEnv(ctx context.Context, fn *function.Function, env map[string]string) (*function.Function, error) {
	merged := maps.Clone(fn.EnvironmentVariables)
	if merged == nil {
		merged = map[string]string{}
	}
	maps.Copy(merged, env)
	var removed []string
	for _, k := range retiredVars {
		if _, ok := merged[k]; ok {
			delete(merged, k)
			removed = append(removed, k)
		}
	}
	if maps.Equal(merged, fn.EnvironmentVariables) {
		return fn, nil
	}
	var changed []string
	for k := range env {
		if fn.EnvironmentVariables[k] != env[k] {
			changed = append(changed, k)
		}
	}
	slices.Sort(changed)
	what := fmt.Sprintf("set %v on function %s", changed, fn.Name)
	if len(removed) > 0 {
		what = fmt.Sprintf("set %v and remove %v on function %s", changed, removed, fn.Name)
	}
	err := s.do(what, func() error {
		if _, err := s.settled(ctx, fn.ID); err != nil {
			return err
		}
		var err error
		fn, err = s.fn.UpdateFunction(&function.UpdateFunctionRequest{
			Region: kms.Region, FunctionID: fn.ID, Runtime: fn.Runtime, Privacy: fn.Privacy, HTTPOption: fn.HTTPOption,
			EnvironmentVariables: &merged,
		}, scw.WithContext(ctx))
		return err
	})
	if err == nil {
		s.changed(fn)
	}
	return fn, err
}

// apiKey gives fn an API key of app in its secret variables, when it has
// none or when rotating, and returns the application's other keys, for
// deleteAPIKeys once fn runs with the new one.
func (s *Setup) apiKey(ctx context.Context, st *State, app *iam.Application, fn *function.Function) ([]*iam.APIKey, error) {
	opt := scw.WithContext(ctx)
	if app == nil {
		s.say("function %s needs an API key once its application exists", fn.Name)
		return nil, nil
	}
	has := slices.ContainsFunc(fn.SecretEnvironmentVariables, func(v *function.SecretHashedValue) bool { return v.Key == "API_SECRET_KEY" })
	if has && !s.RotateAPIKeys {
		s.say("function %s has its API key", fn.Name)
		return nil, nil
	}
	// The SDK fills in no organization here, and the API requires one.
	old, err := s.iam.ListAPIKeys(&iam.ListAPIKeysRequest{OrganizationID: &s.OrganizationID, ApplicationID: &app.ID}, opt, scw.WithAllPages())
	if err != nil {
		return nil, err
	}
	var created *iam.APIKey
	if err := s.do(fmt.Sprintf("create an API key for %s and put it in the secrets of function %s", app.Name, fn.Name), func() error {
		// Before the key is made, so that a failed wait leaves none unused.
		if _, err := s.settled(ctx, fn.ID); err != nil {
			return err
		}
		var err error
		created, err = s.iam.CreateAPIKey(&iam.CreateAPIKeyRequest{
			ApplicationID: &app.ID, DefaultProjectID: &st.ProjectID,
			Description: "secret of function " + fn.Name + ", made by signing-admin setup",
		}, opt)
		if err != nil {
			return err
		}
		if created.SecretKey == nil {
			return errors.New("no secret key in the answer")
		}
		_, err = s.fn.UpdateFunction(&function.UpdateFunctionRequest{
			Region: kms.Region, FunctionID: fn.ID, Runtime: fn.Runtime, Privacy: fn.Privacy, HTTPOption: fn.HTTPOption,
			SecretEnvironmentVariables: []*function.Secret{
				{Key: "API_ACCESS_KEY", Value: &created.AccessKey},
				{Key: "API_SECRET_KEY", Value: created.SecretKey},
			},
		}, opt)
		return err
	}); err != nil {
		return nil, err
	}
	s.changed(fn)
	return old.APIKeys, nil
}

// deleteAPIKeys deletes keys, API keys of app.
func (s *Setup) deleteAPIKeys(ctx context.Context, app *iam.Application, keys []*iam.APIKey) error {
	for _, k := range keys {
		if err := s.do(fmt.Sprintf("delete the old API key %s of %s", k.AccessKey, app.Name), func() error {
			return s.iam.DeleteAPIKey(&iam.DeleteAPIKeyRequest{AccessKey: k.AccessKey}, scw.WithContext(ctx))
		}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Setup) crons(ctx context.Context, fn *function.Function) error {
	opt := scw.WithContext(ctx)
	list, err := s.fn.ListCrons(&function.ListCronsRequest{Region: kms.Region, FunctionID: fn.ID}, opt, scw.WithAllPages())
	if err != nil {
		return err
	}
	for _, want := range redeployer.Crons {
		args := &scw.JSONObject{"mode": want.Mode}
		i := slices.IndexFunc(list.Crons, func(c *function.Cron) bool { return c.Name == want.Name })
		if i < 0 {
			if err := s.do(fmt.Sprintf("create cron %s (%s) on %s", want.Name, want.Schedule.Crontab, fn.Name), func() error {
				if _, err := s.settled(ctx, fn.ID); err != nil {
					return err
				}
				_, err := s.fn.CreateCron(&function.CreateCronRequest{Region: kms.Region, FunctionID: fn.ID, Schedule: want.Schedule.Crontab, Args: args, Name: scw.StringPtr(want.Name)}, opt)
				return err
			}); err != nil {
				return err
			}
			continue
		}
		c := list.Crons[i]
		if c.Schedule == want.Schedule.Crontab && c.Args != nil && (*c.Args)["mode"] == want.Mode {
			s.say("cron %s: %s", want.Name, want.Schedule.Crontab)
			continue
		}
		if err := s.do(fmt.Sprintf("update cron %s to %s", want.Name, want.Schedule.Crontab), func() error {
			if _, err := s.settled(ctx, fn.ID); err != nil {
				return err
			}
			_, err := s.fn.UpdateCron(&function.UpdateCronRequest{Region: kms.Region, CronID: c.ID, Schedule: scw.StringPtr(want.Schedule.Crontab), Args: args}, opt)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Setup) firstDeploy(ctx context.Context, fn *function.Function) error {
	return s.do("deploy the first code to function "+fn.Name, func() error {
		zip, version, err := s.FirstCode(ctx)
		if err != nil {
			return err
		}
		fresh, err := s.settled(ctx, fn.ID)
		if err != nil {
			return err
		}
		d := s.deployer()
		if err := d.Deploy(ctx, fresh, zip, version, string(fresh.Runtime)); err != nil {
			return err
		}
		_, err = d.WaitReady(ctx, fn.ID)
		return err
	})
}
