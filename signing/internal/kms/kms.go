// Package kms signs digests with Scaleway Key Manager keys.
package kms

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"

	key_manager "github.com/scaleway/scaleway-sdk-go/api/key_manager/v1alpha1"
	"github.com/scaleway/scaleway-sdk-go/scw"

	"github.com/kimsondrup/almalinux-patch/signing/internal/remotekey"
)

// Region holds the keys. Key Manager's HSM keys exist only in fr-par, so
// keeping everything there leaves the door open to moving to them.
const Region = scw.RegionFrPar

// Client signs with Key Manager keys.
type Client struct {
	api    *key_manager.API
	region scw.Region
}

// New returns a Client that uses client's credentials.
func New(client *scw.Client, region scw.Region) *Client {
	return &Client{api: key_manager.NewAPI(client), region: region}
}

// Sign returns the RSASSA-PKCS1-v1_5 signature of a SHA-256 digest.
func (c *Client) Sign(ctx context.Context, keyID string, digest []byte) ([]byte, error) {
	resp, err := c.api.Sign(&key_manager.SignRequest{
		Region: c.region,
		KeyID:  keyID,
		Digest: &digest,
	}, scw.WithContext(ctx))
	if err != nil {
		return nil, fmt.Errorf("key manager: signing with key %s: %w", keyID, err)
	}
	if len(resp.Signature) == 0 {
		return nil, fmt.Errorf("key manager: key %s returned an empty signature", keyID)
	}
	return resp.Signature, nil
}

// PublicKey returns the RSA public key of keyID.
func (c *Client) PublicKey(ctx context.Context, keyID string) (*rsa.PublicKey, error) {
	resp, err := c.api.GetPublicKey(&key_manager.GetPublicKeyRequest{Region: c.region, KeyID: keyID}, scw.WithContext(ctx))
	if err != nil {
		return nil, fmt.Errorf("key manager: public key of %s: %w", keyID, err)
	}
	return ParsePublicKey([]byte(resp.Pem))
}

// Signer returns a crypto.Signer for keyID.
func (c *Client) Signer(ctx context.Context, keyID string) (*remotekey.Signer, error) {
	pub, err := c.PublicKey(ctx, keyID)
	if err != nil {
		return nil, err
	}
	return remotekey.New(ctx, pub, func(ctx context.Context, digest []byte) ([]byte, error) {
		return c.Sign(ctx, keyID, digest)
	}), nil
}

// ParsePublicKey reads an RSA public key in PEM, as PKIX or PKCS#1.
func ParsePublicKey(data []byte) (*rsa.PublicKey, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("no PEM block in public key")
	}
	switch block.Type {
	case "PUBLIC KEY":
		k, err := x509.ParsePKIXPublicKey(block.Bytes)
		if err != nil {
			return nil, err
		}
		rsaKey, ok := k.(*rsa.PublicKey)
		if !ok {
			return nil, fmt.Errorf("public key is %T, not RSA", k)
		}
		return rsaKey, nil
	case "RSA PUBLIC KEY":
		return x509.ParsePKCS1PublicKey(block.Bytes)
	default:
		return nil, fmt.Errorf("unexpected PEM block %q", block.Type)
	}
}
