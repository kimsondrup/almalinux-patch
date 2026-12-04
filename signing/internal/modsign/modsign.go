// Package modsign signs Linux kernel modules for Secure Boot, as the
// kernel's scripts/sign-file does with SHA-256, and makes the certificate
// users enroll with mokutil.
//
// The signature is a detached PKCS#7 SignedData without signed attributes,
// made with smallstep/pkcs7, followed by struct module_signature and the
// magic string (include/linux/module_signature.h). Unlike sign-file, the
// PKCS#7 carries the signer's certificate (pkcs7 always adds it); the
// kernel accepts that, and the VM test boots with Secure Boot to prove it.
package modsign

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/smallstep/pkcs7"
)

// Magic ends every signed module.
const Magic = "~Module signature appended~\n"

// Subject names the module signing certificate.
var Subject = pkix.Name{
	CommonName:   "kmod-cachefiles module signing key (kimsondrup)",
	Organization: []string{"https://github.com/kimsondrup/almalinux-patch"},
}

// idPKCS7 is PKEY_ID_PKCS7 in struct module_signature.
const idPKCS7 = 2

// Signed reports whether module already ends with a signature.
func Signed(module []byte) bool { return bytes.HasSuffix(module, []byte(Magic)) }

// Verify checks that signed is a module with one signature as Sign makes it,
// naming cert and made with cert's key, and returns the module without it.
func Verify(signed []byte, cert *x509.Certificate) ([]byte, error) {
	if !Signed(signed) {
		return nil, errors.New("modsign: the module is not signed")
	}
	rest := signed[:len(signed)-len(Magic)]
	if len(rest) < 12 {
		return nil, errors.New("modsign: no struct module_signature")
	}
	trailer := rest[len(rest)-12:]
	sigLen := int(binary.BigEndian.Uint32(trailer[8:]))
	if trailer[2] != idPKCS7 || sigLen > len(rest)-12 {
		return nil, errors.New("modsign: not a PKCS#7 module signature")
	}
	module := rest[:len(rest)-12-sigLen]
	p7, err := pkcs7.Parse(rest[len(module) : len(rest)-12])
	if err != nil {
		return nil, fmt.Errorf("modsign: %w", err)
	}
	if len(p7.Signers) != 1 {
		return nil, fmt.Errorf("modsign: %d signers, not one", len(p7.Signers))
	}
	si := p7.Signers[0]
	if len(si.AuthenticatedAttributes) != 0 || !si.DigestAlgorithm.Algorithm.Equal(pkcs7.OIDDigestAlgorithmSHA256) {
		return nil, errors.New("modsign: not a SHA-256 signature without signed attributes")
	}
	if !bytes.Equal(si.IssuerAndSerialNumber.IssuerName.FullBytes, cert.RawIssuer) || si.IssuerAndSerialNumber.SerialNumber.Cmp(cert.SerialNumber) != 0 {
		return nil, fmt.Errorf("modsign: the signature does not name the certificate %q", cert.Subject)
	}
	pub, ok := cert.PublicKey.(*rsa.PublicKey)
	if !ok {
		return nil, errors.New("modsign: the certificate's key is not RSA")
	}
	digest := sha256.Sum256(module)
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], si.EncryptedDigest); err != nil {
		return nil, fmt.Errorf("modsign: the signature is not by the certificate's key: %w", err)
	}
	return module, nil
}

// Sign returns module with a signature by signer appended. cert identifies
// the key (issuer and serial number), as the kernel looks it up.
func Sign(module []byte, cert *x509.Certificate, signer crypto.Signer) ([]byte, error) {
	if Signed(module) {
		return nil, errors.New("modsign: the module is already signed")
	}
	pub, ok := signer.Public().(*rsa.PublicKey)
	if !ok || !pub.Equal(cert.PublicKey) {
		return nil, errors.New("modsign: the signing key does not match the certificate")
	}
	sd, err := pkcs7.NewSignedData(module)
	if err != nil {
		return nil, err
	}
	sd.SetDigestAlgorithm(pkcs7.OIDDigestAlgorithmSHA256)
	sd.SetEncryptionAlgorithm(pkcs7.OIDEncryptionAlgorithmRSA)
	if err := sd.SignWithoutAttr(cert, signer, pkcs7.SignerInfoConfig{}); err != nil {
		return nil, fmt.Errorf("modsign: %w", err)
	}
	// rsaEncryption's parameters must be NULL (RFC 3370, section 3.2), and
	// sign-file writes them so; pkcs7 leaves them out. They are not signed.
	for i := range sd.GetSignedData().SignerInfos {
		sd.GetSignedData().SignerInfos[i].DigestEncryptionAlgorithm.Parameters = asn1.NullRawValue
	}
	sd.Detach()
	sig, err := sd.Finish()
	if err != nil {
		return nil, fmt.Errorf("modsign: %w", err)
	}

	// struct module_signature: u8 algo, hash, id_type, signer_len,
	// key_id_len, pad[3]; __be32 sig_len. Only id_type and sig_len are
	// used for PKCS#7.
	var trailer [12]byte
	trailer[2] = idPKCS7
	binary.BigEndian.PutUint32(trailer[8:], uint32(len(sig)))

	out := make([]byte, 0, len(module)+len(sig)+len(trailer)+len(Magic))
	out = append(out, module...)
	out = append(out, sig...)
	out = append(out, trailer[:]...)
	return append(out, Magic...), nil
}

// NewCertificate returns a self-signed DER certificate for signer's key,
// with the extensions efikeygen --module gives a module signing key. The
// serial number and dates derive from the key and created, so the same key
// always gives the same certificate.
func NewCertificate(signer crypto.Signer, created time.Time, subject pkix.Name) ([]byte, error) {
	pub, ok := signer.Public().(*rsa.PublicKey)
	if !ok {
		return nil, fmt.Errorf("modsign: signer key is %T, not RSA", signer.Public())
	}
	spki := x509.MarshalPKCS1PublicKey(pub)
	skid := sha1.Sum(spki) // RFC 5280 4.2.1.2 method (1)
	serial := new(big.Int).SetBytes(skid[:16])
	redHatModuleSigning := asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 2312, 16, 1, 2}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               subject,
		NotBefore:             created.UTC().Truncate(time.Second),
		NotAfter:              time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC), // RFC 5280: no expiry
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning},
		UnknownExtKeyUsage:    []asn1.ObjectIdentifier{redHatModuleSigning},
		BasicConstraintsValid: true,
		IsCA:                  false,
		SubjectKeyId:          skid[:],
		AuthorityKeyId:        skid[:],
		SignatureAlgorithm:    x509.SHA256WithRSA,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, signer)
	if err != nil {
		return nil, fmt.Errorf("modsign: certificate: %w", err)
	}
	return der, nil
}
