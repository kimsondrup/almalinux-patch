package ghtoken

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-jose/go-jose/v4"
)

var now = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

func token(t *testing.T, key *rsa.PrivateKey, alg jose.SignatureAlgorithm, claims map[string]any) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: alg, Key: key}, nil)
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(claims)
	jws, err := signer.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	s, err := jws.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func claims(mod func(map[string]any)) map[string]any {
	c := map[string]any{
		"iss":           Issuer,
		"aud":           Audience,
		"iat":           now.Add(-time.Minute).Unix(),
		"nbf":           now.Add(-time.Minute).Unix(),
		"exp":           now.Add(4 * time.Minute).Unix(),
		"sub":           "repo:kimsondrup/almalinux-patch:ref:refs/heads/main",
		"repository":    "kimsondrup/almalinux-patch",
		"repository_id": "1482236917",
		"environment":   "publish",
	}
	if mod != nil {
		mod(c)
	}
	return c
}

func TestVerify(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	v := NewVerifier(Audience, &oidc.StaticKeySet{PublicKeys: []crypto.PublicKey{key.Public()}}, func() time.Time { return now })
	ctx := context.Background()

	c, err := v.Verify(ctx, token(t, key, jose.RS256, claims(nil)))
	if err != nil {
		t.Fatalf("valid token: %v", err)
	}
	if c.RepositoryID != "1482236917" || c.Environment != "publish" || c.Repository != "kimsondrup/almalinux-patch" {
		t.Fatalf("claims not read: %+v", c)
	}

	bad := map[string]string{
		"other key":      token(t, other, jose.RS256, claims(nil)),
		"other issuer":   token(t, key, jose.RS256, claims(func(c map[string]any) { c["iss"] = "https://evil.example" })),
		"other audience": token(t, key, jose.RS256, claims(func(c map[string]any) { c["aud"] = "sts.amazonaws.com" })),
		"expired":        token(t, key, jose.RS256, claims(func(c map[string]any) { c["exp"] = now.Add(-time.Second).Unix() })),
		"not yet valid":  token(t, key, jose.RS256, claims(func(c map[string]any) { c["nbf"] = now.Add(time.Hour).Unix() })),
		"RS512":          token(t, key, jose.RS512, claims(nil)),
		"PS256":          token(t, key, jose.PS256, claims(nil)),
		"garbage":        "not.a.token",
		"empty":          "",
	}
	for name, tok := range bad {
		if _, err := v.Verify(ctx, tok); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	// "alg": "none" with the signature stripped
	parts := strings.Split(token(t, key, jose.RS256, claims(nil)), ".")
	none := "eyJhbGciOiJub25lIn0." + parts[1] + "."
	if _, err := v.Verify(ctx, none); err == nil {
		t.Error("alg none: accepted")
	}
}

func TestKeySetFetchesRarely(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	forger, _ := rsa.GenerateKey(rand.Reader, 2048)
	fetches := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetches++
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig"}}})
	}))
	defer srv.Close()

	clock := now
	v := NewVerifier(Audience, newKeySet(srv.URL, func() time.Time { return clock }), func() time.Time { return clock })
	ctx := context.Background()

	if _, err := v.Verify(ctx, token(t, key, jose.RS256, claims(nil))); err != nil || fetches != 1 {
		t.Fatalf("first token: err %v, %d fetches", err, fetches)
	}
	if _, err := v.Verify(ctx, token(t, key, jose.RS256, claims(nil))); err != nil || fetches != 1 {
		t.Fatalf("second token: err %v, %d fetches", err, fetches)
	}
	for range 100 {
		if _, err := v.Verify(ctx, token(t, forger, jose.RS256, claims(nil))); err == nil {
			t.Fatal("forged token accepted")
		}
	}
	if fetches != 1 {
		t.Fatalf("forged tokens made %d fetches, want none after the first", fetches-1)
	}
	clock = clock.Add(2 * time.Minute)
	if _, err := v.Verify(ctx, token(t, forger, jose.RS256, claims(func(c map[string]any) { c["exp"] = clock.Add(time.Minute).Unix() }))); err == nil {
		t.Fatal("forged token accepted")
	}
	if fetches != 2 {
		t.Fatalf("after the cooldown: %d fetches, want 2", fetches)
	}
}

// jwksServer serves the public halves of *published as GitHub's key set,
// or 503 while *down, and counts the requests.
func jwksServer(t *testing.T, published *[]*rsa.PrivateKey, down *bool) (url string, fetches *int) {
	fetches = new(int)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*fetches++
		if *down {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		var set jose.JSONWebKeySet
		for _, k := range *published {
			set.Keys = append(set.Keys, jose.JSONWebKey{Key: &k.PublicKey, Algorithm: "RS256", Use: "sig"})
		}
		_ = json.NewEncoder(w).Encode(set)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, fetches
}

// fetchUntil makes a request that is to fetch GitHub's keys again until the
// key server has counted want fetches, for at most a second. RemoteKeySet
// hands the keys of a fetch to the requests waiting for it before its
// goroutine clears the fetch, so a request arriving in between takes those
// keys and fetches nothing (go-oidc's keysFromRemote). The test then goes
// on with a fetch fewer than it counts, which a slow runner shows.
func fetchUntil(t *testing.T, fetches *int, want int, request func()) {
	t.Helper()
	for deadline := time.Now().Add(time.Second); *fetches < want; {
		if time.Now().After(deadline) {
			t.Fatalf("%d fetches after a second of requests, want %d", *fetches, want)
		}
		request()
	}
}

// TestOldKeysExpire checks that a key stops verifying tokens once the key
// set that fetched it is keyAge old: when GitHub no longer publishes it,
// and also when GitHub's keys cannot be fetched then. A forged token just
// before, which fetches the keys again, cannot keep the fresh ones from
// being fetched.
func TestOldKeysExpire(t *testing.T) {
	old, _ := rsa.GenerateKey(rand.Reader, 2048)
	current, _ := rsa.GenerateKey(rand.Reader, 2048)
	forger, _ := rsa.GenerateKey(rand.Reader, 2048)
	ctx := context.Background()

	for _, tt := range []struct {
		name string
		// before keyAge is up, GitHub's key set becomes this, or goes down
		then []*rsa.PrivateKey
		down bool
		// a forged token arrives half a minute before keyAge is up
		forged bool
		// at keyAge: whether a token of old and one of current verify, and
		// the fetches by then
		oldOK, currentOK bool
		fetches          int
	}{
		{"withdrawn", []*rsa.PrivateKey{current}, false, false, false, true, 2},
		{"key set down", nil, true, false, false, false, 2},
		{"still published, forged token before", []*rsa.PrivateKey{old}, false, true, true, false, 3},
	} {
		t.Run(tt.name, func(t *testing.T) {
			published, down := []*rsa.PrivateKey{old}, false
			url, fetches := jwksServer(t, &published, &down)
			clock := now
			v := NewVerifier(Audience, newKeySet(url, func() time.Time { return clock }), func() time.Time { return clock })
			verify := func(k *rsa.PrivateKey) error {
				_, err := v.Verify(ctx, token(t, k, jose.RS256, claims(func(c map[string]any) {
					c["iat"], c["nbf"], c["exp"] = clock.Add(-time.Minute).Unix(), clock.Add(-time.Minute).Unix(), clock.Add(4*time.Minute).Unix()
				})))
				return err
			}

			if err := verify(old); err != nil {
				t.Fatalf("first token: %v", err)
			}
			published, down = tt.then, tt.down
			if tt.forged {
				clock = now.Add(keyAge - 30*time.Second)
				fetchUntil(t, fetches, 2, func() {
					if verify(forger) == nil {
						t.Fatal("forged token accepted")
					}
				})
			}
			clock = now.Add(keyAge - time.Second)
			if err := verify(old); err != nil {
				t.Fatalf("a second before keyAge: %v; the key is to be trusted until then", err)
			}

			clock = now.Add(keyAge)
			if err := verify(old); (err == nil) != tt.oldOK {
				t.Errorf("at keyAge, a token of the old key: err = %v, want verified %v", err, tt.oldOK)
			}
			if err := verify(current); (err == nil) != tt.currentOK {
				t.Errorf("at keyAge, a token of the current key: err = %v, want verified %v", err, tt.currentOK)
			}
			if *fetches != tt.fetches {
				t.Errorf("%d fetches, want %d", *fetches, tt.fetches)
			}
		})
	}
}

// TestOldSetCannotTakeTheNewFetch checks that a request still on the key
// set that was just replaced cannot use up the new set's first fetch, which
// would leave the new set refusing every token until the minute is over.
// The steps are those of requests racing at the replacement, in the order
// that loses: the replacement, by a token that fails before any fetch; the
// fetch of a request that took the old set before it; then the first token
// on the new set.
func TestOldSetCannotTakeTheNewFetch(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	forger, _ := rsa.GenerateKey(rand.Reader, 2048)
	published, down := []*rsa.PrivateKey{key}, false
	url, fetches := jwksServer(t, &published, &down)
	clock := now
	ks := newKeySet(url, func() time.Time { return clock })
	v := NewVerifier(Audience, ks, func() time.Time { return clock })
	ctx := context.Background()
	at := func(k *rsa.PrivateKey) string {
		return token(t, k, jose.RS256, claims(func(c map[string]any) {
			c["iat"], c["nbf"], c["exp"] = clock.Add(-time.Minute).Unix(), clock.Add(-time.Minute).Unix(), clock.Add(4*time.Minute).Unix()
		}))
	}

	if _, err := v.Verify(ctx, at(key)); err != nil {
		t.Fatalf("first token: %v", err)
	}
	old := ks.set
	clock = now.Add(keyAge)
	if _, err := ks.VerifySignature(ctx, "not.a.token"); err == nil {
		t.Fatal("a malformed token verified")
	}
	if ks.set == old {
		t.Fatal("the key set was not replaced; the test proves nothing")
	}
	fetchUntil(t, fetches, 2, func() {
		if _, err := old.VerifySignature(ctx, at(forger)); err == nil {
			t.Fatal("forged token accepted")
		}
	})
	if _, err := v.Verify(ctx, at(key)); err != nil {
		t.Errorf("the first token on the new key set: %v", err)
	}
	if *fetches != 3 {
		t.Errorf("%d fetches, want 3: the first, the old set's, the new set's", *fetches)
	}
}

// TestTokenChoosesNoURL sends tokens that point at another server in every
// way a JWT can: the jku and x5u headers, the issuer, distributed claims and
// a jwks_uri claim. None may make the verifier contact that server, whether
// the token is forged or signed with GitHub's key. Only the fixed key set
// URL is ever fetched, and a redirect from it is not followed.
func TestTokenChoosesNoURL(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	forger, _ := rsa.GenerateKey(rand.Reader, 2048)

	var evilHits []string
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		evilHits = append(evilHits, r.URL.Path)
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &forger.PublicKey, Use: "sig"}}})
	}))
	defer evil.Close()
	var jwksHits []string
	jwks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		jwksHits = append(jwksHits, r.URL.Path)
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, evil.URL+"/jwks", http.StatusFound)
			return
		}
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "github", Use: "sig"}}})
	}))
	defer jwks.Close()

	sign := func(k *rsa.PrivateKey, kid string, c map[string]any) string {
		signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: k}, &jose.SignerOptions{
			ExtraHeaders: map[jose.HeaderKey]any{"jku": evil.URL + "/jwks", "x5u": evil.URL + "/cert.pem", "kid": kid},
		})
		if err != nil {
			t.Fatal(err)
		}
		payload, _ := json.Marshal(c)
		jws, err := signer.Sign(payload)
		if err != nil {
			t.Fatal(err)
		}
		s, _ := jws.CompactSerialize()
		return s
	}
	pointing := func(c map[string]any) {
		c["_claim_names"] = map[string]string{"repository": "src1"}
		c["_claim_sources"] = map[string]any{"src1": map[string]string{"endpoint": evil.URL + "/claims", "access_token": "x"}}
		c["jwks_uri"] = evil.URL + "/jwks"
	}
	clock := now
	v := NewVerifier(Audience, newKeySet(jwks.URL+"/jwks", func() time.Time { return clock }), func() time.Time { return clock })
	ctx := context.Background()

	// claims valid at the current clock, pointing elsewhere
	current := func(mod func(map[string]any)) map[string]any {
		return claims(func(c map[string]any) {
			c["iat"], c["nbf"], c["exp"] = clock.Add(-time.Minute).Unix(), clock.Add(-time.Minute).Unix(), clock.Add(4*time.Minute).Unix()
			pointing(c)
			if mod != nil {
				mod(c)
			}
		})
	}
	evilIssuer := func(c map[string]any) { c["iss"] = evil.URL }
	for _, tc := range []struct {
		name string
		key  *rsa.PrivateKey
		kid  string
		mod  func(map[string]any)
		ok   bool
	}{
		{"forged, pointing elsewhere", forger, "github", nil, false},
		{"forged, issuer elsewhere", forger, "github", evilIssuer, false},
		{"GitHub's key, issuer elsewhere", key, "github", evilIssuer, false},
		{"GitHub's key, key ID a path", key, "../../evil", nil, false},
		// Valid: the extra headers and claims are ignored, not followed.
		{"GitHub's key, pointing elsewhere", key, "github", nil, true},
	} {
		clock = clock.Add(2 * time.Minute) // past the refetch limit every time
		_, err := v.Verify(ctx, sign(tc.key, tc.kid, current(tc.mod)))
		if (err == nil) != tc.ok {
			t.Errorf("%s: err = %v", tc.name, err)
		}
	}
	if len(evilHits) != 0 {
		t.Fatalf("the verifier contacted the token's server: %v", evilHits)
	}
	for _, p := range jwksHits {
		if p != "/jwks" {
			t.Fatalf("fetched %s, not the fixed key set URL", p)
		}
	}
	if len(jwksHits) == 0 {
		t.Fatal("the key set was never fetched; the test proves nothing")
	}

	// A redirect from the key set URL is not followed.
	clock = clock.Add(2 * time.Minute)
	rv := NewVerifier(Audience, newKeySet(jwks.URL+"/redirect", func() time.Time { return clock }), func() time.Time { return clock })
	if _, err := rv.Verify(ctx, sign(forger, "github", current(nil))); err == nil {
		t.Fatal("a token verified with keys from a redirect")
	}
	if len(evilHits) != 0 {
		t.Fatalf("followed the key set URL's redirect to %v", evilHits)
	}
}

// TestOnlyURL checks the key set's HTTP transport by itself: it lets only
// GET of its URL through, so even a future go-oidc that tried to fetch
// something else (after the once-a-minute limit) would be refused.
func TestOnlyURL(t *testing.T) {
	var hits []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, r.Method+" "+r.URL.Path)
	}))
	defer srv.Close()
	clock := now
	o := &onlyURL{url: srv.URL + "/jwks", every: time.Minute, now: func() time.Time { return clock }, next: srv.Client().Transport}
	client := &http.Client{Transport: o}

	for _, bad := range []struct{ method, url string }{
		{"GET", srv.URL + "/other"},
		{"GET", srv.URL + "/jwks?x=1"},
		{"POST", srv.URL + "/jwks"},
		{"GET", "http://token.actions.githubusercontent.com.evil.example/jwks"},
	} {
		clock = clock.Add(2 * time.Minute)
		req, _ := http.NewRequest(bad.method, bad.url, nil)
		if resp, err := client.Do(req); err == nil {
			resp.Body.Close()
			t.Errorf("%s %s went through", bad.method, bad.url)
		}
	}
	clock = clock.Add(2 * time.Minute)
	resp, err := client.Get(srv.URL + "/jwks")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if _, err := client.Get(srv.URL + "/jwks"); err == nil {
		t.Error("a second fetch within a minute went through")
	}
	if len(hits) != 1 || hits[0] != "GET /jwks" {
		t.Fatalf("server saw %v, want only one GET /jwks", hits)
	}
}

// TestCheckRunID checks that the job's ID is read whether GitHub sends it as
// a string or a number.
func TestCheckRunID(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	v := NewVerifier(Audience, &oidc.StaticKeySet{PublicKeys: []crypto.PublicKey{key.Public()}}, func() time.Time { return now })
	for _, id := range []any{"145226687303", 145226687303} {
		c, err := v.Verify(context.Background(), token(t, key, jose.RS256, claims(func(c map[string]any) { c["check_run_id"] = id })))
		if err != nil {
			t.Fatalf("check_run_id %#v: %v", id, err)
		}
		if c.CheckRunID.String() != "145226687303" {
			t.Errorf("check_run_id %#v read as %q", id, c.CheckRunID)
		}
	}
}
