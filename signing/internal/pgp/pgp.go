// Package pgp makes the OpenPGP public key and detached signatures for the
// RPM signing key with ProtonMail's go-crypto, signing through a
// crypto.Signer so the private key can stay in Key Manager.
//
// rpm 4.16 (EL9) verifies v4 signatures with RSA and SHA-256, which is what
// go-crypto makes for a v4 RSA key with the configuration below.
package pgp

import (
	"bytes"
	"crypto"
	"crypto/rsa"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
)

// UserID names the RPM signing key: "Name (Comment)", made from the parts
// because go-crypto refuses parentheses in a name.
const (
	Name    = "kmod-cachefiles RPM signing key"
	Comment = "kimsondrup"
	UserID  = Name + " (" + Comment + ")"
)

func config(now time.Time) *packet.Config {
	deterministic := false
	return &packet.Config{
		DefaultHash: crypto.SHA256,
		Time:        func() time.Time { return now },
		// go-crypto adds a random salt notation to v4 signatures by default,
		// mainly to protect EdDSA keys from fault attacks. RSA PKCS#1 v1.5
		// needs no salt; without it the public key file is reproducible and
		// signatures carry only the subpackets rpm knows.
		NonDeterministicSignaturesViaNotation: &deterministic,
	}
}

func rsaPublic(signer crypto.Signer) (*rsa.PublicKey, error) {
	pub, ok := signer.Public().(*rsa.PublicKey)
	if !ok {
		return nil, fmt.Errorf("pgp: signer key is %T, not RSA", signer.Public())
	}
	return pub, nil
}

// signingKey wraps signer as an OpenPGP private key. go-crypto signs RSA
// keys through crypto.Signer (packet.(*Signature).Sign); its
// NewSignerPrivateKey helper only knows concrete key types, so the struct
// is filled in here.
func signingKey(pub *packet.PublicKey, signer crypto.Signer) *packet.PrivateKey {
	return &packet.PrivateKey{PublicKey: *pub, PrivateKey: signer}
}

// NewPublicKey returns the ASCII-armored public key of signer: a v4 RSA
// primary key with the creation time created, one user ID made of name and
// comment, and a self-signature made through signer. The same signer and
// created always give the same key ID; created should be the Key Manager
// key's creation time.
func NewPublicKey(signer crypto.Signer, created time.Time, name, comment string) ([]byte, error) {
	pub, err := rsaPublic(signer)
	if err != nil {
		return nil, err
	}
	created = created.UTC().Truncate(time.Second)
	pk := packet.NewRSAPublicKey(created, pub)
	e := &openpgp.Entity{
		PrimaryKey: pk,
		PrivateKey: signingKey(pk, signer),
		Identities: map[string]*openpgp.Identity{},
	}
	if err := e.AddUserId(name, comment, "", config(created)); err != nil {
		return nil, fmt.Errorf("pgp: self-signature: %w", err)
	}
	var buf bytes.Buffer
	w, err := armor.Encode(&buf, openpgp.PublicKeyType, nil)
	if err != nil {
		return nil, err
	}
	if err := e.Serialize(w); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	buf.WriteByte('\n')
	return buf.Bytes(), nil
}

// Load reads an armored public key, checks that signer holds its private
// half, and returns an entity that signs through signer.
func Load(armored []byte, signer crypto.Signer) (*openpgp.Entity, error) {
	list, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(armored))
	if err != nil {
		return nil, fmt.Errorf("pgp: reading the public key: %w", err)
	}
	if len(list) != 1 {
		return nil, fmt.Errorf("pgp: want one key, found %d", len(list))
	}
	e := list[0]
	pub, err := rsaPublic(signer)
	if err != nil {
		return nil, err
	}
	keyPub, ok := e.PrimaryKey.PublicKey.(*rsa.PublicKey)
	if !ok || !keyPub.Equal(pub) {
		return nil, errors.New("pgp: the signing key does not match the public key file")
	}
	e.PrivateKey = signingKey(e.PrimaryKey, signer)
	return e, nil
}

// DetachSign writes a detached signature of msg made at now, ASCII-armored
// if armored is set.
func DetachSign(w io.Writer, e *openpgp.Entity, msg io.Reader, armored bool, now time.Time) error {
	cfg := config(now)
	if armored {
		if err := openpgp.ArmoredDetachSign(w, e, msg, cfg); err != nil {
			return fmt.Errorf("pgp: signing: %w", err)
		}
		_, err := io.WriteString(w, "\n")
		return err
	}
	if err := openpgp.DetachSign(w, e, msg, cfg); err != nil {
		return fmt.Errorf("pgp: signing: %w", err)
	}
	return nil
}

// KeyID returns the long key ID of an armored public key, as gpg and rpm
// print it.
func KeyID(armored []byte) (string, error) {
	list, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(armored))
	if err != nil || len(list) != 1 {
		return "", fmt.Errorf("pgp: reading the public key: %v", err)
	}
	return list[0].PrimaryKey.KeyIdString(), nil
}
