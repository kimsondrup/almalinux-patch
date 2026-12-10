//go:build dkms

package dkms_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestDKMS(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "cachefiles-dkms on AlmaLinux 9")
}

// Set in the BeforeSuite, from the environment the dkms job gives (doc.go).
var (
	kernel   string // the kernel to install, as uname -r says it
	arch     string // its architecture
	minor    string // its AlmaLinux release, 9.9 for el9_9
	dkmsRPM  string // the package under test
	nextRPM  string // the same package with a higher version, to upgrade to
	kmodRPM  string // the binary package of the kernel, from the same commit
	version  string // dkmsRPM's version, which is the module's in dkms
	next     string // nextRPM's version
	ours     string // where dkms installs the module
	kept     string // where dkms keeps AlmaLinux's module while ours is installed
	theirs   string // AlmaLinux's module's srcversion, set when it is kept
	kernelRE = regexp.MustCompile(`^([0-9.]+-[0-9.]+\.el([0-9]+)_([0-9]+))\.(x86_64|aarch64)$`)
)

var _ = BeforeSuite(func(ctx SpecContext) {
	Expect(os.Geteuid()).To(BeZero(), "run as root, in a fresh almalinux:9 container")
	Expect(readFile("/etc/almalinux-release")).To(HavePrefix("AlmaLinux release 9"))
	kernel = os.Getenv("KMOD_KERNEL")
	dkmsRPM = os.Getenv("DKMS_RPM")
	nextRPM = os.Getenv("DKMS_RPM_NEXT")
	kmodRPM = os.Getenv("KMOD_RPM")
	for name, value := range map[string]string{"KMOD_KERNEL": kernel, "DKMS_RPM": dkmsRPM, "DKMS_RPM_NEXT": nextRPM, "KMOD_RPM": kmodRPM} {
		Expect(value).NotTo(BeEmpty(), "set %s (doc.go)", name)
	}
	m := kernelRE.FindStringSubmatch(kernel)
	Expect(m).NotTo(BeNil(), "KMOD_KERNEL %q is not an AlmaLinux 9 kernel as uname -r says it", kernel)
	arch, minor = m[4], m[2]+"."+m[3]
	Expect(filepath.Join("/lib/modules", kernel)).NotTo(BeADirectory(), "the kernel is installed already: run in a fresh container")
	version = strings.TrimSpace(run(ctx, "rpm", "-qp", "--qf", "%{VERSION}", dkmsRPM))
	next = strings.TrimSpace(run(ctx, "rpm", "-qp", "--qf", "%{VERSION}", nextRPM))
	cmp := run(ctx, "rpm", "--eval", "%{lua:print(rpm.vercmp('"+next+"', '"+version+"'))}")
	Expect(strings.TrimSpace(cmp)).To(Equal("1"), "DKMS_RPM_NEXT's version %s is not higher than DKMS_RPM's %s", next, version)
	ours = filepath.Join("/lib/modules", kernel, "extra/cachefiles.ko.xz")
	kept = filepath.Join("/var/lib/dkms/cachefiles/original_module", kernel, arch, "cachefiles.ko.xz")
})

var _ = Describe("cachefiles-dkms", Ordered, func() {
	It("installs with no kernel to build the module for", func(ctx SpecContext) {
		run(ctx, "dnf", "-y", "install", dkmsRPM)
		Expect(dkmsStatus(ctx)).To(Equal("cachefiles/" + version + ": added"))
	})

	It("builds the module from AlmaLinux's source when a kernel is installed", func(ctx SpecContext) {
		installKernel(ctx)
		Expect(dkmsStatus(ctx)).To(Equal(installedStatus(version)))
		Expect(kept).To(BeAnExistingFile(), "dkms did not keep AlmaLinux's module aside")
		theirs = srcversion(ctx, kept)
		log := builtLog(version)
		Expect(log).To(ContainSubstring("kernel-" + strings.TrimSuffix(kernel, "."+arch) + ".src.rpm: digests signatures OK"))
		Expect(log).To(ContainSubstring("srcversion " + theirs + " matches AlmaLinux's cachefiles.ko"))
		Expect(run(ctx, "modprobe", "-S", kernel, "--show-depends", "cachefiles")).To(ContainSubstring("insmod " + ours + " "))
	})

	It("has the source of the binary package's module", func(ctx SpecContext) {
		Expect(srcversion(ctx, ours)).To(Equal(srcversion(ctx, moduleIn(ctx, kmodRPM))))
		Expect(srcversion(ctx, ours)).NotTo(Equal(theirs), "the module has AlmaLinux's srcversion: it is not patched")
	})

	It("is signed with dkms's own key", func(ctx SpecContext) {
		Expect(strings.TrimSpace(run(ctx, "modinfo", "-F", "signer", ours))).To(Equal("DKMS module signing key"))
		cert, err := os.ReadFile("/var/lib/dkms/mok.pub")
		Expect(err).NotTo(HaveOccurred())
		Expect(sigKey(ctx, ours)).To(Equal(serial(cert)), "the module is not signed with /var/lib/dkms/mok.pub's key")
	})

	// The system's rpm database holds EPEL's key, which dnf imported for
	// dkms: a check against it would take EPEL's packages for AlmaLinux's.
	It("takes a source RPM only with AlmaLinux's signature", func(ctx SpecContext) {
		dir := GinkgoT().TempDir()
		run(ctx, "dnf", "-q", "download", "--destdir", dir, "dkms", "tzdata")
		epel, alma := glob(dir, "dkms-*.rpm"), glob(dir, "tzdata-*.rpm")
		Expect(run(ctx, "rpmkeys", "--checksig", epel)).To(HaveSuffix(": digests signatures OK\n"), "the system's database does not take EPEL's signature")
		check := `source "$1" && check_alma_signature "$2"`
		lib := filepath.Join("/usr/src/cachefiles-"+version, "cachefiles-source.sh")
		Expect(fails(ctx, "bash", "-c", check, "bash", lib, epel)).To(ContainSubstring(epel + " is not signed by AlmaLinux"))
		Expect(fails(ctx, "bash", "-c", check, "bash", lib, dkmsRPM)).To(ContainSubstring(dkmsRPM + " is not signed by AlmaLinux"))
		run(ctx, "bash", "-c", check, "bash", lib, alma)
	})

	It("does not build the module beside the binary package's", func(ctx SpecContext) {
		run(ctx, "dnf", "-y", "--nogpgcheck", "install", kmodRPM)
		DeferCleanup(func(ctx SpecContext) { run(ctx, "dnf", "-y", "remove", "kmod-cachefiles-"+kernel) })
		fails(ctx, "dkms", "build", "--force", "-m", "cachefiles", "-v", version, "-k", kernel)
		Expect(failedLog(version)).To(ContainSubstring("kmod-cachefiles-" + kernel + ", the binary package, installs the patched module for this kernel"))
	})

	It("refuses a source that is not that of the kernel's own module", func(ctx SpecContext) {
		// Ours, in the place of AlmaLinux's: a module of another srcversion.
		module, err := os.ReadFile(ours)
		Expect(err).NotTo(HaveOccurred())
		replaceFile(kept, module)
		fails(ctx, "dkms", "build", "--force", "-m", "cachefiles", "-v", version, "-k", kernel)
		Expect(failedLog(version)).To(ContainSubstring("does not match AlmaLinux's cachefiles.ko (" + srcversion(ctx, ours) + ")"))
	})

	It("downloads the source RPM from the vault when the machine has no baseos-source", func(ctx SpecContext) {
		repo := repoFileOf(ctx, "baseos-source")
		content := readFile(repo)
		replaceFile(repo, []byte(strings.Replace(content, "[baseos-source]", "[baseos-source-hidden-by-the-dkms-specs]", 1)))
		run(ctx, "dkms", "build", "--force", "-m", "cachefiles", "-v", version, "-k", kernel)
		log := builtLog(version)
		Expect(log).To(ContainSubstring("Not in baseos-source; downloading it from https://vault.almalinux.org/" + minor + "/BaseOS/Source/"))
		Expect(log).To(ContainSubstring("srcversion " + theirs + " matches AlmaLinux's cachefiles.ko"))
	})

	It("upgrades to a newer package, which builds the module again", func(ctx SpecContext) {
		run(ctx, "dnf", "-y", "install", nextRPM)
		Expect(dkmsStatus(ctx)).To(Equal(installedStatus(next)))
		Expect(builtLog(next)).To(ContainSubstring("srcversion " + theirs + " matches AlmaLinux's cachefiles.ko"))
		Expect(srcversion(ctx, ours)).To(Equal(srcversion(ctx, moduleIn(ctx, kmodRPM))))
	})

	It("takes the module out with the package and gives the kernel its own back", func(ctx SpecContext) {
		// dnf removes dkms as well, which only the package needed
		run(ctx, "dnf", "-y", "remove", "cachefiles-dkms")
		Expect("/var/lib/dkms/cachefiles/"+next).NotTo(BeADirectory(), "dkms still has the module")
		Expect(ours).NotTo(BeAnExistingFile())
		own := filepath.Join("/lib/modules", kernel, "kernel/fs/cachefiles/cachefiles.ko.xz")
		Expect(run(ctx, "modprobe", "-S", kernel, "--show-depends", "cachefiles")).To(ContainSubstring("insmod " + own + " "))
		Expect(srcversion(ctx, own)).To(Equal(theirs))
	})
})

// installKernel installs the kernel and its kernel-devel as dnf upgrade
// would, kernel-devel-matched pinning the kernel-devel that dkms pulls in
// to this kernel's. A kernel of an older release is on the vault only.
func installKernel(ctx SpecContext) {
	GinkgoHelper()
	kver := strings.TrimSuffix(kernel, "."+arch)
	args := []string{"-y", "install"}
	for _, repo := range []string{"BaseOS", "AppStream"} {
		id := "vault-" + strings.ToLower(repo)
		args = append(args,
			"--repofrompath="+id+",https://vault.almalinux.org/"+minor+"/"+repo+"/"+arch+"/os/",
			"--setopt="+id+".gpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-AlmaLinux-9",
			// the vault has the binary packages of older releases alone
			"--setopt="+id+".skip_if_unavailable=1")
	}
	args = append(args, "kernel-core-"+kver, "kernel-devel-"+kver, "kernel-devel-matched-"+kver)
	run(ctx, "dnf", args...)
}

// repoFileOf returns the .repo file that defines a repository.
func repoFileOf(ctx SpecContext, id string) string {
	GinkgoHelper()
	files, err := filepath.Glob("/etc/yum.repos.d/*.repo")
	Expect(err).NotTo(HaveOccurred())
	var defining []string
	for _, f := range files {
		if strings.Contains(readFile(f), "["+id+"]\n") {
			defining = append(defining, f)
		}
	}
	Expect(defining).To(HaveLen(1), "the .repo files that define %s", id)
	return defining[0]
}

func glob(dir, pattern string) string {
	GinkgoHelper()
	matches, err := filepath.Glob(filepath.Join(dir, pattern))
	Expect(err).NotTo(HaveOccurred())
	Expect(matches).To(HaveLen(1), "%s in %s", pattern, dir)
	return matches[0]
}
