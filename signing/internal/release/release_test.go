package release

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/kimsondrup/almalinux-patch/signing/internal/testkeys"
)

func manifest(zip []byte) *Manifest {
	sum := sha256.Sum256(zip)
	return &Manifest{
		Version: "1.2.3",
		Commit:  strings.Repeat("0123456789abcdef", 4),
		Runtime: "go126",
		Zip:     File{Name: "signing-functions-1.2.3.zip", Size: int64(len(zip)), SHA256: hex.EncodeToString(sum[:])},
	}
}

func TestSignVerify(t *testing.T) {
	zip := []byte("PK zip")
	data, err := manifest(zip).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	s := testkeys.Signer("function-release")
	sig, err := Sign(data, s)
	if err != nil {
		t.Fatal(err)
	}
	pub := &testkeys.Key("function-release").PublicKey
	m, err := Verify(pub, data, sig)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.CheckZip(zip); err != nil {
		t.Fatal(err)
	}
	if err := m.CheckZip([]byte("PK zap")); err == nil {
		t.Fatal("other zip accepted")
	}
	if _, err := Verify(pub, bytes.Replace(data, []byte("1.2.3"), []byte("9.2.3"), 1), sig); err == nil {
		t.Fatal("tampered manifest accepted")
	}
	if _, err := Verify(&testkeys.Key("rpm").PublicKey, data, sig); err == nil {
		t.Fatal("manifest accepted with another key")
	}
	// A correctly signed manifest with an unknown field is refused too.
	odd := append(bytes.TrimSuffix(bytes.TrimSpace(data), []byte("}")), []byte(`,"extra":1}`)...)
	oddSig, _ := Sign(odd, s)
	if _, err := Verify(pub, odd, oddSig); err == nil {
		t.Fatal("unknown field accepted")
	}
}

func TestValidate(t *testing.T) {
	for name, mod := range map[string]func(*Manifest){
		"pre-release":   func(m *Manifest) { m.Version = "1.2.3-rc1" },
		"v prefix":      func(m *Manifest) { m.Version = "v1.2.3" },
		"short version": func(m *Manifest) { m.Version = "1.2" },
		"node runtime":  func(m *Manifest) { m.Runtime = "node24" },
		"zip path":      func(m *Manifest) { m.Zip.Name = "../signing-functions-1.zip" },
		"short commit":  func(m *Manifest) { m.Commit = "0123456" },
		"huge zip":      func(m *Manifest) { m.Zip.Size = MaxZipSize + 1 },
		"bad sha256":    func(m *Manifest) { m.Zip.SHA256 = "x" },
	} {
		m := manifest([]byte("zip"))
		mod(m)
		if err := m.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestValidateCommit checks the commit IDs a manifest takes: SHA-1's, and
// SHA-256's, which this repository's are.
func TestValidateCommit(t *testing.T) {
	for commit, ok := range map[string]bool{
		strings.Repeat("a", 40): true,
		strings.Repeat("a", 64): true,
		strings.Repeat("a", 41): false,
		strings.Repeat("a", 63): false,
		strings.Repeat("A", 64): false,
	} {
		m := manifest([]byte("zip"))
		m.Commit = commit
		if err := m.Validate(); (err == nil) != ok {
			t.Errorf("commit %q (%d characters): error %v, want accepted = %v", commit, len(commit), err, ok)
		}
	}
}

func TestCompare(t *testing.T) {
	for _, tt := range []struct {
		a, b string
		want int
	}{
		{"1.2.3", "1.2.4", -1}, {"1.10.0", "1.9.9", 1}, {"2.0.0", "2.0.0", 0},
		{"1.0.0", "", 1}, {"", "0.0.1", -1}, {"0.0.0-local", "0.0.1", -1},
	} {
		if got := Compare(tt.a, tt.b); got != tt.want {
			t.Errorf("Compare(%q, %q) = %d, want %d", tt.a, tt.b, got, tt.want)
		}
	}
}
