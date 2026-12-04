// Package remotekey turns "sign this SHA-256 digest" calls into a
// crypto.Signer, so that the OpenPGP, PKCS#7 and X.509 libraries can sign
// with a key whose private half never leaves Scaleway Key Manager.
package remotekey

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
)

// SignFunc returns the RSASSA-PKCS1-v1_5 signature of a SHA-256 digest.
type SignFunc func(ctx context.Context, digest []byte) ([]byte, error)

// Signer is a crypto.Signer for an RSA key with SHA-256 and PKCS#1 v1.5
// padding, the only algorithm the Key Manager keys use
// (rsa_pkcs1_4096_sha256). Every signature is verified against the public
// key before it is returned, so a wrong key or a broken signing service is
// caught here rather than by rpm or the kernel.
type Signer struct {
	ctx  context.Context
	pub  *rsa.PublicKey
	sign SignFunc
}

var _ crypto.Signer = (*Signer)(nil)

// New returns a Signer for the public key pub that signs with fn.
func New(ctx context.Context, pub *rsa.PublicKey, fn SignFunc) *Signer {
	return &Signer{ctx: ctx, pub: pub, sign: fn}
}

// Public returns the *rsa.PublicKey.
func (s *Signer) Public() crypto.PublicKey { return s.pub }

// Sign signs a SHA-256 digest. opts must ask for SHA-256 without PSS.
func (s *Signer) Sign(_ io.Reader, digest []byte, opts crypto.SignerOpts) ([]byte, error) {
	if _, pss := opts.(*rsa.PSSOptions); pss {
		return nil, errors.New("remotekey: the key signs with PKCS#1 v1.5 padding, not PSS")
	}
	if opts.HashFunc() != crypto.SHA256 {
		return nil, fmt.Errorf("remotekey: the key signs SHA-256 digests, not %v", opts.HashFunc())
	}
	if len(digest) != sha256.Size {
		return nil, fmt.Errorf("remotekey: digest is %d bytes, want %d", len(digest), sha256.Size)
	}
	sig, err := s.sign(s.ctx, digest)
	if err != nil {
		return nil, err
	}
	if err := rsa.VerifyPKCS1v15(s.pub, crypto.SHA256, digest, sig); err != nil {
		return nil, fmt.Errorf("remotekey: signature does not verify with the expected public key: %w", err)
	}
	return sig, nil
}

// Local returns a SignFunc that signs with an in-memory key. It is for
// tests and local runs (act, pull requests), never for released packages.
func Local(key *rsa.PrivateKey) SignFunc {
	return func(_ context.Context, digest []byte) ([]byte, error) {
		return rsa.SignPKCS1v15(nil, key, crypto.SHA256, digest)
	}
}
