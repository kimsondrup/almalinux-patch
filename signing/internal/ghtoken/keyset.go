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

// keyAge is how long keys fetched from GitHub verify tokens, so a key
// GitHub withdraws (one that leaked, say) stops verifying at most keyAge
// later.
const keyAge = 5 * time.Minute

// newKeySet returns GitHub's token signing keys at url, through go-oidc's
// RemoteKeySet. It only ever fetches that URL. But RemoteKeySet fetches it
// again for every token that does not verify with the keys it has, so on
// its own each forged token would make the function call out. Its HTTP
// client therefore lets through one request to url per minute and nothing
// else (a redirect is another request, and refused). In between, a forged
// token fails at once.
func newKeySet(url string, now func() time.Time) *keySet {
	limit := &onlyURL{url: url, every: time.Minute, now: now, next: http.DefaultTransport}
	client := &http.Client{Timeout: 10 * time.Second, Transport: limit}
	return &keySet{ctx: oidc.ClientContext(context.Background(), client), url: url, limit: limit, now: now}
}

// keySet replaces its RemoteKeySet, keys and all, once that is keyAge old:
// RemoteKeySet itself keeps every key it has fetched for as long as it
// lives. The new one fetches GitHub's keys for the next token, and if that
// fetch fails it has no keys and refuses every token until a fetch
// succeeds. So no key verifies a token more than keyAge after it was
// fetched.
type keySet struct {
	ctx   context.Context // carries the HTTP client
	url   string
	limit *onlyURL
	now   func() time.Time

	mu   sync.Mutex
	set  *oidc.RemoteKeySet
	made time.Time
}

func (k *keySet) VerifySignature(ctx context.Context, jwt string) ([]byte, error) {
	k.mu.Lock()
	if k.set == nil || k.now().Sub(k.made) >= keyAge {
		k.set = oidc.NewRemoteKeySet(k.ctx, k.url)
		k.made = k.now()
		// A forged token may have used this minute's fetch: without this
		// the new set would refuse every token until the minute is over.
		k.limit.allowNext()
	}
	set := k.set
	k.mu.Unlock()
	return set.VerifySignature(ctx, jwt)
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
		return nil, errors.New("the token does not verify with the keys at hand, and GitHub's were asked for less than a minute ago")
	}
	o.last = o.now()
	o.mu.Unlock()
	return o.next.RoundTrip(req)
}

// allowNext lets the next request through, however soon it comes.
func (o *onlyURL) allowNext() {
	o.mu.Lock()
	o.last = time.Time{}
	o.mu.Unlock()
}
