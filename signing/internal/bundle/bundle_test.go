package bundle

import (
	"archive/zip"
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRuntime(t *testing.T) {
	for gomod, want := range map[string]struct{ runtime, err string }{
		`module m

go 1.26.0
`: {runtime: "go126"},
		`module m

go 1.25.0
`: {runtime: "go125"},
		`module m

go 1.25
`: {err: "says go 1.25; it must be 1.N.0"},
		`module m

go 1.26.2
`: {err: "says go 1.26.2; it must be 1.N.0"},
		`module m

go 1.26rc1
`: {err: "says go 1.26rc1; it must be 1.N.0"},
		`module m

go 1.99.0
`: {err: "says go 1.99.0, but Scaleway runtimes known here are"},
		"module m\n\ngo 1.26.0\n\ntoolchain go1.27.3": {err: "has a toolchain directive (go1.27.3)"},
		"module m\n": {err: "has no go directive"},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(gomod), 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := Runtime(dir)
		if want.err != "" {
			if err == nil || !strings.Contains(err.Error(), want.err) {
				t.Errorf("%q: got %s, %v; want an error naming %q", gomod, got, err, want.err)
			}
		} else if got != want.runtime || err != nil {
			t.Errorf("%q: got %s, %v; want %s", gomod, got, err, want.runtime)
		}
	}
}

// TestModuleRuntime checks this module's own go.mod, so a change to the go
// directive that Scaleway cannot build fails CI rather than a deploy.
func TestModuleRuntime(t *testing.T) {
	if _, err := Runtime("../.."); err != nil {
		t.Fatal(err)
	}
}

// TestZip builds the real bundle: it needs the module cache (go mod
// download).
func TestZip(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the bundle")
	}
	t.Setenv("TMPDIR", t.TempDir()) // where Zip works
	a, err := Zip("../..")
	if err != nil {
		t.Fatal(err)
	}
	b, err := Zip("../..")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("two builds of the same source differ")
	}
	r, err := zip.NewReader(bytes.NewReader(a), int64(len(a)))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range r.File {
		names = append(names, f.Name)
		if strings.HasSuffix(f.Name, "_test.go") {
			t.Errorf("test file %s in the bundle", f.Name)
		}
	}
	for _, want := range []string{"go.mod", "go.sum", "vendor/modules.txt", "signer/handler.go", "redeployer/handler.go"} {
		if !slices.Contains(names, want) {
			t.Errorf("%s missing from the bundle", want)
		}
	}
	// Only what the functions run: no signing-key code, no admin code.
	for _, n := range names {
		for _, banned := range []string{"internal/setup/", "internal/pgp/", "internal/modsign/", "internal/testkeys/", "cmd/"} {
			if strings.HasPrefix(n, banned) {
				t.Errorf("%s in the bundle", n)
			}
		}
	}

	// Modules only kmod-sign and signing-admin use are not in the bundle's
	// go.mod or go.sum, so their updates make no function release.
	full, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"golang.org/x/term", "github.com/ProtonMail/go-crypto", "github.com/smallstep/pkcs7", "github.com/sethvargo/go-githubactions"} {
		if !strings.Contains(string(full), m+" ") {
			t.Fatalf("%s is no longer in go.mod: name another module only the tools use", m)
		}
		for _, f := range []string{"go.mod", "go.sum", "vendor/modules.txt"} {
			data, err := fs.ReadFile(r, f)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), m+" ") {
				t.Errorf("the bundle's %s has %s, which only the tools use", f, m)
			}
		}
	}
}

func TestTrimmed(t *testing.T) {
	const (
		mod = "module m\n\ngo 1.26.0\n\nrequire (\n\ta.example/x v1.0.0\n\tb.example/y v1.1.0 // indirect\n)\n"
		sum = `a.example/x v1.0.0 h1:AAA=
a.example/x v1.0.0/go.mod h1:BBB=
b.example/y v1.1.0 h1:CCC=
b.example/y v1.1.0/go.mod h1:DDD=
`
	)
	src := t.TempDir()
	write(t, src, mod, sum)
	for name, c := range map[string]struct {
		mod, sum string
		ok       bool
	}{
		"unchanged": {mod, sum, true},
		"one module left out": {`module m

go 1.26.0

require a.example/x v1.0.0
`, `a.example/x v1.0.0 h1:AAA=
a.example/x v1.0.0/go.mod h1:BBB=
`, true},
		"another version": {`module m

go 1.26.0

require a.example/x v1.0.1
`, sum, false},
		"another module":   {mod + "require c.example/z v1.0.0\n", sum, false},
		"another go":       {strings.Replace(mod, "go 1.26.0", "go 1.27.0", 1), sum, false},
		"a toolchain":      {mod + "\ntoolchain go1.26.3\n", sum, false},
		"another checksum": {mod, strings.Replace(sum, "h1:AAA=", "h1:EEE=", 1), false},
		"a new checksum":   {mod, sum + "c.example/z v1.0.0/go.mod h1:FFF=\n", false},
	} {
		dir := t.TempDir()
		write(t, dir, c.mod, c.sum)
		err := trimmed(src, dir)
		if c.ok && err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if !c.ok && err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func write(t *testing.T, dir, mod, sum string) {
	t.Helper()
	for name, data := range map[string]string{"go.mod": mod, "go.sum": sum} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
