package scwclient

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	function "github.com/scaleway/scaleway-sdk-go/api/function/v1beta1"
	"github.com/scaleway/scaleway-sdk-go/logger"
	"github.com/scaleway/scaleway-sdk-go/scw"
)

// TestNew sends a function's secret variable through a client in debug mode,
// as SCW_DEBUG sets it, once made by scw.NewClient and once by New, and
// reads what the SDK wrote to stderr.
func TestNew(t *testing.T) {
	const secret = "4f0c1b6e-secret-must-not-be-printed"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"fn"}`)
	}))
	defer srv.Close()

	stderr := func(t *testing.T, newClient func(...scw.ClientOption) (*scw.Client, error)) string {
		t.Helper()
		f, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
		if err != nil {
			t.Fatal(err)
		}
		saved := os.Stderr
		os.Stderr = f
		log.SetOutput(f) // where quiet writes
		defer func() { os.Stderr = saved; log.SetOutput(saved) }()
		logger.SetLogger(logger.DefaultLogger)
		logger.EnableDebugMode() // writes to os.Stderr as it is now

		c, err := newClient(
			scw.WithAPIURL(srv.URL),
			scw.WithHTTPClient(&http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone()}),
			scw.WithAuth("SCWXXXXXXXXXXXXXXXXX", "11111111-1111-1111-1111-111111111111"),
			scw.WithDefaultRegion(scw.RegionFrPar),
		)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := function.NewAPI(c).UpdateFunction(&function.UpdateFunctionRequest{
			FunctionID:                 "fn",
			SecretEnvironmentVariables: []*function.Secret{{Key: "API_SECRET_KEY", Value: scw.StringPtr(secret)}},
		}); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(f.Name())
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	// Without this, the second half would pass whatever New did.
	if out := stderr(t, scw.NewClient); !strings.Contains(out, secret) {
		t.Fatalf("the SDK in debug mode no longer prints request bodies, so this test proves nothing; it wrote:\n%s", out)
	}
	if out := stderr(t, New); strings.Contains(out, secret) {
		t.Errorf("a client made by New printed the secret:\n%s", out)
	}
}

// TestOnlyNew fails for any call of scw.NewClient in the module outside
// this package, which would make a client that SCW_DEBUG can make print
// secrets.
func TestOnlyNew(t *testing.T) {
	const scwPath = "github.com/scaleway/scaleway-sdk-go/scw"
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || filepath.Dir(path) == filepath.Join(root, "internal", "scwclient") {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		name := ""
		for _, imp := range f.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p == scwPath {
				name = "scw"
				if imp.Name != nil {
					name = imp.Name.Name
				}
			}
		}
		if name == "" {
			return nil
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "NewClient" {
				if x, ok := sel.X.(*ast.Ident); ok && x.Name == name {
					t.Errorf("%s calls scw.NewClient: make the client with scwclient.New", path)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
