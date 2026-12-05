package redeployer

import (
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"strings"
	"testing"

	"github.com/kimsondrup/almalinux-patch/signing/internal/testkeys"
)

// TestReleaseKey checks that the redeployer reads the function release key
// from ReleaseKeyVar, the variable setup writes it to, and does not start
// without it.
func TestReleaseKey(t *testing.T) {
	want := &testkeys.Key("function-release").PublicKey
	der, err := x509.MarshalPKIXPublicKey(want)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(ReleaseKeyVar, base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})))
	got, err := releaseKey()
	if err != nil {
		t.Fatal(err)
	}
	if !got.Equal(want) {
		t.Fatal("got another key than the one in ReleaseKeyVar")
	}
	t.Setenv(ReleaseKeyVar, "")
	if _, err := releaseKey(); err == nil || !strings.HasPrefix(err.Error(), "FUNCTION_RELEASE_PUBLIC_KEY: ") {
		t.Fatalf("without the variable: %v, want an error naming FUNCTION_RELEASE_PUBLIC_KEY", err)
	}
}
