// Package release describes a release of the signing functions: a zip of
// their source and a manifest signed with the function release key. The
// redeployer deploys a release only if the manifest's signature, version
// and zip all check out.
package release

import (
	"bytes"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"golang.org/x/mod/semver"
)

const (
	// TagPrefix starts the Git tag of each release: function-v1.2.3.
	TagPrefix = "function-v"
	// ManifestName and SignatureName are release assets.
	ManifestName  = "manifest.json"
	SignatureName = "manifest.json.sig"
)

// Manifest says what a release holds.
type Manifest struct {
	Version string `json:"version"` // semantic version without "v"
	Commit  string `json:"commit"`  // Git commit it was built from
	Runtime string `json:"runtime"` // Scaleway runtime, e.g. go126
	Zip     File   `json:"zip"`
}

// File is a release asset.
type File struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

var (
	runtimeRE = regexp.MustCompile(`^go1[0-9]{2}$`)
	nameRE    = regexp.MustCompile(`^signing-functions-[0-9A-Za-z.+-]+\.zip$`)
	// A commit ID: SHA-1's, or SHA-256's in a SHA-256 repository such as
	// this one.
	commitRE = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
	sha256RE = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// MaxZipSize bounds the function zip the redeployer downloads.
const MaxZipSize = 64 << 20

// Validate checks the fields.
func (m *Manifest) Validate() error {
	switch {
	case !ValidVersion(m.Version):
		return fmt.Errorf("manifest: version %q is not a release version", m.Version)
	case !commitRE.MatchString(m.Commit):
		return fmt.Errorf("manifest: commit %q", m.Commit)
	case !runtimeRE.MatchString(m.Runtime):
		return fmt.Errorf("manifest: runtime %q is not a Go runtime", m.Runtime)
	case !nameRE.MatchString(m.Zip.Name):
		return fmt.Errorf("manifest: zip name %q", m.Zip.Name)
	case m.Zip.Size <= 0 || m.Zip.Size > MaxZipSize:
		return fmt.Errorf("manifest: zip size %d", m.Zip.Size)
	case !sha256RE.MatchString(m.Zip.SHA256):
		return fmt.Errorf("manifest: zip sha256 %q", m.Zip.SHA256)
	}
	return nil
}

// Marshal returns the manifest file content.
func (m *Manifest) Marshal() ([]byte, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(m, "", "  ")
	return append(data, '\n'), err
}

// CheckZip checks zip against the manifest.
func (m *Manifest) CheckZip(zip []byte) error {
	if int64(len(zip)) != m.Zip.Size {
		return fmt.Errorf("%s is %d bytes, the manifest says %d", m.Zip.Name, len(zip), m.Zip.Size)
	}
	sum := sha256.Sum256(zip)
	if hex.EncodeToString(sum[:]) != m.Zip.SHA256 {
		return fmt.Errorf("%s does not match the manifest's sha256", m.Zip.Name)
	}
	return nil
}

// Sign signs manifest data (RSASSA-PKCS1-v1_5 over SHA-256).
func Sign(data []byte, signer crypto.Signer) ([]byte, error) {
	digest := sha256.Sum256(data)
	return signer.Sign(nil, digest[:], crypto.SHA256)
}

// Verify checks sig over data with the function release key, then parses
// and validates the manifest. Nothing in data is trusted before the
// signature checks out.
func Verify(pub *rsa.PublicKey, data, sig []byte) (*Manifest, error) {
	digest := sha256.Sum256(data)
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sig); err != nil {
		return nil, errors.New("manifest: the signature does not verify with the function release key")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var m Manifest
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// ValidVersion reports whether v is a release version: MAJOR.MINOR.PATCH
// with no "v" and no pre-release or build suffix.
func ValidVersion(v string) bool {
	return semver.IsValid("v"+v) && semver.Canonical("v"+v) == "v"+v && semver.Prerelease("v"+v) == ""
}

// Compare compares two versions like semver; a version that is not a
// valid release version sorts below every valid one.
func Compare(a, b string) int {
	va, vb := ValidVersion(a), ValidVersion(b)
	switch {
	case va && vb:
		return semver.Compare("v"+a, "v"+b)
	case va:
		return 1
	case vb:
		return -1
	}
	return 0
}
