//go:build vm

package vm_test

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// command runs name and returns its stdout and stderr.
func command(ctx context.Context, name string, args ...string) (stdout, stderr string, err error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	return out.String(), errOut.String(), err
}

// run runs a command that must succeed and returns its stdout.
func run(ctx context.Context, name string, args ...string) string {
	GinkgoHelper()
	out, errOut, err := command(ctx, name, args...)
	if err != nil {
		Fail(fmt.Sprintf(`%s %s: %v
stdout:
%s
stderr:
%s`, name, strings.Join(args, " "), err, out, errOut))
	}
	return out
}

// fails runs a command that must fail and returns its stdout and stderr.
func fails(ctx context.Context, name string, args ...string) string {
	GinkgoHelper()
	out, errOut, err := command(ctx, name, args...)
	if err == nil {
		Fail(fmt.Sprintf(`%s %s succeeded
stdout:
%s
stderr:
%s`, name, strings.Join(args, " "), out, errOut))
	}
	return out + errOut
}

func readFile(name string) string {
	GinkgoHelper()
	data, err := os.ReadFile(name)
	Expect(err).NotTo(HaveOccurred())
	return string(data)
}

func runningKernel(ctx context.Context) string {
	GinkgoHelper()
	return strings.TrimSpace(run(ctx, "uname", "-r"))
}

// secureBoot reports the firmware's SecureBoot variable: 4 bytes of
// attributes, then 1 for on.
func secureBoot() bool {
	GinkgoHelper()
	v := readFile("/sys/firmware/efi/efivars/SecureBoot-8be4df61-93ca-11d2-aa0d-00e098032b8c")
	Expect(v).To(HaveLen(5), "the SecureBoot variable")
	return v[4] == 1
}

// lockdown returns the kernel's lockdown mode, the one in brackets.
func lockdown() string {
	GinkgoHelper()
	modes := readFile("/sys/kernel/security/lockdown")
	_, rest, ok := strings.Cut(modes, "[")
	mode, _, ok2 := strings.Cut(rest, "]")
	Expect(ok && ok2).To(BeTrue(), "lockdown: %q", modes)
	return mode
}

// kernelLog returns this boot's kernel messages.
func kernelLog(ctx context.Context) string {
	GinkgoHelper()
	return run(ctx, "journalctl", "-k", "-b", "--no-pager", "-o", "cat")
}

// keyDescription returns how the kernel names the key of the certificate:
// its subject, "O: CN" for a common name that does not start like the
// organization (x509_fabricate_name in crypto/asymmetric_keys/
// x509_cert_parser.c), and its subject key ID (x509_public_key.c). It names
// this very certificate, not only one of the same subject.
func keyDescription(der []byte) string {
	GinkgoHelper()
	cert, err := x509.ParseCertificate(der)
	Expect(err).NotTo(HaveOccurred())
	Expect(cert.Subject.Organization).To(HaveLen(1), "the certificate's organizations")
	return cert.Subject.Organization[0] + ": " + cert.Subject.CommonName + ": " + hex.EncodeToString(cert.SubjectKeyId)
}

func srcversion(ctx context.Context, module string) string {
	GinkgoHelper()
	return strings.TrimSpace(run(ctx, "modinfo", "-F", "srcversion", module))
}

// loadedSrcversion returns the srcversion of the cachefiles module loaded.
func loadedSrcversion() string {
	GinkgoHelper()
	return strings.TrimSpace(readFile("/sys/module/cachefiles/srcversion"))
}

// loadDependencies loads the modules module depends on, which insmod does
// not.
func loadDependencies(ctx context.Context, module string) {
	GinkgoHelper()
	for dep := range strings.SplitSeq(strings.TrimSpace(run(ctx, "modinfo", "-F", "depends", module)), ",") {
		if dep != "" {
			run(ctx, "modprobe", dep)
		}
	}
}

// unloadCachefiles stops cachefilesd, which holds the module, and unloads
// cachefiles if it is loaded.
func unloadCachefiles(ctx context.Context) {
	GinkgoHelper()
	run(ctx, "systemctl", "stop", "cachefilesd")
	if _, err := os.Stat("/sys/module/cachefiles"); err == nil {
		run(ctx, "rmmod", "cachefiles")
	}
}

// taintedUnsigned reports TAINT_UNSIGNED_MODULE (E): a module was loaded
// without a valid signature.
func taintedUnsigned() bool {
	GinkgoHelper()
	taint, err := strconv.Atoi(strings.TrimSpace(readFile("/proc/sys/kernel/tainted")))
	Expect(err).NotTo(HaveOccurred())
	return taint&(1<<13) != 0
}

// magic ends a signed module (include/linux/module_signature.h).
const magic = "~Module signature appended~\n"

// withoutSignature writes a copy of the signed module without its
// signature to a temporary file, labelled as the kernel's modules are, and
// returns its path. A signed module ends in PKCS#7 | struct
// module_signature (12 bytes, the PKCS#7's length big-endian in the last
// 4) | magic.
func withoutSignature(ctx context.Context, module string) string {
	GinkgoHelper()
	data, err := os.ReadFile(module)
	Expect(err).NotTo(HaveOccurred())
	Expect(bytes.HasSuffix(data, []byte(magic))).To(BeTrue(), "%s is not signed", module)
	end := len(data) - 12 - len(magic)
	n := int(binary.BigEndian.Uint32(data[end+8 : end+12]))
	Expect(n).To(BeNumerically("<=", end))
	stripped := filepath.Join(GinkgoT().TempDir(), filepath.Base(module))
	Expect(os.WriteFile(stripped, data[:end-n], 0o644)).To(Succeed())
	// With the temporary directory's label, insmod fails with EACCES
	// before the kernel looks for a signature: SELinux lets it load only
	// files labelled as modules.
	run(ctx, "chcon", "-t", "modules_object_t", stripped)
	return stripped
}
