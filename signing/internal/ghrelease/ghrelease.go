// Package ghrelease finds and downloads releases of the signing functions
// from GitHub, without credentials. Nothing it returns is trusted: the
// redeployer checks the manifest signature and the zip's hash.
package ghrelease

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/kimsondrup/almalinux-patch/signing/internal/release"
)

// Repository holds the releases.
const Repository = "kimsondrup/almalinux-patch"

// Client reads releases of Repo.
type Client struct {
	Repo     string
	API      string // https://api.github.com
	Download string // https://github.com
	HTTP     *http.Client
}

// New returns a Client for Repository.
func New() *Client {
	return &Client{
		Repo:     Repository,
		API:      "https://api.github.com",
		Download: "https://github.com",
		HTTP:     &http.Client{Timeout: 2 * time.Minute},
	}
}

// Versions lists the release versions, from the tags that start with
// release.TagPrefix. One API call, well inside the unauthenticated rate
// limit.
func (c *Client) Versions(ctx context.Context) ([]string, error) {
	url := fmt.Sprintf("%s/repos/%s/git/matching-refs/tags/%s", c.API, c.Repo, release.TagPrefix)
	data, err := c.get(ctx, url, 4<<20, "application/vnd.github+json")
	if err != nil {
		return nil, err
	}
	var refs []struct {
		Ref string `json:"ref"`
	}
	if err := json.Unmarshal(data, &refs); err != nil {
		return nil, fmt.Errorf("tags: %w", err)
	}
	var versions []string
	for _, r := range refs {
		v, ok := strings.CutPrefix(r.Ref, "refs/tags/"+release.TagPrefix)
		if ok && release.ValidVersion(v) {
			versions = append(versions, v)
		}
	}
	return versions, nil
}

// Asset downloads the release asset name of version, at most max bytes.
func (c *Client) Asset(ctx context.Context, version, name string, max int64) ([]byte, error) {
	if !release.ValidVersion(version) || strings.ContainsAny(name, "/\\") {
		return nil, fmt.Errorf("asset %q of %q: invalid name", name, version)
	}
	url := fmt.Sprintf("%s/%s/releases/download/%s%s/%s", c.Download, c.Repo, release.TagPrefix, version, name)
	return c.get(ctx, url, max, "application/octet-stream")
}

func (c *Client) get(ctx context.Context, url string, max int64, accept string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "kmod-cachefiles-redeployer")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", url, err)
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("GET %s: more than %d bytes", url, max)
	}
	return data, nil
}
