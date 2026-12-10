//go:build dkms

package dkms_test

import (
	"fmt"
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
	kver     string // the kernel's version-release, without the architecture
	arch     string // its architecture
	minor    string // its AlmaLinux release, 9.9 for el9_9
	dkmsRPM  string // the package under test
	nextRPM  string // the same package with a higher version, to upgrade to
	kmodRPM  string // the binary package of the kernel, from the same commit
	version  string // dkmsRPM's version, which is the module's in dkms
	next     string // nextRPM's version
	ours     string // where dkms installs the module
	kept     string // where dkms keeps AlmaLinux's module while ours is installed
	cache    string // where build.sh keeps the kernel's source, proven
	theirs   string // AlmaLinux's module's srcversion, set when it is kept
	kernelRE = regexp.MustCompile(`^(([0-9.]+)-([0-9.]+\.el([0-9]+)_([0-9]+)))\.(x86_64|aarch64)$`)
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
	// The specs run commands in other directories.
	for _, rpm := range []*string{&dkmsRPM, &nextRPM, &kmodRPM} {
		abs, err := filepath.Abs(*rpm)
		Expect(err).NotTo(HaveOccurred())
		Expect(abs).To(BeAnExistingFile())
		*rpm = abs
	}
	m := kernelRE.FindStringSubmatch(kernel)
	Expect(m).NotTo(BeNil(), "KMOD_KERNEL %q is not an AlmaLinux 9 kernel as uname -r says it", kernel)
	kver, arch, minor = m[1], m[6], m[4]+"."+m[5]
	Expect(filepath.Join("/lib/modules", kernel)).NotTo(BeADirectory(), "the kernel is installed already: run in a fresh container")
	version = strings.TrimSpace(run(ctx, "rpm", "-qp", "--qf", "%{VERSION}", dkmsRPM))
	next = strings.TrimSpace(run(ctx, "rpm", "-qp", "--qf", "%{VERSION}", nextRPM))
	cmp := run(ctx, "rpm", "--eval", "%{lua:print(rpm.vercmp('"+next+"', '"+version+"'))}")
	Expect(strings.TrimSpace(cmp)).To(Equal("1"), "DKMS_RPM_NEXT's version %s is not higher than DKMS_RPM's %s", next, version)
	ours = filepath.Join("/lib/modules", kernel, "extra/cachefiles.ko.xz")
	kept = filepath.Join("/var/lib/dkms/cachefiles/original_module", kernel, arch, "cachefiles.ko.xz")
	cache = filepath.Join("/var/cache/cachefiles-dkms", kernel)
})

// The specs run in order on one machine, each from the state the one before
// left. A refused build is a forced build that fails: dkms then has no build
// of the module for the kernel, though the module stays installed. The vault
// spec builds it again, and the upgrade takes it out and installs the next
// version's. A refusal is the one line build.sh's die printed: a build that
// went on past it would print another, or none.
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
		Expect(log).To(ContainSubstring("kernel-" + kver + ".src.rpm: digests signatures OK"))
		Expect(log).To(ContainSubstring("srcversion " + theirs + " matches AlmaLinux's cachefiles.ko"))
		Expect(run(ctx, "modprobe", "-S", kernel, "--show-depends", "cachefiles")).To(ContainSubstring("insmod " + ours + " "))
		Expect(filepath.Join(cache, "fs/cachefiles/Makefile")).To(BeAnExistingFile(), "build.sh did not keep the source")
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

	It("builds it again from the source it kept, without the network", func(ctx SpecContext) {
		blockDownloads(ctx)
		// the source kept for a kernel no longer installed
		gone := filepath.Join("/var/cache/cachefiles-dkms", "5.14.0-1.1.el9_9."+arch)
		Expect(os.MkdirAll(filepath.Join(gone, "fs/cachefiles"), 0o755)).To(Succeed())
		build(ctx)
		log := builtLog(version)
		Expect(log).To(ContainSubstring("AlmaLinux's fs/cachefiles of " + kver + " from " + cache))
		Expect(log).To(ContainSubstring("srcversion " + theirs + " matches AlmaLinux's cachefiles.ko"))
		Expect(cache).To(BeADirectory(), "build.sh did not keep the source for the next build")
		Expect(gone).NotTo(BeADirectory(), "the source of a kernel no longer installed is still kept")
	})

	It("refuses a source that is not that of the kernel's own module, and does not keep it", func(ctx SpecContext) {
		// Ours, in the place of AlmaLinux's: a module of another srcversion.
		module, err := os.ReadFile(ours)
		Expect(err).NotTo(HaveOccurred())
		replaceFile(kept, module)
		Expect(refusedBuild(ctx)).To(HaveExactElements(ContainSubstring("does not match AlmaLinux's cachefiles.ko (" + srcversion(ctx, ours) + ")")))
		Expect(cache).NotTo(BeADirectory(), "the source that failed the comparison is still kept")
	})

	It("does not build the module beside the binary package's", func(ctx SpecContext) {
		run(ctx, "dnf", "-y", "--nogpgcheck", "install", kmodRPM)
		DeferCleanup(func(ctx SpecContext) { run(ctx, "dnf", "-y", "remove", "kmod-cachefiles-"+kernel) })
		Expect(refusedBuild(ctx)).To(HaveExactElements(ContainSubstring("kmod-cachefiles-" + kernel + ", the binary package, installs the patched module for this kernel")))
	})

	// The system's rpm database holds EPEL's key, which dnf imported for
	// dkms: a check against it would take EPEL's packages for AlmaLinux's.
	It("takes a package only with AlmaLinux's signature", func(ctx SpecContext) {
		dir := GinkgoT().TempDir()
		run(ctx, "dnf", "-q", "download", "--destdir", dir, "dkms", "tzdata")
		epel, alma := glob(dir, "dkms-*.rpm"), glob(dir, "tzdata-*.rpm")
		Expect(run(ctx, "rpmkeys", "--checksig", epel)).To(HaveSuffix(": digests signatures OK\n"), "the system's database does not take EPEL's signature")
		check := `source "$1" && check_alma_signature "$2"`
		lib := filepath.Join("/usr/src/cachefiles-"+version, "cachefiles-source.sh")
		Expect(fails(ctx, "bash", "-c", check, "bash", lib, epel)).To(ContainSubstring(epel + " is not signed by AlmaLinux"))
		// the package under test has no signature
		Expect(fails(ctx, "bash", "-c", check, "bash", lib, dkmsRPM)).To(ContainSubstring(dkmsRPM + " is not signed by AlmaLinux"))
		run(ctx, "bash", "-c", check, "bash", lib, alma)
	})

	It("refuses a source RPM without AlmaLinux's signature from baseos-source", func(ctx SpecContext) {
		// so that the build downloads the source RPM
		Expect(os.RemoveAll(cache)).To(Succeed())
		serveStandIn(ctx)
		Expect(refusedBuild(ctx)).To(HaveExactElements(ContainSubstring("/kernel-" + kver + ".src.rpm is not signed by AlmaLinux")))
		Expect(failedLog(version)).NotTo(ContainSubstring("Not in baseos-source"), "the stand-in was not downloaded")
	})

	It("downloads the source RPM from the vault when the machine has no baseos-source, kernels excluded or not", func(ctx SpecContext) {
		// so that the build downloads the source RPM
		Expect(os.RemoveAll(cache)).To(Succeed())
		hideBaseosSource(ctx)
		replaceFile("/etc/dnf/dnf.conf", []byte(readFile("/etc/dnf/dnf.conf")+"exclude=kernel*\n"))
		build(ctx)
		log := builtLog(version)
		Expect(log).To(ContainSubstring("Not in baseos-source; downloading it from https://vault.almalinux.org/" + minor + "/BaseOS/Source/"))
		Expect(log).To(ContainSubstring("kernel-" + kver + ".src.rpm: digests signatures OK"))
		Expect(log).To(ContainSubstring("srcversion " + theirs + " matches AlmaLinux's cachefiles.ko"))
	})

	It("upgrades to a newer package without the network, which builds the module again from the source kept", func(ctx SpecContext) {
		blockDownloads(ctx)
		run(ctx, "dnf", "-y", "--disablerepo=*", "install", nextRPM)
		Expect(dkmsStatus(ctx)).To(Equal(installedStatus(next)))
		log := builtLog(next)
		Expect(log).To(ContainSubstring("AlmaLinux's fs/cachefiles of " + kver + " from " + cache))
		Expect(log).To(ContainSubstring("srcversion " + theirs + " matches AlmaLinux's cachefiles.ko"))
		Expect(srcversion(ctx, ours)).To(Equal(srcversion(ctx, moduleIn(ctx, kmodRPM))))
	})

	It("takes the module out with the package and gives the kernel its own back", func(ctx SpecContext) {
		// dnf removes dkms as well, which only the package needed
		run(ctx, "dnf", "-y", "remove", "cachefiles-dkms")
		Expect("/var/lib/dkms/cachefiles/"+next).NotTo(BeADirectory(), "dkms still has the module")
		Expect(ours).NotTo(BeAnExistingFile())
		Expect("/var/cache/cachefiles-dkms").NotTo(BeADirectory(), "the source build.sh kept is still there")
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

// blockDownloads sends dnf's downloads to a proxy that is not there, until
// the spec ends, and checks that dnf then reaches no repository.
func blockDownloads(ctx SpecContext) {
	GinkgoHelper()
	replaceFile("/etc/dnf/dnf.conf", []byte(readFile("/etc/dnf/dnf.conf")+"proxy=http://127.0.0.1:9\n"))
	Expect(fails(ctx, "dnf", "-q", "--refresh", "--disablerepo=*", "--enablerepo=baseos-source", "makecache")).
		To(ContainSubstring("Failed to download metadata for repo 'baseos-source'"))
}

// hideBaseosSource renames the baseos-source repository in its .repo file
// until the spec ends, so that dnf knows no repository of that name.
func hideBaseosSource(ctx SpecContext) {
	GinkgoHelper()
	repo := repoFileOf(ctx, "baseos-source")
	replaceFile(repo, []byte(strings.Replace(readFile(repo), "[baseos-source]", "[baseos-source-hidden-by-the-dkms-specs]", 1)))
}

// serveStandIn serves as baseos-source, until the spec ends, a source RPM
// with the kernel's name, version and release, which AlmaLinux did not sign.
func serveStandIn(ctx SpecContext) {
	GinkgoHelper()
	run(ctx, "dnf", "-y", "-q", "install", "createrepo_c")
	dir := GinkgoT().TempDir()
	base, release, _ := strings.Cut(kver, "-")
	spec := filepath.Join(dir, "kernel.spec")
	Expect(os.WriteFile(spec, []byte(fmt.Sprintf(`Name: kernel
Version: %s
Release: %s
Summary: Not AlmaLinux's kernel
License: GPL-2.0-only

%%description
Stands in for AlmaLinux's kernel source RPM, without its signature.
`, base, release)), 0o644)).To(Succeed())
	repo := filepath.Join(dir, "repo")
	run(ctx, "rpmbuild", "-bs", "--define", "_topdir "+dir, "--define", "_srcrpmdir "+repo, spec)
	Expect(filepath.Join(repo, "kernel-"+kver+".src.rpm")).To(BeAnExistingFile())
	run(ctx, "createrepo_c", "-q", repo)
	hideBaseosSource(ctx)
	file := "/etc/yum.repos.d/cachefiles-dkms-specs.repo"
	Expect(os.WriteFile(file, []byte(fmt.Sprintf(`[baseos-source]
name=Stand-in for AlmaLinux's BaseOS source repository
baseurl=file://%s
enabled=0
gpgcheck=0
`, repo)), 0o644)).To(Succeed())
	DeferCleanup(os.Remove, file)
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
