//go:build el9

package el9_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/pem"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestEL9(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "kmod-sign on AlmaLinux 9")
}

// The commands run in work, with env added to the environment. Both are set
// once, in the BeforeAll of the one Ordered container.
var (
	work string
	env  []string
)

// command runs name in work and returns its stdout and stderr.
func command(ctx context.Context, name string, args ...string) (stdout, stderr string, err error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = work
	cmd.Env = append(os.Environ(), env...)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	return out.String(), errOut.String(), err
}

// run runs a command that must succeed and returns its stdout.
func run(ctx context.Context, name string, args ...string) string {
	GinkgoHelper()
	out, errOut, err := command(ctx, name, args...)
	Expect(err).NotTo(HaveOccurred(), `%s %s
stdout:
%s
stderr:
%s`, name, strings.Join(args, " "), out, errOut)
	return out
}

// fails runs a command that must fail and returns its stdout and stderr.
func fails(ctx context.Context, name string, args ...string) string {
	GinkgoHelper()
	out, errOut, err := command(ctx, name, args...)
	Expect(err).To(HaveOccurred(), `%s %s succeeded
stdout:
%s
stderr:
%s`, name, strings.Join(args, " "), out, errOut)
	return out + errOut
}

func in(name string) string { return filepath.Join(work, name) }

func read(name string) []byte {
	GinkgoHelper()
	data, err := os.ReadFile(in(name))
	Expect(err).NotTo(HaveOccurred())
	return data
}

func write(name string, data []byte) {
	GinkgoHelper()
	Expect(os.WriteFile(in(name), data, 0o644)).To(Succeed())
}

// magic ends a signed module (include/linux/module_signature.h).
const magic = "~Module signature appended~\n"

// splitSignature returns a signed module's body and its PKCS#7. The module
// ends in PKCS#7 | struct module_signature (12 bytes, the PKCS#7's length
// big-endian in the last 4) | magic. ok is false for an unsigned module.
func splitSignature(module []byte) (body, p7 []byte, ok bool) {
	if !bytes.HasSuffix(module, []byte(magic)) || len(module) < 12+len(magic) {
		return module, nil, false
	}
	end := len(module) - 12 - len(magic)
	n := int(binary.BigEndian.Uint32(module[end+8 : end+12]))
	if n > end {
		return module, nil, false
	}
	return module[:end-n], module[end-n : end], true
}

// requireEL9Root fails unless this is AlmaLinux 9 or a rebuild of RHEL 9,
// as root: the specs change the system.
func requireEL9Root() {
	GinkgoHelper()
	osRelease, err := os.ReadFile("/etc/os-release")
	Expect(err).NotTo(HaveOccurred())
	Expect(string(osRelease)).To(SatisfyAll(MatchRegexp(`(?m)^ID_LIKE=.*rhel`), MatchRegexp(`(?m)^VERSION_ID="?9\.`)),
		"run in an almalinux:9 container: the specs install packages and import keys")
	Expect(os.Geteuid()).To(BeZero(), "run as root: the specs install packages and import keys")
}

func absEnv(name, what string) string {
	GinkgoHelper()
	v := os.Getenv(name)
	Expect(v).NotTo(BeEmpty(), "set %s to %s", name, what)
	abs, err := filepath.Abs(v)
	Expect(err).NotTo(HaveOccurred())
	Expect(abs).To(BeAnExistingFile())
	return abs
}

var _ = Describe("kmod-sign's signatures", Ordered, func() {
	var (
		kmodSign  string // the binary under test
		moduleRPM string
		keyID     string // the rpm key's long ID
		module    string // the module from moduleRPM, unsigned, relative to work
	)

	BeforeAll(func(ctx SpecContext) {
		requireEL9Root()
		kmodSign = absEnv("KMOD_SIGN", "the kmod-sign binary")
		moduleRPM = absEnv("MODULE_RPM", "an RPM with cachefiles.ko, such as kernel-modules-core")
		var err error
		work, err = os.MkdirTemp("", "kmod-sign-el9-")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(os.RemoveAll, work)

		By("installing the verifiers")
		run(ctx, "dnf", "-y", "-q", "install", "rpm-sign", "gnupg2", "openssl", "kmod", "cpio", "diffutils", "xz")

		By("making throwaway keys")
		run(ctx, kmodSign, "init-local", "keys", "private")
		env = []string{"KMOD_SIGN_KEYS=" + in("keys"), "KMOD_SIGN_LOCAL_KEYS=" + in("private")}
		keyID = strings.TrimSpace(run(ctx, kmodSign, "key-id"))
		Expect(keyID).To(MatchRegexp(`^[0-9A-Fa-f]{16}$`))
		Expect(os.Mkdir(in("bin"), 0o755)).To(Succeed())
		Expect(os.Symlink(kmodSign, in("bin/gpg"))).To(Succeed())

		By("taking the module out of " + filepath.Base(moduleRPM))
		run(ctx, "bash", "-c", `rpm2cpio "$1" | cpio -idm --quiet`, "-", moduleRPM)
		err = filepath.WalkDir(in("lib"), func(path string, d fs.DirEntry, err error) error {
			if err == nil && (d.Name() == "cachefiles.ko" || d.Name() == "cachefiles.ko.xz") {
				module, _ = filepath.Rel(work, path)
				return fs.SkipAll
			}
			return err
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(module).NotTo(BeEmpty(), "no cachefiles.ko in %s", moduleRPM)
		if xz, ok := strings.CutSuffix(module, ".xz"); ok {
			run(ctx, "xz", "-d", module)
			module = xz
		}
		if body, _, ok := splitSignature(read(module)); ok {
			write(module, body)
		}
	})

	Describe("OpenPGP, for packages and repodata", func() {
		gpg := func() string { return "__gpg " + in("bin/gpg") }

		It("rpm imports the public key", func(ctx SpecContext) {
			run(ctx, "rpmkeys", "--import", "keys/RPM-GPG-KEY-kmod-cachefiles")
			Expect(strings.ToLower(run(ctx, "rpm", "-q", "gpg-pubkey", "--qf", "%{VERSION}\n"))).
				To(ContainSubstring(strings.ToLower(keyID[8:])))
		})

		It("rpmsign signs with kmod-sign as gpg, and rpm accepts the signature", func(ctx SpecContext) {
			write("pkg.rpm", must(os.ReadFile(moduleRPM)))
			run(ctx, "rpmsign", "--delsign", "pkg.rpm")
			run(ctx, "rpmsign", "--addsign", "--define", gpg(), "--define", "_gpg_name "+keyID, "pkg.rpm")
			Expect(run(ctx, "rpmkeys", "--checksig", "pkg.rpm")).To(ContainSubstring("digests signatures OK"))
			Expect(run(ctx, "rpm", "-qp", "--qf", "%{RSAHEADER:pgpsig}", "pkg.rpm")).To(MatchRegexp(`(?i)key ID %s$`, keyID))
		})

		It("rpmsign fails for another key name, and kmod-sign says which it was asked for", func(ctx SpecContext) {
			write("other.rpm", must(os.ReadFile(moduleRPM)))
			Expect(fails(ctx, "rpmsign", "--addsign", "--define", gpg(), "--define", "_gpg_name someone-else", "other.rpm")).
				To(ContainSubstring(`asked for key "someone-else"`))
		})

		It("gpg verifies an armored detached signature", func(ctx SpecContext) {
			Expect(os.Mkdir(in("gnupg"), 0o700)).To(Succeed())
			env = append(env, "GNUPGHOME="+in("gnupg"))
			run(ctx, "gpg", "--batch", "--quiet", "--import", "keys/RPM-GPG-KEY-kmod-cachefiles")
			write("repomd.xml", []byte("<repomd/>\n"))
			run(ctx, kmodSign, "openpgp", "--armor", "-o", "repomd.xml.asc", "repomd.xml")
			Expect(string(read("repomd.xml.asc"))).To(HavePrefix("-----BEGIN PGP SIGNATURE-----\n"))
			run(ctx, "gpg", "--batch", "--verify", "repomd.xml.asc", "repomd.xml")
		})

		It("gpg rejects that signature for a changed file", func(ctx SpecContext) {
			write("repomd.xml", []byte(`<repomd/>
tampered
`))
			Expect(fails(ctx, "gpg", "--batch", "--verify", "repomd.xml.asc", "repomd.xml")).To(ContainSubstring("BAD signature"))
		})
	})

	Describe("module signatures, for Secure Boot", func() {
		var original []byte // the unsigned module

		BeforeAll(func(ctx SpecContext) {
			original = read(module)

			By("signing a copy with kmod-sign")
			write("ours.ko", original)
			run(ctx, kmodSign, "module", "ours.ko")

			By("installing the kernel-devel of the module's kernel, for sign-file")
			kver := strings.Split(module, "/")[2] // lib/modules/<uname -r>/...
			kver = kver[:strings.LastIndex(kver, ".")]
			if _, _, err := command(ctx, "dnf", "-y", "-q", "install", "kernel-devel-"+kver); err != nil {
				run(ctx, "dnf", "-y", "-q", "install", "kernel-devel")
			}
			signFiles, err := filepath.Glob("/usr/src/kernels/*/scripts/sign-file")
			Expect(err).NotTo(HaveOccurred())
			Expect(signFiles).NotTo(BeEmpty(), "no scripts/sign-file in kernel-devel")

			By("signing a copy with sign-file and the same key")
			run(ctx, "openssl", "x509", "-inform", "DER", "-in", "keys/kmod-cachefiles-mok.der", "-out", "cert.pem")
			write("theirs.ko", original)
			run(ctx, signFiles[0], "sha256", "private/module.pem", "cert.pem", "theirs.ko")

			for _, name := range []string{"ours", "theirs"} {
				body, p7, ok := splitSignature(read(name + ".ko"))
				Expect(ok).To(BeTrue(), "%s.ko is not signed", name)
				write(name+".body", body)
				write(name+".p7s", p7)
			}
		})

		modinfo := func(ctx context.Context, field, file string) string {
			GinkgoHelper()
			return strings.TrimSpace(run(ctx, "modinfo", "-F", field, file))
		}
		cmsVerify := func(ctx context.Context, name string) {
			GinkgoHelper()
			run(ctx, "openssl", "cms", "-verify", "-binary", "-inform", "DER", "-in", name+".p7s", "-content", name+".body",
				"-certfile", "cert.pem", "-CAfile", "cert.pem", "-purpose", "any", "-out", "/dev/null")
		}

		It("names the certificate's issuer as signer, and SHA-256", func(ctx SpecContext) {
			Expect(modinfo(ctx, "signer", "ours.ko")).To(Equal("kmod-cachefiles module signing key (kimsondrup)"))
			Expect(modinfo(ctx, "sig_hashalgo", "ours.ko")).To(Equal("sha256"))
		})

		It("leaves the module itself as it was", func() {
			Expect(bytes.Equal(read("ours.body"), original)).To(BeTrue(), "the signed module's body differs from the unsigned module")
		})

		It("refuses to sign a module that is signed already, and leaves it alone", func(ctx SpecContext) {
			before := read("ours.ko")
			Expect(fails(ctx, kmodSign, "module", "ours.ko")).To(ContainSubstring("the module is already signed"))
			Expect(bytes.Equal(read("ours.ko"), before)).To(BeTrue(), "the signed module changed")
		})

		It("openssl verifies the PKCS#7 against the certificate", func(ctx SpecContext) {
			cmsVerify(ctx, "ours")
		})

		It("is the signature sign-file makes with the same key", func(ctx SpecContext) {
			// sign-file was used right: its module checks out the same way.
			Expect(bytes.Equal(read("theirs.body"), original)).To(BeTrue(), "sign-file changed the module body")
			cmsVerify(ctx, "theirs")
			// RSA PKCS#1 v1.5 is deterministic: the same signature bytes prove
			// kmod-sign signs exactly what sign-file signs.
			Expect(modinfo(ctx, "sig_key", "ours.ko")).To(Equal(modinfo(ctx, "sig_key", "theirs.ko")))
			Expect(modinfo(ctx, "signature", "ours.ko")).To(Equal(modinfo(ctx, "signature", "theirs.ko")))
		})

		It("differs from sign-file's PKCS#7 only by carrying the certificate", func(ctx SpecContext) {
			printed := func(name string) []string {
				return strings.Split(run(ctx, "openssl", "cms", "-cmsout", "-print", "-inform", "DER", "-in", name+".p7s"), "\n")
			}
			ours, _ := cutBlock(printed("ours"), "certificates:")
			theirs, theirCerts := cutBlock(printed("theirs"), "certificates:")
			// sign-file leaves the certificates out; smallstep/pkcs7 always
			// adds the signer's.
			Expect(theirCerts).To(Equal([]string{"<ABSENT>"}), "sign-file's certificates")
			Expect(ours).To(Equal(theirs), "the PKCS#7 but its certificates")

			By("reading the certificates ours carries")
			var certs [][]byte
			rest := []byte(run(ctx, "openssl", "pkcs7", "-inform", "DER", "-in", "ours.p7s", "-print_certs"))
			for b, r := pem.Decode(rest); b != nil; b, r = pem.Decode(r) {
				certs = append(certs, b.Bytes)
			}
			Expect(certs).To(Equal([][]byte{read("keys/kmod-cachefiles-mok.der")}), "the certificates in ours.p7s")
		})
	})
})

// cutBlock returns lines without the block under the line whose text is
// header (every line after it that is blank or indented deeper), and that
// block's lines that are not blank, without their indentation.
func cutBlock(lines []string, header string) (rest, block []string) {
	indent := func(l string) int { return len(l) - len(strings.TrimLeft(l, " ")) }
	for i, l := range lines {
		if strings.TrimSpace(l) != header {
			continue
		}
		j := i + 1
		for ; j < len(lines) && (strings.TrimSpace(lines[j]) == "" || indent(lines[j]) > indent(l)); j++ {
			if t := strings.TrimSpace(lines[j]); t != "" {
				block = append(block, t)
			}
		}
		return append(slices.Clone(lines[:i+1]), lines[j:]...), block
	}
	return lines, nil
}

func must[T any](v T, err error) T {
	GinkgoHelper()
	Expect(err).NotTo(HaveOccurred())
	return v
}
