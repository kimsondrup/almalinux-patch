package ghrelease

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func server(t *testing.T) (*Client, *[]string) {
	var paths []string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/o/r/git/matching-refs/tags/function-v", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[
			{"ref": "refs/tags/function-v1.0.0"},
			{"ref": "refs/tags/function-v1.10.2"},
			{"ref": "refs/tags/function-v1.2.0-rc1"},
			{"ref": "refs/tags/function-v01.0.0"},
			{"ref": "refs/tags/function-vfoo"},
			{"ref": "refs/tags/function-v2.0.0/../x"},
			{"ref": "refs/heads/function-v3.0.0"}
		]`))
	})
	mux.HandleFunc("GET /o/r/releases/download/function-v1.0.0/{name}", func(w http.ResponseWriter, r *http.Request) {
		switch r.PathValue("name") {
		case "small":
			w.Write([]byte("12345"))
		case "big":
			w.Write([]byte(strings.Repeat("x", 100)))
		default:
			http.NotFound(w, r)
		}
	})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if ua := r.Header.Get("User-Agent"); ua != "kmod-cachefiles-redeployer" {
			t.Errorf("User-Agent %q", ua)
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	return &Client{Repo: "o/r", API: s.URL, Download: s.URL, HTTP: s.Client()}, &paths
}

func TestVersions(t *testing.T) {
	c, _ := server(t)
	vs, err := c.Versions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(vs, []string{"1.0.0", "1.10.2"}) {
		t.Fatalf("versions %v", vs)
	}
}

func TestAsset(t *testing.T) {
	c, paths := server(t)
	ctx := context.Background()
	if data, err := c.Asset(ctx, "1.0.0", "small", 5); err != nil || string(data) != "12345" {
		t.Fatalf("%q, %v", data, err)
	}
	if _, err := c.Asset(ctx, "1.0.0", "big", 99); err == nil || !strings.Contains(err.Error(), "more than 99 bytes") {
		t.Fatalf("oversized asset: %v", err)
	}
	if _, err := c.Asset(ctx, "1.0.0", "missing", 99); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("missing asset: %v", err)
	}
	n := len(*paths)
	for _, bad := range [][2]string{
		{"1.0.0", "../../../evil"},
		{"1.0.0", `..\evil`},
		{"1.0.0/../2.0.0", "small"},
		{"v1.0.0", "small"},
		{"1.0.0-rc1", "small"},
	} {
		if _, err := c.Asset(ctx, bad[0], bad[1], 99); err == nil {
			t.Errorf("Asset(%q, %q) did not fail", bad[0], bad[1])
		}
	}
	if len(*paths) != n {
		t.Fatalf("invalid names reached the server: %v", (*paths)[n:])
	}
}
