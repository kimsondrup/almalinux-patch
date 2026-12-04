package telemetry

import (
	"context"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/sdk/resource"
)

func TestResource(t *testing.T) {
	res, err := newResource(context.Background(), "kmod-cachefiles-signer", "1.2.3")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, kv := range res.Attributes() {
		got[string(kv.Key)] = kv.Value.Emit()
	}
	for k, want := range map[string]string{
		"service.name":            "kmod-cachefiles-signer",
		"service.version":         "1.2.3",
		"process.runtime.name":    "go",
		"process.runtime.version": runtime.Version(),
		"telemetry.sdk.language":  "go",
		// Sentry's environment
		"deployment.environment.name": "production",
	} {
		if got[k] != want {
			t.Errorf("%s = %q, want %q", k, got[k], want)
		}
	}
}

// TestSemconvIsTheSDKs checks that this module names attributes from the
// semantic conventions of the version the OpenTelemetry SDK uses. Renovate
// updates the SDK but not the version in a semconv import path, so its
// update fails here until the imports are moved.
func TestSemconvIsTheSDKs(t *testing.T) {
	version, ok := strings.CutPrefix(resource.Default().SchemaURL(), "https://opentelemetry.io/schemas/")
	if !ok {
		t.Fatalf("the SDK's schema URL %q", resource.Default().SchemaURL())
	}
	want := "go.opentelemetry.io/otel/semconv/v" + version
	imports := 0
	err := filepath.WalkDir("../..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if strings.HasPrefix(p, "go.opentelemetry.io/otel/semconv/") {
				imports++
				if p != want {
					t.Errorf("%s imports %s; the SDK uses %s", path, p, want)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if imports == 0 {
		t.Fatal("found no semconv import: is the walk in the module?")
	}
}
