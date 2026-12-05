// Package pubkeys reads and writes the public half of the signing
// keys, kept in keys/ at the top of the repository:
//
//	RPM-GPG-KEY-kmod-cachefiles       OpenPGP key that signs packages and repodata
//	kmod-cachefiles-mok.der           certificate of the module signing key, for mokutil
//	function-release-signing-key.pem  key that signs function releases
//
// They are made once from the Key Manager keys (signing-admin export-keys)
// and committed. The signing tool checks every signature it gets against
// them.
package pubkeys

import (
	"bytes"
	"crypto"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"

	"github.com/kimsondrup/almalinux-patch/signing/internal/kms"
	"github.com/kimsondrup/almalinux-patch/signing/internal/modsign"
	"github.com/kimsondrup/almalinux-patch/signing/internal/pgp"
)

// Key names, as the signing policy uses them.
const (
	RPM             = "rpm"
	Module          = "module"
	FunctionRelease = "function-release"
)

// Names lists the keys.
var Names = []string{RPM, Module, FunctionRelease}

// Files maps each key to its file in the keys directory.
var Files = map[string]string{
	RPM:             "RPM-GPG-KEY-kmod-cachefiles",
	Module:          "kmod-cachefiles-mok.der",
	FunctionRelease: "function-release-signing-key.pem",
}

// Dir is a directory with the public key files.
type Dir string

func (d Dir) read(key string) ([]byte, error) {
	name, ok := Files[key]
	if !ok {
		return nil, fmt.Errorf("unknown key %q", key)
	}
	return os.ReadFile(filepath.Join(string(d), name))
}

// RPMKey returns the armored OpenPGP public key.
func (d Dir) RPMKey() ([]byte, error) { return d.read(RPM) }

// Certificate returns the module signing certificate.
func (d Dir) Certificate() (*x509.Certificate, error) {
	der, err := d.read(Module)
	if err != nil {
		return nil, err
	}
	return x509.ParseCertificate(der)
}

// PublicKey returns the RSA public key of key, from whichever format its
// file has.
func (d Dir) PublicKey(key string) (*rsa.PublicKey, error) {
	data, err := d.read(key)
	if err != nil {
		return nil, err
	}
	return parse(key, data)
}

func parse(key string, data []byte) (*rsa.PublicKey, error) {
	switch key {
	case RPM:
		list, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(data))
		if err != nil || len(list) != 1 {
			return nil, fmt.Errorf("%s: not one OpenPGP key: %v", Files[key], err)
		}
		pub, ok := list[0].PrimaryKey.PublicKey.(*rsa.PublicKey)
		if !ok {
			return nil, fmt.Errorf("%s: not an RSA key", Files[key])
		}
		return pub, nil
	case Module:
		cert, err := x509.ParseCertificate(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", Files[key], err)
		}
		pub, ok := cert.PublicKey.(*rsa.PublicKey)
		if !ok {
			return nil, fmt.Errorf("%s: not an RSA key", Files[key])
		}
		return pub, nil
	case FunctionRelease:
		return kms.ParsePublicKey(data)
	}
	return nil, fmt.Errorf("unknown key %q", key)
}

// Make returns the file content for key, signing where the format needs a
// signature (the OpenPGP self-signature and the self-signed certificate).
// created is the key's creation time; it is part of the OpenPGP key ID and
// the certificate, so the same key always gives the same files.
func Make(key string, signer crypto.Signer, created time.Time) ([]byte, error) {
	switch key {
	case RPM:
		return pgp.NewPublicKey(signer, created, pgp.Name, pgp.Comment)
	case Module:
		return modsign.NewCertificate(signer, created, modsign.Subject)
	case FunctionRelease:
		der, err := x509.MarshalPKIXPublicKey(signer.Public())
		if err != nil {
			return nil, err
		}
		return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), nil
	}
	return nil, fmt.Errorf("unknown key %q", key)
}

// Write makes key's file in d. If the file exists, it must hold the same
// public key; it is then left alone.
func (d Dir) Write(key string, signer crypto.Signer, created time.Time) (written bool, err error) {
	path := filepath.Join(string(d), Files[key])
	if old, err := os.ReadFile(path); err == nil {
		pub, err := parse(key, old)
		if err != nil {
			return false, err
		}
		if !pub.Equal(signer.Public()) {
			return false, fmt.Errorf("%s holds a different public key than key %s", path, key)
		}
		return false, nil
	}
	data, err := Make(key, signer, created)
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(string(d), 0o755); err != nil {
		return false, err
	}
	return true, os.WriteFile(path, data, 0o644)
}
