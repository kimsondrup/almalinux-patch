package ghtoken

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
)

// newKeySet returns go-oidc's RemoteKeySet for GitHub's token signing keys
// at url. It only ever fetches that URL. But it fetches it again for every
// token that does not verify with the keys it has, so on its own each
// forged token would make the signer call out. Its HTTP client therefore
// lets through one request to url per minute and nothing else (a redirect
// is another request, and refused). In between, a forged token fails at
// once; RemoteKeySet keeps the keys it has when a fetch fails.
func newKeySet(url string, now func() time.Time) oidc.KeySet {
	client := &http.Client{
		Timeout:   10 * time.Second,
		Transport: &onlyURL{url: url, every: time.Minute, now: now, next: http.DefaultTransport},
	}
	return oidc.NewRemoteKeySet(oidc.ClientContext(context.Background(), client), url)
}

// onlyURL lets GET url through at most once per every.
type onlyURL struct {
	url   string
	every time.Duration
	now   func() time.Time
	next  http.RoundTripper

	mu   sync.Mutex
	last time.Time
}

func (o *onlyURL) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodGet || req.URL.String() != o.url {
		return nil, fmt.Errorf("refusing %s %s: only GitHub's key set may be fetched", req.Method, req.URL)
	}
	o.mu.Lock()
	if !o.last.IsZero() && o.now().Sub(o.last) < o.every {
		o.mu.Unlock()
		return nil, errors.New("the token does not verify with GitHub's keys, which were fetched less than a minute ago")
	}
	o.last = o.now()
	o.mu.Unlock()
	return o.next.RoundTrip(req)
}
