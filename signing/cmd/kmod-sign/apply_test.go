package main

import (
	"bytes"
	"crypto/x509"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kimsondrup/almalinux-patch/signing/internal/modsign"
	"github.com/kimsondrup/almalinux-patch/signing/internal/pubkeys"
	"github.com/kimsondrup/almalinux-patch/signing/internal/testkeys"
)

// TestApplySignature checks that apply puts a signed module in place only
// when it is the module built here, signed with the module certificate, and
// leaves the module alone otherwise.
func TestApplySignature(t *testing.T) {
	keys := t.TempDir()
	if _, err := pubkeys.Dir(keys).Write(pubkeys.Module, testkeys.Signer("module"), time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KMOD_SIGN_KEYS", keys)
	cert, err := pubkeys.Dir(keys).Certificate()
	if err != nil {
		t.Fatal(err)
	}

	module := []byte("\x7fELF the module built here")
	signed, err := modsign.Sign(module, cert, testkeys.Signer("module"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	read := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	signedFile := write("signed.ko", signed)

	built := write("same.ko", module)
	if err := applySignature(signedFile, built); err != nil {
		t.Fatalf("the same module: %v", err)
	}
	if !bytes.Equal(read(built), signed) {
		t.Error("the same module was not replaced with the signed one")
	}

	otherBuild := []byte("\x7fELF the module built elsewhere")
	differs := write("differs.ko", otherBuild)
	if err := applySignature(signedFile, differs); err == nil || !strings.Contains(err.Error(), "is not the module signed in") {
		t.Errorf("another module: error %v, want it refused as not the module signed", err)
	}
	if !bytes.Equal(read(differs), otherBuild) {
		t.Error("another module was changed")
	}

	// The same subject, but another key: the certificate a forger would make.
	der, err := pubkeys.Make(pubkeys.Module, testkeys.Signer("rpm"), time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	forged, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	byOther, err := modsign.Sign(module, forged, testkeys.Signer("rpm"))
	if err != nil {
		t.Fatal(err)
	}
	notOurs := write("not-ours.ko", module)
	if err := applySignature(write("by-other.ko", byOther), notOurs); err == nil || !strings.Contains(err.Error(), "does not name the certificate") {
		t.Errorf("a signature by another key: error %v, want it refused", err)
	}
	if !bytes.Equal(read(notOurs), module) {
		t.Error("the module was replaced with one signed by another key")
	}
}
