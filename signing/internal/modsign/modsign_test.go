package modsign

import (
	"bytes"
	"crypto/x509"
	"encoding/asn1"
	"encoding/binary"
	"strings"
	"testing"
	"time"

	"github.com/smallstep/pkcs7"

	"github.com/kimsondrup/almalinux-patch/signing/internal/testkeys"
)

var created = time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)

func cert(t *testing.T, name string) *x509.Certificate {
	t.Helper()
	der, err := NewCertificate(testkeys.Signer(name), created, Subject)
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCertificate(t *testing.T) {
	s := testkeys.Signer("module")
	a, _ := NewCertificate(s, created, Subject)
	b, _ := NewCertificate(s, created, Subject)
	if !bytes.Equal(a, b) {
		t.Error("the certificate is not reproducible")
	}
	c := cert(t, "module")
	// Not a CA, so CheckSignatureFrom would refuse; check the self-signature directly.
	if err := c.CheckSignature(c.SignatureAlgorithm, c.RawTBSCertificate, c.Signature); err != nil {
		t.Fatalf("not self-signed: %v", err)
	}
	if c.IsCA || c.KeyUsage != x509.KeyUsageDigitalSignature || len(c.ExtKeyUsage) != 1 || c.ExtKeyUsage[0] != x509.ExtKeyUsageCodeSigning {
		t.Fatalf("extensions: CA %v, usage %v, ext %v", c.IsCA, c.KeyUsage, c.ExtKeyUsage)
	}
	if len(c.UnknownExtKeyUsage) != 1 || !c.UnknownExtKeyUsage[0].Equal(asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 2312, 16, 1, 2}) {
		t.Fatalf("module signing EKU missing: %v", c.UnknownExtKeyUsage)
	}
	if c.Subject.String() != Subject.String() || !c.NotBefore.Equal(created) {
		t.Fatalf("subject %v, not before %v", c.Subject, c.NotBefore)
	}
}

func TestSign(t *testing.T) {
	module := []byte("\x7fELF pretend kernel module")
	c := cert(t, "module")
	signed, err := Sign(module, c, testkeys.Signer("module"))
	if err != nil {
		t.Fatal(err)
	}
	if !Signed(signed) || !bytes.HasPrefix(signed, module) {
		t.Fatal("no signature appended")
	}
	// trailer: module | pkcs7 | struct module_signature (12 bytes) | magic
	rest := signed[:len(signed)-len(Magic)]
	trailer := rest[len(rest)-12:]
	sigLen := int(binary.BigEndian.Uint32(trailer[8:]))
	if trailer[2] != 2 || !bytes.Equal(trailer[:2], []byte{0, 0}) || !bytes.Equal(trailer[3:8], make([]byte, 5)) {
		t.Fatalf("module_signature = %x", trailer)
	}
	if len(module)+sigLen+12+len(Magic) != len(signed) {
		t.Fatalf("sig_len %d does not add up", sigLen)
	}
	p7, err := pkcs7.Parse(rest[len(module) : len(module)+sigLen])
	if err != nil {
		t.Fatal(err)
	}
	// As sign-file writes it: no signed attributes, SHA-256 without
	// parameters, rsaEncryption with NULL parameters.
	if len(p7.Signers) != 1 {
		t.Fatalf("%d signers", len(p7.Signers))
	}
	si := p7.Signers[0]
	if !si.DigestAlgorithm.Algorithm.Equal(pkcs7.OIDDigestAlgorithmSHA256) || len(si.DigestAlgorithm.Parameters.FullBytes) != 0 {
		t.Errorf("digest algorithm %v %x", si.DigestAlgorithm.Algorithm, si.DigestAlgorithm.Parameters.FullBytes)
	}
	if !si.DigestEncryptionAlgorithm.Algorithm.Equal(pkcs7.OIDEncryptionAlgorithmRSA) || !bytes.Equal(si.DigestEncryptionAlgorithm.Parameters.FullBytes, asn1.NullBytes) {
		t.Errorf("signature algorithm %v %x", si.DigestEncryptionAlgorithm.Algorithm, si.DigestEncryptionAlgorithm.Parameters.FullBytes)
	}
	if len(si.AuthenticatedAttributes) != 0 {
		t.Errorf("%d signed attributes", len(si.AuthenticatedAttributes))
	}
	p7.Content = module
	if err := p7.Verify(); err != nil {
		t.Fatalf("PKCS#7 does not verify: %v", err)
	}
	p7.Content = []byte("tampered")
	if err := p7.Verify(); err == nil {
		t.Fatal("tampered module verified")
	}
	if _, err := Sign(signed, c, testkeys.Signer("module")); err == nil {
		t.Fatal("signed a module twice")
	}
	if _, err := Sign(module, c, testkeys.Signer("rpm")); err == nil {
		t.Fatal("signed with a key that does not match the certificate")
	}
}

func TestVerify(t *testing.T) {
	module := []byte("\x7fELF pretend kernel module")
	c := cert(t, "module")
	signed, err := Sign(module, c, testkeys.Signer("module"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := Verify(signed, c)
	if err != nil {
		t.Fatalf("a module Sign signed does not verify: %v", err)
	}
	if !bytes.Equal(got, module) {
		t.Fatalf("Verify returned %q, want the module %q", got, module)
	}

	tampered := bytes.Clone(signed)
	tampered[5] ^= 1
	if _, err := Verify(tampered, c); err == nil || !strings.Contains(err.Error(), "not by the certificate's key") {
		t.Errorf("a changed module: error %v, want the signature refused", err)
	}

	other := cert(t, "rpm")
	byOther, err := Sign(module, other, testkeys.Signer("rpm"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(byOther, c); err == nil || !strings.Contains(err.Error(), "does not name the certificate") {
		t.Errorf("a signature by another certificate: error %v, want it refused", err)
	}

	if _, err := Verify(module, c); err == nil || !strings.Contains(err.Error(), "not signed") {
		t.Errorf("an unsigned module: error %v, want it refused as unsigned", err)
	}
	long := bytes.Clone(signed)
	binary.BigEndian.PutUint32(long[len(long)-len(Magic)-4:], uint32(len(long)))
	if _, err := Verify(long, c); err == nil || !strings.Contains(err.Error(), "not a PKCS#7 module signature") {
		t.Errorf("a signature longer than the file: error %v, want it refused", err)
	}
}
