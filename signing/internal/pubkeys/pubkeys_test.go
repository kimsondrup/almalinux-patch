package pubkeys

import (
	"bytes"
	"slices"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"

	"github.com/kimsondrup/almalinux-patch/signing/internal/modsign"
	"github.com/kimsondrup/almalinux-patch/signing/internal/pgp"
)

// TestCommittedKeysCarryTheirNames checks that the committed keys carry the
// names the code gives them. Write leaves a file alone while its key
// matches, so a renamed key reaches keys/ only when its file is deleted and
// export-keys run again.
func TestCommittedKeysCarryTheirNames(t *testing.T) {
	committed := Dir("../../../keys")

	armored, err := committed.RPMKey()
	if err != nil {
		t.Fatal(err)
	}
	list, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(armored))
	if err != nil || len(list) != 1 {
		t.Fatalf("%s: not one OpenPGP key: %v", Files[RPM], err)
	}
	var ids []string
	for id := range list[0].Identities {
		ids = append(ids, id)
	}
	if want := []string{pgp.UserID}; !slices.Equal(ids, want) {
		t.Errorf("%s has the user IDs %q, want %q", Files[RPM], ids, want)
	}

	cert, err := committed.Certificate()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := cert.Subject.String(), modsign.Subject.String(); got != want {
		t.Errorf("%s has the subject %q, want %q", Files[Module], got, want)
	}
}
