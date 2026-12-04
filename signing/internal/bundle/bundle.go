// Package bundle builds the zip Scaleway deploys the functions from: the
// packages the handlers need (no tests), go.mod and go.sum trimmed to what
// those packages use, and their dependencies vendored, so a build needs
// nothing from the network. The same source always gives the same zip, and
// an update to a module only kmod-sign or signing-admin uses leaves it as it
// was, so it makes no function release.
package bundle

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/mod/modfile"
)

// Handlers are the function packages, as Scaleway names them in "handler".
var Handlers = []string{"signer", "otlpproxy", "redeployer"}

// SupportedRuntimes are the Scaleway Go runtimes the functions may use. Add
// one here when Scaleway offers it, before raising the go directive.
var SupportedRuntimes = []string{"go125", "go126"}

// Runtime returns the Scaleway runtime for the module's go directive:
// "go 1.26.0" -> "go126". Scaleway's builder runs with the runtime's own
// toolchain, whatever patch release that is, so the directive may not ask
// for a patch release above .0 and there may be no toolchain directive
// (https://www.scaleway.com/en/docs/serverless-functions/troubleshooting/go-function-version-error/).
func Runtime(src string) (string, error) {
	name := filepath.Join(src, "go.mod")
	f, err := readMod(src)
	if err != nil {
		return "", err
	}
	if f.Go == nil {
		return "", fmt.Errorf("%s has no go directive", name)
	}
	if f.Toolchain != nil {
		return "", fmt.Errorf("%s has a toolchain directive (%s); Scaleway builds with the runtime's toolchain, remove it", name, f.Toolchain.Name)
	}
	// 1.N.0: not a later patch release, which the runtime's Go may not be
	// yet, and not 1.N, which builds the same but would give the directive a
	// second form beside the one AGENTS.md and the docs name.
	m := regexp.MustCompile(`^1\.([0-9]+)\.0$`).FindStringSubmatch(f.Go.Version)
	if m == nil {
		return "", fmt.Errorf("%s says go %s; it must be 1.N.0, since a Scaleway runtime may lag behind on patch releases (a dependency may have raised it)", name, f.Go.Version)
	}
	r := "go1" + m[1]
	if !slices.Contains(SupportedRuntimes, r) {
		return "", fmt.Errorf("%s says go %s, but Scaleway runtimes known here are %v (bundle.SupportedRuntimes)", name, f.Go.Version, SupportedRuntimes)
	}
	return r, nil
}

// Zip returns the function zip for the module in src.
func Zip(src string) ([]byte, error) {
	src, err := filepath.Abs(src)
	if err != nil {
		return nil, err
	}
	// The module's own packages the handlers import.
	args := []string{"list", "-deps", "-f", "{{if .Module}}{{if .Module.Main}}{{.Dir}}{{end}}{{end}}"}
	for _, h := range Handlers {
		args = append(args, "./"+h)
	}
	out, err := gocmd(src, args...)
	if err != nil {
		return nil, err
	}
	var dirs []string
	for _, d := range strings.Fields(out) {
		rel, err := filepath.Rel(src, d)
		if err != nil {
			return nil, err
		}
		dirs = append(dirs, rel)
	}

	tmp, err := os.MkdirTemp("", "signing-bundle-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	for _, f := range []string{"go.mod", "go.sum"} {
		if err := copyFile(filepath.Join(src, f), filepath.Join(tmp, f)); err != nil {
			return nil, err
		}
	}
	for _, d := range dirs {
		entries, err := os.ReadDir(filepath.Join(src, d))
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			n := e.Name()
			if e.Type().IsRegular() && strings.HasSuffix(n, ".go") && !strings.HasSuffix(n, "_test.go") {
				if err := copyFile(filepath.Join(src, d, n), filepath.Join(tmp, d, n)); err != nil {
					return nil, err
				}
			}
		}
	}
	if _, err := gocmd(tmp, "mod", "tidy"); err != nil {
		return nil, err
	}
	if err := trimmed(src, tmp); err != nil {
		return nil, err
	}
	if _, err := gocmd(tmp, "mod", "vendor"); err != nil {
		return nil, err
	}
	if _, err := gocmd(tmp, "build", "-mod=vendor", "./..."); err != nil {
		return nil, fmt.Errorf("the bundle does not build: %w", err)
	}

	var files []string
	err = filepath.WalkDir(tmp, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			rel, _ := filepath.Rel(tmp, path)
			files = append(files, filepath.ToSlash(rel))
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(files)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	stamp := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(tmp, filepath.FromSlash(f)))
		if err != nil {
			return nil, err
		}
		h := &zip.FileHeader{Name: f, Method: zip.Deflate, Modified: stamp}
		h.SetMode(0o644)
		w, err := zw.CreateHeader(h)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(data); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// trimmed checks that go mod tidy only left things out of the bundle's
// go.mod and go.sum: the go and toolchain directives are the module's, and
// every requirement and checksum is one of the module's, at the same
// version. So the functions build with the versions the tests ran with.
func trimmed(src, bundle string) error {
	full, err := readMod(src)
	if err != nil {
		return err
	}
	cut, err := readMod(bundle)
	if err != nil {
		return err
	}
	fullGo, fullTC := directives(full)
	cutGo, cutTC := directives(cut)
	if cutGo != fullGo || cutTC != fullTC {
		return fmt.Errorf("the bundle's go.mod says go %q, toolchain %q; go.mod says %q, %q", cutGo, cutTC, fullGo, fullTC)
	}
	want := map[string]string{}
	for _, r := range full.Require {
		want[r.Mod.Path] = r.Mod.Version
	}
	for _, r := range cut.Require {
		if want[r.Mod.Path] != r.Mod.Version {
			return fmt.Errorf("the bundle's go.mod requires %s, go.mod does not", r.Mod)
		}
	}
	fullSums, err := os.ReadFile(filepath.Join(src, "go.sum"))
	if err != nil {
		return err
	}
	cutSums, err := os.ReadFile(filepath.Join(bundle, "go.sum"))
	if err != nil {
		return err
	}
	have := strings.Split(string(fullSums), "\n")
	for _, l := range strings.Split(string(cutSums), "\n") {
		if l != "" && !slices.Contains(have, l) {
			return fmt.Errorf("the bundle's go.sum has %q, go.sum does not", l)
		}
	}
	return nil
}

func readMod(dir string) (*modfile.File, error) {
	name := filepath.Join(dir, "go.mod")
	data, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	return modfile.Parse(name, data, nil)
}

// directives returns the go and toolchain directives, "" where there is none.
func directives(f *modfile.File) (goVersion, toolchain string) {
	if f.Go != nil {
		goVersion = f.Go.Version
	}
	if f.Toolchain != nil {
		toolchain = f.Toolchain.Name
	}
	return goVersion, toolchain
}

func gocmd(dir string, args ...string) (string, error) {
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=", "GOWORK=off", "CGO_ENABLED=0")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("go %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return string(out), nil
}

func copyFile(from, to string) error {
	data, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	return os.WriteFile(to, data, 0o644)
}
