// Command kmod-sign signs the repository's packages, repodata, kernel
// modules and function releases with keys it never holds.
//
//	kmod-sign openpgp [--armor] [-o FILE] [FILE|-]   detached OpenPGP signature (rpm key)
//	kmod-sign module FILE.ko...                      sign kernel modules in place (module key)
//	kmod-sign apply SIGNED.ko FILE.ko                put SIGNED in FILE's place if it is FILE, signed
//	kmod-sign blob --key KEY [-o FILE] FILE          raw RSA signature (function release manifests)
//	kmod-sign verify-blob --key KEY SIG FILE
//	kmod-sign key-id                                 long ID of the rpm key, for rpmsign
//	kmod-sign init-local KEYS PRIVATE                throwaway keys for tests, act and pull requests
//
// Run as "gpg" (rpmsign --define "__gpg /path/to/kmod-sign"), it accepts
// the command line rpmsign gives gpg and writes the signature rpmsign asks
// for.
//
// Environment:
//
//	KMOD_SIGN_KEYS        directory with the public keys (default: keys)
//	KMOD_SIGNER_URL       signer function URL; signs with the job's GitHub
//	                      Actions OIDC token (needs id-token: write)
//	KMOD_SIGN_LOCAL_KEYS  directory with rpm.pem, module.pem and
//	                      function-release.pem private keys, made by
//	                      init-local; for tests and local runs only
package main

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kimsondrup/almalinux-patch/signing/internal/modsign"
	"github.com/kimsondrup/almalinux-patch/signing/internal/pgp"
	"github.com/kimsondrup/almalinux-patch/signing/internal/pubkeys"
	"github.com/kimsondrup/almalinux-patch/signing/internal/release"
	"github.com/kimsondrup/almalinux-patch/signing/internal/remotekey"
	"github.com/kimsondrup/almalinux-patch/signing/internal/signerclient"
)

func main() {
	ctx := context.Background()
	var err error
	switch name := filepath.Base(os.Args[0]); {
	case name == "gpg" || name == "gpg2":
		err = gpgMode(ctx, os.Args[1:])
	case len(os.Args) < 2:
		err = errors.New("usage: kmod-sign openpgp|module|blob|verify-blob|key-id|init-local ... (see the source)")
	default:
		err = run(ctx, os.Args[1], os.Args[2:])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "kmod-sign:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, cmd string, args []string) error {
	fs := flag.NewFlagSet("kmod-sign "+cmd, flag.ContinueOnError)
	switch cmd {
	case "openpgp":
		armored := fs.Bool("armor", false, "ASCII-armored output")
		out := fs.String("o", "-", "output file")
		if err := fs.Parse(args); err != nil {
			return err
		}
		in := "-"
		if fs.NArg() > 1 {
			return errors.New("openpgp: one input file")
		} else if fs.NArg() == 1 {
			in = fs.Arg(0)
		}
		return openpgpSign(ctx, in, *out, *armored)

	case "module":
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() == 0 {
			return errors.New("module: no files")
		}
		return signModules(ctx, fs.Args())

	case "apply":
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() != 2 {
			return errors.New("usage: apply SIGNED.ko FILE.ko")
		}
		return applySignature(fs.Arg(0), fs.Arg(1))

	case "blob":
		key := fs.String("key", "", "key name")
		out := fs.String("o", "", "output file (default FILE.sig)")
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() != 1 || *key == "" {
			return errors.New("usage: blob --key KEY [-o OUT] FILE")
		}
		if *out == "" {
			*out = fs.Arg(0) + ".sig"
		}
		return signBlob(ctx, *key, fs.Arg(0), *out)

	case "verify-blob":
		key := fs.String("key", "", "key name")
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() != 2 || *key == "" {
			return errors.New("usage: verify-blob --key KEY SIG FILE")
		}
		return verifyBlob(*key, fs.Arg(0), fs.Arg(1))

	case "key-id":
		armored, err := keysDir().RPMKey()
		if err != nil {
			return err
		}
		id, err := pgp.KeyID(armored)
		if err != nil {
			return err
		}
		fmt.Println(id)
		return nil

	case "init-local":
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() != 2 {
			return errors.New("usage: init-local KEYS PRIVATE")
		}
		return initLocal(ctx, fs.Arg(0), fs.Arg(1))
	}
	return fmt.Errorf("unknown command %q", cmd)
}

func keysDir() pubkeys.Dir {
	if d := os.Getenv("KMOD_SIGN_KEYS"); d != "" {
		return pubkeys.Dir(d)
	}
	return "keys"
}

// signer returns a crypto.Signer for key that checks every signature
// against the key's committed public half.
func signer(ctx context.Context, key string) (*remotekey.Signer, error) {
	pub, err := keysDir().PublicKey(key)
	if err != nil {
		return nil, fmt.Errorf("public key %s: %w", key, err)
	}
	url, local := os.Getenv("KMOD_SIGNER_URL"), os.Getenv("KMOD_SIGN_LOCAL_KEYS")
	switch {
	case url != "" && local != "":
		return nil, errors.New("set KMOD_SIGNER_URL or KMOD_SIGN_LOCAL_KEYS, not both")
	case url != "":
		return remotekey.New(ctx, pub, signerclient.New(url).SignFunc(key)), nil
	case local != "":
		priv, err := readPrivateKey(filepath.Join(local, key+".pem"))
		if err != nil {
			return nil, err
		}
		return remotekey.New(ctx, pub, remotekey.Local(priv)), nil
	}
	return nil, errors.New("no signer: set KMOD_SIGNER_URL (in GitHub Actions) or KMOD_SIGN_LOCAL_KEYS (tests)")
}

func openpgpSign(ctx context.Context, in, out string, armored bool) error {
	s, err := signer(ctx, pubkeys.RPM)
	if err != nil {
		return err
	}
	pubArmored, err := keysDir().RPMKey()
	if err != nil {
		return err
	}
	e, err := pgp.Load(pubArmored, s)
	if err != nil {
		return err
	}
	r, err := openInput(in)
	if err != nil {
		return err
	}
	defer r.Close()
	var buf bytes.Buffer
	if err := pgp.DetachSign(&buf, e, r, armored, time.Now()); err != nil {
		return err
	}
	return writeOutput(out, buf.Bytes())
}

func signModules(ctx context.Context, files []string) error {
	s, err := signer(ctx, pubkeys.Module)
	if err != nil {
		return err
	}
	cert, err := keysDir().Certificate()
	if err != nil {
		return err
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		signed, err := modsign.Sign(data, cert, s)
		if err != nil {
			return fmt.Errorf("%s: %w", f, err)
		}
		if err := replaceFile(f, signed); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "kmod-sign: signed %s with %s\n", f, cert.Subject.CommonName)
	}
	return nil
}

// applySignature replaces module with signedFile if signedFile holds that
// module, byte for byte, with a signature by the module certificate in the
// keys directory. It signs nothing.
func applySignature(signedFile, module string) error {
	cert, err := keysDir().Certificate()
	if err != nil {
		return err
	}
	signed, err := os.ReadFile(signedFile)
	if err != nil {
		return err
	}
	body, err := modsign.Verify(signed, cert)
	if err != nil {
		return fmt.Errorf("%s: %w", signedFile, err)
	}
	built, err := os.ReadFile(module)
	if err != nil {
		return err
	}
	if !bytes.Equal(built, body) {
		return fmt.Errorf("%s is not the module signed in %s: SHA-256 %x here, %x signed", module, signedFile, sha256.Sum256(built), sha256.Sum256(body))
	}
	if err := replaceFile(module, signed); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "kmod-sign: %s is the module signed in %s, now with its signature\n", module, signedFile)
	return nil
}

func signBlob(ctx context.Context, key, in, out string) error {
	s, err := signer(ctx, key)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(in)
	if err != nil {
		return err
	}
	sig, err := release.Sign(data, s)
	if err != nil {
		return err
	}
	return writeOutput(out, sig)
}

func verifyBlob(key, sigFile, file string) error {
	pub, err := keysDir().PublicKey(key)
	if err != nil {
		return err
	}
	sig, err := os.ReadFile(sigFile)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	if key == pubkeys.FunctionRelease {
		_, err = release.Verify(pub, data, sig)
		return err
	}
	return errors.New("verify-blob: only function release manifests are signed as blobs")
}

// gpgMode handles the command line rpmsign gives gpg (%__gpg_sign_cmd):
//
//	gpg --no-verbose --no-armor [--digest-algo=X] --no-secmem-warning
//	    [extra args] -u NAME -sbo SIGFILE [--] DATAFILE
//
// NAME must be the rpm key's ID or user ID, so a misconfigured rpmsign
// fails instead of signing with an unexpected key.
func gpgMode(ctx context.Context, args []string) error {
	var user, out, in string
	for i := 0; i < len(args); i++ {
		a := args[i]
		next := func() (string, error) {
			if i+1 >= len(args) {
				return "", fmt.Errorf("gpg mode: %s needs a value", a)
			}
			i++
			return args[i], nil
		}
		var err error
		switch {
		case a == "--no-verbose" || a == "--no-armor" || a == "--no-secmem-warning" || a == "--batch" || a == "--yes":
		case a == "--digest-algo":
			var v string
			if v, err = next(); err == nil && !strings.EqualFold(v, "sha256") {
				err = fmt.Errorf("gpg mode: the rpm key signs SHA-256 only, not %s", v)
			}
		case strings.HasPrefix(a, "--digest-algo="):
			if v := strings.TrimPrefix(a, "--digest-algo="); !strings.EqualFold(v, "sha256") {
				err = fmt.Errorf("gpg mode: the rpm key signs SHA-256 only, not %s", v)
			}
		case a == "-u" || a == "--local-user":
			user, err = next()
		case a == "-sbo" || a == "-bso":
			out, err = next()
		case a == "--":
			if i+2 != len(args) {
				return errors.New("gpg mode: want one data file after --")
			}
			in = args[i+1]
			i = len(args)
		case strings.HasPrefix(a, "-") && a != "-":
			err = fmt.Errorf("gpg mode: unsupported option %s", a)
		default:
			if in != "" {
				return errors.New("gpg mode: more than one data file")
			}
			in = a
		}
		if err != nil {
			return err
		}
	}
	if out == "" || in == "" {
		return errors.New("gpg mode: want -sbo SIGFILE and a data file, as rpmsign passes them")
	}
	pubArmored, err := keysDir().RPMKey()
	if err != nil {
		return err
	}
	id, err := pgp.KeyID(pubArmored)
	if err != nil {
		return err
	}
	if !strings.EqualFold(user, id) && user != pgp.UserID {
		return fmt.Errorf("gpg mode: asked for key %q; this signs with %s (%s) only; set %%_gpg_name to %s", user, id, pgp.UserID, id)
	}
	return openpgpSign(ctx, in, out, false)
}

func initLocal(ctx context.Context, keysPath, privPath string) error {
	if err := os.MkdirAll(privPath, 0o700); err != nil {
		return err
	}
	now := time.Now()
	for _, key := range pubkeys.Names {
		priv, err := rsa.GenerateKey(rand.Reader, 3072)
		if err != nil {
			return err
		}
		der, err := x509.MarshalPKCS8PrivateKey(priv)
		if err != nil {
			return err
		}
		path := filepath.Join(privPath, key+".pem")
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
			return err
		}
		s := remotekey.New(ctx, &priv.PublicKey, remotekey.Local(priv))
		if _, err := pubkeys.Dir(keysPath).Write(key, s, now); err != nil {
			return err
		}
	}
	fmt.Fprintf(os.Stderr, "kmod-sign: throwaway keys in %s, public keys in %s\n", privPath, keysPath)
	return nil
}

func readPrivateKey(path string) (*rsa.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("%s: no PEM block", path)
	}
	var k crypto.PrivateKey
	if k, err = x509.ParsePKCS8PrivateKey(block.Bytes); err != nil {
		if k, err = x509.ParsePKCS1PrivateKey(block.Bytes); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	rsaKey, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("%s: not an RSA key", path)
	}
	return rsaKey, nil
}

func openInput(path string) (io.ReadCloser, error) {
	if path == "-" {
		return io.NopCloser(os.Stdin), nil
	}
	return os.Open(path)
}

func writeOutput(path string, data []byte) error {
	if path == "-" {
		_, err := os.Stdout.Write(data)
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// replaceFile writes data over path through a temporary file, keeping the
// file mode.
func replaceFile(path string, data []byte) error {
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".kmod-sign-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(st.Mode()); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
