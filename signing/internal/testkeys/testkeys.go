// Package testkeys gives tests RSA keys wrapped as remote signers.
package testkeys

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"sync"

	"github.com/kimsondrup/almalinux-patch/signing/internal/remotekey"
)

var (
	mu   sync.Mutex
	keys = map[string]*rsa.PrivateKey{}
)

// Key returns the test key called name, made once per test binary.
func Key(name string) *rsa.PrivateKey {
	mu.Lock()
	defer mu.Unlock()
	if k, ok := keys[name]; ok {
		return k
	}
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	keys[name] = k
	return k
}

// Signer returns the test key called name as a remotekey.Signer.
func Signer(name string) *remotekey.Signer {
	k := Key(name)
	return remotekey.New(context.Background(), &k.PublicKey, remotekey.Local(k))
}
