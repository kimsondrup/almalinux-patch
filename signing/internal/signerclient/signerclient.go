// Package signerclient calls the signer function from a GitHub Actions job.
package signerclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/sethvargo/go-githubactions"

	"github.com/kimsondrup/almalinux-patch/signing/internal/ghtoken"
	"github.com/kimsondrup/almalinux-patch/signing/internal/remotekey"
	"github.com/kimsondrup/almalinux-patch/signing/internal/signapi"
)

// Client signs digests through the signer function at URL.
type Client struct {
	URL   string
	HTTP  *http.Client
	Token func(ctx context.Context, audience string) (string, error) // default Token
	// Retries after the first attempt, for network errors and 5xx answers
	// (a cold start, a Key Manager hiccup). 4xx answers are final.
	Retries int
	Backoff time.Duration
}

// New returns a Client for the signer at url.
func New(url string) *Client {
	return &Client{
		URL:     strings.TrimSuffix(url, "/"),
		HTTP:    &http.Client{Timeout: 60 * time.Second},
		Token:   Token,
		Retries: 3,
		Backoff: 3 * time.Second,
	}
}

// Token asks the GitHub Actions runtime for an OIDC token for audience.
// The job needs "permissions: id-token: write", which sets the variables
// the runtime is asked through.
func Token(ctx context.Context, audience string) (string, error) {
	token, err := githubactions.GetIDToken(ctx, audience)
	if err == nil && token == "" {
		err = errors.New("the runtime answered without a token")
	}
	if err != nil {
		return "", fmt.Errorf("no GitHub Actions OIDC token (the job needs 'permissions: id-token: write'): %w", err)
	}
	return token, nil
}

// SignFunc returns a remotekey.SignFunc that signs with key.
func (c *Client) SignFunc(key string) remotekey.SignFunc {
	return func(ctx context.Context, digest []byte) ([]byte, error) {
		token, err := c.Token(ctx, ghtoken.Audience)
		if err != nil {
			return nil, err
		}
		body, _ := json.Marshal(signapi.Request{Digest: digest})
		var lastErr error
		for attempt := 0; attempt <= c.Retries; attempt++ {
			if attempt > 0 {
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(c.Backoff * time.Duration(attempt)):
				}
			}
			sig, retry, err := c.try(ctx, key, token, body)
			if err == nil {
				return sig, nil
			}
			lastErr = err
			if !retry {
				break
			}
		}
		return nil, lastErr
	}
}

func (c *Client) try(ctx context.Context, key, token string, body []byte) (sig []byte, retry bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL+"/sign/"+key, bytes.NewReader(body))
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, true, fmt.Errorf("signer: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return nil, true, fmt.Errorf("signer: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		var e signapi.Error
		msg := strings.TrimSpace(string(data))
		if json.Unmarshal(data, &e) == nil && e.Error != "" {
			msg = e.Error
		}
		return nil, resp.StatusCode >= 500, fmt.Errorf("signer: %s: %s", resp.Status, msg)
	}
	var out signapi.Response
	if err := json.Unmarshal(data, &out); err != nil || out.Key != key || len(out.Signature) == 0 {
		return nil, false, fmt.Errorf("signer: unexpected answer for key %s: %s", key, data)
	}
	return out.Signature, false, nil
}
