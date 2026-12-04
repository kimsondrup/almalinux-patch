package pgp

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"

	"github.com/kimsondrup/almalinux-patch/signing/internal/testkeys"
)

var created = time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)

func TestSignAndVerify(t *testing.T) {
	s := testkeys.Signer("rpm")
	pub, err := NewPublicKey(s, created, Name, Comment)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := NewPublicKey(s, created, Name, Comment)
	if !bytes.Equal(pub, again) {
		t.Error("the public key is not reproducible")
	}
	if !strings.HasPrefix(string(pub), "-----BEGIN PGP PUBLIC KEY BLOCK-----") {
		t.Fatalf("not armored: %.40q", pub)
	}
	e, err := Load(pub, s)
	if err != nil {
		t.Fatal(err)
	}
	if !e.PrimaryKey.CreationTime.Equal(created) || e.PrimaryKey.Version != 4 {
		t.Fatalf("key: created %v, version %d", e.PrimaryKey.CreationTime, e.PrimaryKey.Version)
	}
	if _, ok := e.Identities[UserID]; !ok {
		t.Fatalf("user ID missing: %v", e.Identities)
	}

	msg := []byte("a package header")
	ring, _ := openpgp.ReadArmoredKeyRing(bytes.NewReader(pub))
	for _, armored := range []bool{false, true} {
		var sig bytes.Buffer
		if err := DetachSign(&sig, e, bytes.NewReader(msg), armored, created.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		check := openpgp.CheckDetachedSignature
		if armored {
			check = openpgp.CheckArmoredDetachedSignature
		}
		if _, err := check(ring, bytes.NewReader(msg), bytes.NewReader(sig.Bytes()), nil); err != nil {
			t.Fatalf("armored=%v: %v", armored, err)
		}
		if _, err := check(ring, bytes.NewReader([]byte("tampered")), bytes.NewReader(sig.Bytes()), nil); err == nil {
			t.Fatalf("armored=%v: tampered message verified", armored)
		}
	}
	id, err := KeyID(pub)
	if err != nil || len(id) != 16 {
		t.Fatalf("KeyID = %q, %v", id, err)
	}
}

func TestLoadRejectsOtherKey(t *testing.T) {
	pub, err := NewPublicKey(testkeys.Signer("rpm"), created, Name, Comment)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Load(pub, testkeys.Signer("module")); err == nil {
		t.Fatal("Load accepted a signer for another key")
	}
}
