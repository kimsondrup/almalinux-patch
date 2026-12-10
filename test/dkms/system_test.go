//go:build dkms

package dkms_test

import (
	"bytes"
	"context"
	"crypto/x509"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// command runs name and returns its stdout and stderr.
func command(ctx context.Context, name string, args ...string) (stdout, stderr string, err error) {
	var out, errOut bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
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
	b, err := os.ReadFile(name)
	Expect(err).NotTo(HaveOccurred())
	return string(b)
}

func srcversion(ctx context.Context, module string) string {
	GinkgoHelper()
	return strings.TrimSpace(run(ctx, "modinfo", "-F", "srcversion", module))
}

// moduleIn extracts cachefiles.ko from a binary package into a temporary
// directory and returns its path.
func moduleIn(ctx context.Context, rpm string) string {
	GinkgoHelper()
	dir := GinkgoT().TempDir()
	run(ctx, "sh", "-c", `cd "$1" && rpm2cpio "$2" | cpio -idm --quiet '*/cachefiles.ko'`, "sh", dir, rpm)
	matches, err := filepath.Glob(filepath.Join(dir, "lib/modules/*/extra/cachefiles/cachefiles.ko"))
	Expect(err).NotTo(HaveOccurred())
	Expect(matches).To(HaveLen(1), "cachefiles.ko in %s", rpm)
	return matches[0]
}

// dkmsStatus returns what dkms says of the cachefiles module.
func dkmsStatus(ctx context.Context) string {
	GinkgoHelper()
	return strings.TrimSpace(run(ctx, "dkms", "status", "-m", "cachefiles"))
}

// installedStatus is what dkms status says of a version of the module
// installed for the kernel, with AlmaLinux's own module kept aside.
func installedStatus(version string) string {
	return fmt.Sprintf("cachefiles/%s, %s, %s: installed (Original modules exist)", version, kernel, arch)
}

// builtLog returns the build log dkms keeps of the last successful build of
// a version for the kernel, failedLog that of a build that failed.
func builtLog(version string) string {
	GinkgoHelper()
	return readFile(filepath.Join("/var/lib/dkms/cachefiles", version, kernel, arch, "log/make.log"))
}

func failedLog(version string) string {
	GinkgoHelper()
	return readFile(filepath.Join("/var/lib/dkms/cachefiles", version, "build/make.log"))
}

// serial returns the serial number of a DER certificate in hex capitals,
// without leading zeros. sign-file names the signer of a module by issuer
// and serial number, and modinfo prints that serial as a module's sig_key.
func serial(der []byte) string {
	GinkgoHelper()
	cert, err := x509.ParseCertificate(der)
	Expect(err).NotTo(HaveOccurred())
	return fmt.Sprintf("%X", cert.SerialNumber)
}

// sigKey returns a module's sig_key as serial returns a serial number:
// modinfo prints it as colon-separated bytes, which may start with zeros.
func sigKey(ctx context.Context, module string) string {
	GinkgoHelper()
	key := strings.TrimSpace(run(ctx, "modinfo", "-F", "sig_key", module))
	return strings.TrimLeft(strings.ReplaceAll(key, ":", ""), "0")
}

// replaceFile writes content to name and puts the file's own content back
// when the spec ends.
func replaceFile(name string, content []byte) {
	GinkgoHelper()
	old, err := os.ReadFile(name)
	Expect(err).NotTo(HaveOccurred())
	info, err := os.Stat(name)
	Expect(err).NotTo(HaveOccurred())
	Expect(os.WriteFile(name, content, info.Mode())).To(Succeed())
	DeferCleanup(os.WriteFile, name, old, info.Mode())
}
