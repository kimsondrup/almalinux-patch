package redeployer

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"strings"
	"testing"

	"github.com/kimsondrup/almalinux-patch/signing/internal/testkeys"
)

// TestReleaseKey checks that the redeployer starts on the variable setup
// writes now, RELEASE_PUBLIC_KEY, and prefers the one it is to write,
// FUNCTION_RELEASE_PUBLIC_KEY.
func TestReleaseKey(t *testing.T) {
	encode := func(k *rsa.PublicKey) string {
		der, err := x509.MarshalPKIXPublicKey(k)
		if err != nil {
			t.Fatal(err)
		}
		return base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	}
	current, former := &testkeys.Key("function-release").PublicKey, &testkeys.Key("release").PublicKey
	which := func(k *rsa.PublicKey) string {
		switch {
		case k.Equal(current):
			return "the key in FUNCTION_RELEASE_PUBLIC_KEY"
		case k.Equal(former):
			return "the key in RELEASE_PUBLIC_KEY"
		}
		return "another key"
	}
	for _, tt := range []struct {
		name, current, former string
		want                  *rsa.PublicKey
		wantErr               string
	}{
		{name: "new name", current: encode(current), want: current},
		{name: "former name only", former: encode(former), want: former},
		{name: "both, the new name wins", current: encode(current), former: encode(former), want: current},
		{name: "neither", wantErr: "FUNCTION_RELEASE_PUBLIC_KEY: "},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("FUNCTION_RELEASE_PUBLIC_KEY", tt.current)
			t.Setenv("RELEASE_PUBLIC_KEY", tt.former)
			got, err := releaseKey()
			if tt.wantErr != "" {
				if err == nil || !strings.HasPrefix(err.Error(), tt.wantErr) {
					t.Fatalf("got %v, %v; want an error starting %q", got, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !got.Equal(tt.want) {
				t.Fatalf("got %s, want %s", which(got), which(tt.want))
			}
		})
	}
}
