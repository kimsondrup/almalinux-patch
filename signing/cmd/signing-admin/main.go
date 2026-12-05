// Command signing-admin sets up and maintains the Scaleway side of the
// signing service. It runs on an administrator's machine with the
// credentials of the scw CLI (~/.config/scw/config.yaml or SCW_*
// variables), never in CI, except for "bundle", which needs none.
//
//	signing-admin setup [--dry-run] [--rotate-api-keys]
//	    create or correct the project, keys, IAM, functions and crons
//	signing-admin export-keys
//	    write the public keys to keys/ (commit them)
//	signing-admin deploy --local | --release VERSION
//	    deploy code by hand: the checkout, or a published release
//	signing-admin telemetry [--off]
//	    send the functions' traces, logs and cron check-ins to Sentry: reads
//	    the project's DSN from standard input and puts what is made from it
//	    into the functions' secrets, never printing it; --off removes them
//	signing-admin bundle --version VERSION --commit SHA --out DIR
//	    build the function zip and its manifest (the release workflow)
//
// Flags common to all: --src DIR (the signing module, default .) and
// --keys DIR (the public keys, default ../keys).
package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	account "github.com/scaleway/scaleway-sdk-go/api/account/v3"
	function "github.com/scaleway/scaleway-sdk-go/api/function/v1beta1"
	key_manager "github.com/scaleway/scaleway-sdk-go/api/key_manager/v1alpha1"
	"github.com/scaleway/scaleway-sdk-go/logger"
	"github.com/scaleway/scaleway-sdk-go/scw"
	"golang.org/x/term"

	"github.com/kimsondrup/almalinux-patch/signing/internal/bundle"
	"github.com/kimsondrup/almalinux-patch/signing/internal/deploy"
	"github.com/kimsondrup/almalinux-patch/signing/internal/ghrelease"
	"github.com/kimsondrup/almalinux-patch/signing/internal/kms"
	"github.com/kimsondrup/almalinux-patch/signing/internal/pubkeys"
	"github.com/kimsondrup/almalinux-patch/signing/internal/release"
	"github.com/kimsondrup/almalinux-patch/signing/internal/scwclient"
	"github.com/kimsondrup/almalinux-patch/signing/internal/sentrydsn"
	"github.com/kimsondrup/almalinux-patch/signing/internal/setup"
	"github.com/kimsondrup/almalinux-patch/signing/redeployer"
)

// LocalVersion marks code deployed from a checkout; every release is newer.
const LocalVersion = "0.0.0-local"

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: signing-admin setup|export-keys|deploy|telemetry|bundle [flags] (see the source)")
		os.Exit(2)
	}
	cmd := os.Args[1]
	fs := flag.NewFlagSet("signing-admin "+cmd, flag.ExitOnError)
	src := fs.String("src", ".", "the signing Go module")
	keys := fs.String("keys", "../keys", "directory with the public keys")
	dryRun := fs.Bool("dry-run", false, "setup: only say what would change")
	rotate := fs.Bool("rotate-api-keys", false, "setup: replace the functions' API keys")
	local := fs.Bool("local", false, "deploy: the code in --src")
	rel := fs.String("release", "", "deploy: this published release")
	version := fs.String("version", "", "bundle: release version")
	commit := fs.String("commit", "", "bundle: Git commit")
	out := fs.String("out", "", "bundle: output directory")
	off := fs.Bool("off", false, "telemetry: remove the settings")
	_ = fs.Parse(os.Args[2:])

	ctx := context.Background()
	var err error
	switch cmd {
	case "setup":
		err = runSetup(ctx, *src, pubkeys.Dir(*keys), *dryRun, *rotate)
	case "export-keys":
		err = exportKeys(ctx, pubkeys.Dir(*keys))
	case "deploy":
		err = runDeploy(ctx, *src, pubkeys.Dir(*keys), *local, *rel)
	case "telemetry":
		err = runTelemetry(ctx, *off)
	case "bundle":
		err = runBundle(*src, *version, *commit, *out)
	default:
		err = fmt.Errorf("unknown command %q", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "signing-admin:", err)
		os.Exit(1)
	}
}

func client() (*scw.Client, string, error) {
	opts := []scw.ClientOption{scw.WithDefaultRegion(kms.Region), scw.WithUserAgent("signing-admin")}
	if cfg, err := scw.LoadConfig(); err == nil {
		if p, err := cfg.GetActiveProfile(); err == nil {
			opts = append(opts, scw.WithProfile(p))
		}
	}
	opts = append(opts, scw.WithEnv())
	if os.Getenv(logger.DebugEnv) != "" {
		fmt.Fprintf(os.Stderr, "signing-admin: %s is ignored: the SDK's debug log prints secret keys\n", logger.DebugEnv)
	}
	c, err := scwclient.New(opts...)
	if err != nil {
		return nil, "", err
	}
	org, ok := c.GetDefaultOrganizationID()
	if !ok {
		return nil, "", errors.New("no default organization ID in the scw configuration")
	}
	return c, org, nil
}

// step prints a step of a deployment under the line that started it.
func step(format string, args ...any) {
	fmt.Printf("  "+format+"\n", args...)
}

func localZip(src string) ([]byte, string, error) {
	fmt.Fprintf(os.Stderr, "building the function zip from %s\n", src)
	zip, err := bundle.Zip(src)
	return zip, LocalVersion, err
}

func runSetup(ctx context.Context, src string, keys pubkeys.Dir, dryRun, rotate bool) error {
	c, org, err := client()
	if err != nil {
		return err
	}
	runtime, err := bundle.Runtime(src)
	if err != nil {
		return err
	}
	s := &setup.Setup{
		Client: c, OrganizationID: org, Region: kms.Region,
		DryRun: dryRun, RotateAPIKeys: rotate, Runtime: runtime, Out: os.Stdout,
		FirstCode: func(context.Context) ([]byte, string, error) { return localZip(src) },
	}
	if pub, err := keys.PublicKey(pubkeys.FunctionRelease); err == nil {
		s.ReleaseKey = pub
	}
	st, err := s.Run(ctx)
	if err != nil {
		if dryRun && st != nil {
			fmt.Println("(the rest depends on resources a real run creates first)")
			return nil
		}
		return err
	}
	if dryRun {
		return nil
	}
	missing := []string{}
	for _, k := range pubkeys.Names {
		if _, err := keys.PublicKey(k); err != nil {
			missing = append(missing, k)
		}
	}
	fmt.Printf("\nsigner URL:    https://%s\n", st.Signer.DomainName)
	fmt.Printf("telemetry URL: https://%s\n", st.Telemetry.DomainName)
	fmt.Println("Put them in config.env as SIGNER_URL and TELEMETRY_URL and commit it.")
	if len(missing) > 0 {
		fmt.Printf("Public keys missing for %v: run signing-admin export-keys, commit keys/, then run setup again.\n", missing)
	}
	return nil
}

// findProject returns the signing project's ID.
func findProject(ctx context.Context, c *scw.Client, org string) (string, error) {
	list, err := account.NewProjectAPI(c).ListProjects(&account.ProjectAPIListProjectsRequest{OrganizationID: org, Name: scw.StringPtr(setup.ProjectName)}, scw.WithContext(ctx), scw.WithAllPages())
	if err != nil {
		return "", err
	}
	for _, p := range list.Projects {
		if p.Name == setup.ProjectName {
			return p.ID, nil
		}
	}
	return "", fmt.Errorf("no project %s: run signing-admin setup first", setup.ProjectName)
}

func exportKeys(ctx context.Context, keys pubkeys.Dir) error {
	c, org, err := client()
	if err != nil {
		return err
	}
	projectID, err := findProject(ctx, c, org)
	if err != nil {
		return err
	}
	list, err := key_manager.NewAPI(c).ListKeys(&key_manager.ListKeysRequest{Region: kms.Region, ProjectID: &projectID}, scw.WithContext(ctx), scw.WithAllPages())
	if err != nil {
		return err
	}
	k := kms.New(c, kms.Region)
	for _, name := range pubkeys.Names {
		i := slices.IndexFunc(list.Keys, func(key *key_manager.Key) bool {
			return key.Name == setup.KeyPrefix+name && key.State == key_manager.KeyStateEnabled
		})
		if i < 0 || list.Keys[i].CreatedAt == nil {
			return fmt.Errorf("no enabled key %s%s: run signing-admin setup first", setup.KeyPrefix, name)
		}
		signer, err := k.Signer(ctx, list.Keys[i].ID)
		if err != nil {
			return err
		}
		written, err := keys.Write(name, signer, *list.Keys[i].CreatedAt)
		if err != nil {
			return err
		}
		state := "unchanged, matches"
		if written {
			state = "written from"
		}
		fmt.Printf("%s: %s key %s\n", filepath.Join(string(keys), pubkeys.Files[name]), state, list.Keys[i].ID)
	}
	return nil
}

// functions returns the signer, the telemetry function and the redeployer,
// in the order they are deployed.
func functions(ctx context.Context, c *scw.Client, org string) ([]*function.Function, error) {
	projectID, err := findProject(ctx, c, org)
	if err != nil {
		return nil, err
	}
	list, err := function.NewAPI(c).ListFunctions(&function.ListFunctionsRequest{Region: kms.Region, ProjectID: &projectID}, scw.WithContext(ctx), scw.WithAllPages())
	if err != nil {
		return nil, err
	}
	var fns []*function.Function
	for _, name := range []string{setup.SignerName, setup.TelemetryName, setup.RedeployerName} {
		i := slices.IndexFunc(list.Functions, func(f *function.Function) bool { return f.Name == name })
		if i < 0 {
			return nil, fmt.Errorf("function %s does not exist: run signing-admin setup first", name)
		}
		fns = append(fns, list.Functions[i])
	}
	return fns, nil
}

func runDeploy(ctx context.Context, src string, keys pubkeys.Dir, local bool, version string) error {
	if local == (version != "") {
		return errors.New("deploy: give --local or --release VERSION")
	}
	c, org, err := client()
	if err != nil {
		return err
	}
	fns, err := functions(ctx, c, org)
	if err != nil {
		return err
	}
	d := deploy.New(c, kms.Region)
	d.Say = step
	if version != "" {
		pub, err := keys.PublicKey(pubkeys.FunctionRelease)
		if err != nil {
			return err
		}
		u := &redeployer.Updater{
			Functions: d, Releases: ghrelease.New(), ReleaseKey: pub,
			TargetIDs: []string{fns[0].ID, fns[1].ID}, SelfID: fns[2].ID,
			Log: slog.New(slog.NewTextHandler(os.Stderr, nil)),
		}
		return u.DeployVersion(ctx, version)
	}
	runtime, err := bundle.Runtime(src)
	if err != nil {
		return err
	}
	zip, v, err := localZip(src)
	if err != nil {
		return err
	}
	return eachFunction(fns, func(fn *function.Function) error {
		fmt.Printf("deploying %s %s to %s\n", v, runtime, fn.Name)
		if err := d.Deploy(ctx, fn, zip, v, runtime); err != nil {
			return err
		}
		_, err := d.WaitReady(ctx, fn.ID)
		return err
	})
}

// eachFunction runs f for each function at once, and returns their errors.
// A function's build does not wait for another's.
func eachFunction(fns []*function.Function, f func(*function.Function) error) error {
	errs := make([]error, len(fns))
	var wg sync.WaitGroup
	for i, fn := range fns {
		wg.Go(func() { errs[i] = f(fn) })
	}
	wg.Wait()
	return errors.Join(errs...)
}

// Secret variables made from the Sentry DSN.
const (
	otlpEndpointVar = "OTEL_EXPORTER_OTLP_ENDPOINT"
	otlpHeadersVar  = "OTEL_EXPORTER_OTLP_HEADERS"
	cronURLVar      = "CRON_MONITOR_URL"
)

func runTelemetry(ctx context.Context, off bool) error {
	var cfg sentrydsn.Settings
	if !off {
		dsn, err := readDSN()
		if err != nil {
			return err
		}
		if cfg, err = sentrydsn.Parse(dsn); err != nil {
			return err
		}
	}
	c, org, err := client()
	if err != nil {
		return err
	}
	fns, err := functions(ctx, c, org)
	if err != nil {
		return err
	}
	value := func(v string) *string {
		if off {
			return nil
		}
		return &v
	}
	d := deploy.New(c, kms.Region)
	d.Say = step
	return eachFunction(fns, func(fn *function.Function) error {
		secrets := map[string]*string{
			otlpEndpointVar: value(cfg.OTLPEndpoint),
			otlpHeadersVar:  value(cfg.OTLPHeaders),
		}
		if fn.Name == setup.RedeployerName {
			secrets[cronURLVar] = value(cfg.CronURL)
		}
		action := "setting"
		if off {
			action = "removing"
		}
		fmt.Printf("%s %v on %s, and redeploying it\n", action, slices.Sorted(maps.Keys(secrets)), fn.Name)
		if err := d.SetSecrets(ctx, fn, secrets); err != nil {
			return err
		}
		_, err := d.WaitReady(ctx, fn.ID)
		return err
	})
}

// readDSN reads one line from standard input, without echo on a terminal.
func readDSN() (string, error) {
	fd := int(os.Stdin.Fd())
	if term.IsTerminal(fd) {
		fmt.Fprint(os.Stderr, "Sentry DSN (Project Settings > Client Keys; not shown): ")
		b, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		return string(b), err
	}
	line, err := bufio.NewReader(io.LimitReader(os.Stdin, 4<<10)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	if strings.TrimSpace(line) == "" {
		return "", errors.New("no DSN on standard input")
	}
	return line, nil
}

func runBundle(src, version, commit, out string) error {
	if !release.ValidVersion(version) || commit == "" || out == "" {
		return errors.New("bundle: give --version X.Y.Z, --commit SHA and --out DIR")
	}
	runtime, err := bundle.Runtime(src)
	if err != nil {
		return err
	}
	zip, err := bundle.Zip(src)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(zip)
	m := &release.Manifest{
		Version: version, Commit: commit, Runtime: runtime,
		Zip: release.File{Name: "signing-functions-" + version + ".zip", Size: int64(len(zip)), SHA256: hex.EncodeToString(sum[:])},
	}
	data, err := m.Marshal()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(out, m.Zip.Name), zip, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(out, release.ManifestName), data, 0o644); err != nil {
		return err
	}
	fmt.Printf("%s\n%s", filepath.Join(out, m.Zip.Name), data)
	return nil
}
