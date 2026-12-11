//go:build dkms

package dkms_test

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
	run(ctx, "sh", "-c", `rpm2cpio "$2" | (cd "$1" && cpio -idm --quiet '*/cachefiles.ko')`, "sh", dir, rpm)
	matches, err := filepath.Glob(filepath.Join(dir, "lib/modules/*/extra/cachefiles/cachefiles.ko"))
	Expect(err).NotTo(HaveOccurred())
	Expect(matches).To(HaveLen(1), "cachefiles.ko in %s", rpm)
	return matches[0]
}

// fileDigests returns the digest of each file a package holds, by its path:
// an empty one for a directory.
func fileDigests(ctx context.Context, rpm string) map[string]string {
	GinkgoHelper()
	digests := map[string]string{}
	for line := range strings.Lines(run(ctx, "rpm", "-qp", "--qf", `[%{FILENAMES} %{FILEDIGESTS}\n]`, rpm)) {
		file, digest, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		digests[file] = digest
	}
	return digests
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
// a version for the kernel, failedLog that of a build that failed: what
// build.sh printed.
func builtLog(version string) string {
	GinkgoHelper()
	return readFile(filepath.Join("/var/lib/dkms/cachefiles", version, kernel, arch, "log/make.log"))
}

func failedLog(version string) string {
	GinkgoHelper()
	return readFile(failedLogPath(version))
}

func failedLogPath(version string) string {
	return filepath.Join("/var/lib/dkms/cachefiles", version, "build/make.log")
}

// lastFailedLog returns, for the failure message of a module dkms did not
// install, the log of its failed build, or that dkms kept none.
func lastFailedLog(version string) string {
	log, err := os.ReadFile(failedLogPath(version))
	if errors.Is(err, fs.ErrNotExist) {
		return "dkms did not install the module, and kept no log of a failed build"
	} else if err != nil {
		return err.Error()
	}
	return "dkms did not install the module; the log of its failed build:\n" + string(log)
}

// build has dkms build the module of the package under test for the kernel
// again, and fails the spec with build.sh's log if the build fails.
func build(ctx context.Context) {
	GinkgoHelper()
	out, errOut, err := command(ctx, "dkms", "build", "--force", "-m", "cachefiles", "-v", version, "-k", kernel)
	if err != nil {
		log, _ := os.ReadFile(failedLogPath(version))
		Fail(fmt.Sprintf(`dkms build: %v
%s%s
build.sh's log:
%s`, err, out, errOut, log))
	}
}

// expectRefusal runs a build that must fail, and expects build.sh to have
// died for reason: one refusal, and the last line it printed, which dkms
// follows with a blank line and the exit code. A build that went on past a
// refusal would print more, an error of a command or another refusal.
func expectRefusal(ctx context.Context, reason string) {
	GinkgoHelper()
	fails(ctx, "dkms", "build", "--force", "-m", "cachefiles", "-v", version, "-k", kernel)
	log := failedLog(version)
	lines := strings.Split(log, "\n")
	end := slices.IndexFunc(lines, func(line string) bool { return strings.HasPrefix(line, "# exit code:") })
	Expect(end).To(BeNumerically(">", 0), "no exit code in build.sh's log:\n%s", log)
	printed := lines[:end]
	for len(printed) > 0 && printed[len(printed)-1] == "" {
		printed = printed[:len(printed)-1]
	}
	var errs []string
	for _, line := range printed {
		if strings.HasPrefix(line, "ERROR: ") {
			errs = append(errs, line)
		}
	}
	Expect(errs).To(HaveExactElements(ContainSubstring(reason)), "build.sh's log:\n%s", log)
	Expect(printed[len(printed)-1]).To(Equal(errs[0]), "build.sh went on after its refusal:\n%s", log)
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
