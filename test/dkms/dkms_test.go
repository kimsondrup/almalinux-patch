//go:build dkms

package dkms_test

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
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
	dkmsSRPM string // its source RPM
	nextRPM  string // the same package with a higher version, to upgrade to
	kmodRPM  string // the binary package of the kernel, from the same commit
	version  string // dkmsRPM's version, which is the module's in dkms
	next     string // nextRPM's version
	ours     string // where dkms installs the module
	kept     string // where dkms keeps AlmaLinux's module while ours is installed
	cache    string // where build.sh keeps the kernel's source, proven, as its log says
	// whether baseos-source carries the kernel's source RPM: it carries the
	// kernels of the newest release alone
	inBaseosSource bool
	theirs         string // AlmaLinux's module's srcversion, set when it is kept
	kernelRE       = regexp.MustCompile(`^(([0-9.]+)-([0-9.]+\.el([0-9]+)_([0-9]+)))\.(x86_64|aarch64)$`)
)

var _ = BeforeSuite(func(ctx SpecContext) {
	Expect(os.Geteuid()).To(BeZero(), "run as root, in a fresh almalinux:9 container")
	Expect(readFile("/etc/almalinux-release")).To(HavePrefix("AlmaLinux release 9"))
	kernel = os.Getenv("KMOD_KERNEL")
	dkmsRPM = os.Getenv("DKMS_RPM")
	dkmsSRPM = os.Getenv("DKMS_SRPM")
	nextRPM = os.Getenv("DKMS_RPM_NEXT")
	kmodRPM = os.Getenv("KMOD_RPM")
	for name, value := range map[string]string{"KMOD_KERNEL": kernel, "DKMS_RPM": dkmsRPM, "DKMS_SRPM": dkmsSRPM, "DKMS_RPM_NEXT": nextRPM, "KMOD_RPM": kmodRPM} {
		Expect(value).NotTo(BeEmpty(), "set %s (doc.go)", name)
	}
	// The specs run commands in other directories.
	for _, rpm := range []*string{&dkmsRPM, &dkmsSRPM, &nextRPM, &kmodRPM} {
		abs, err := filepath.Abs(*rpm)
		Expect(err).NotTo(HaveOccurred())
		Expect(abs).To(BeAnExistingFile())
		*rpm = abs
	}
	m := kernelRE.FindStringSubmatch(kernel)
	Expect(m).NotTo(BeNil(), "KMOD_KERNEL %q is not an AlmaLinux 9 kernel as uname -r says it", kernel)
	kver, arch, minor = m[1], m[6], m[4]+"."+m[5]
	Expect(filepath.Join("/lib/modules", kernel)).NotTo(BeADirectory(), "the kernel is installed already: run in a fresh container")
	// What build.sh needs and dkms does not bring, which the dkms job
	// installs to build the package, then removes: the package must bring it.
	for _, tool := range []string{"rpmbuild", "git"} {
		path, err := exec.LookPath(tool)
		Expect(err).To(HaveOccurred(), "the machine has %s already, so the specs cannot show that the package brings it", path)
	}
	out, errOut, err := command(ctx, "dnf", "download", "--help")
	Expect(err).To(HaveOccurred(), "the machine has dnf download already, so the specs cannot show that the package brings it")
	Expect(out + errOut).To(ContainSubstring("No such command: download"))
	version = strings.TrimSpace(run(ctx, "rpm", "-qp", "--qf", "%{VERSION}", dkmsRPM))
	next = strings.TrimSpace(run(ctx, "rpm", "-qp", "--qf", "%{VERSION}", nextRPM))
	cmp := run(ctx, "rpm", "--eval", "%{lua:print(rpm.vercmp('"+next+"', '"+version+"'))}")
	Expect(strings.TrimSpace(cmp)).To(Equal("1"), "DKMS_RPM_NEXT's version %s is not higher than DKMS_RPM's %s", next, version)
	ours = filepath.Join("/lib/modules", kernel, "extra/cachefiles.ko.xz")
	kept = filepath.Join("/var/lib/dkms/cachefiles/original_module", kernel, arch, "cachefiles.ko.xz")
})

// The specs run in order on one machine, each from the state the one before
// left. A refused build is a forced build that fails: dkms then has no build
// of the module for the kernel, though the module stays installed. The vault
// spec builds it again, and the upgrade takes it out and installs the next
// version's. A refusal is the one line build.sh's die printed, and the last
// it printed: a build that went on past it would print more (expectRefusal).
var _ = Describe("cachefiles-dkms", Ordered, func() {
	It("installs with no kernel to build the module for", func(ctx SpecContext) {
		run(ctx, "dnf", "-y", "install", dkmsRPM)
		Expect(dkmsStatus(ctx)).To(Equal("cachefiles/" + version + ": added"))
	})

	It("builds from its source RPM, with changes of one's own, a package that installs over it", func(ctx SpecContext) {
		// As the README says. The package brought rpm-build, and no kernel
		// is installed yet: neither package builds a module.
		By("installing the source RPM")
		top := GinkgoT().TempDir()
		run(ctx, "rpm", "-i", "--define", "_topdir "+top, dkmsSRPM)
		sources := filepath.Join(top, "SOURCES")
		tree := filepath.Join(sources, "cachefiles-"+version)

		By("changing a file in its tarball")
		tarball := glob(sources, "cachefiles-*.tar.gz")
		run(ctx, "tar", "-xzf", tarball, "-C", sources)
		conf := filepath.Join(tree, "dkms.conf")
		Expect(os.WriteFile(conf, []byte(readFile(conf)+"# a change in the tarball\n"), 0o644)).To(Succeed())
		run(ctx, "tar", "-czf", tarball, "-C", sources, "cachefiles-"+version)

		By("naming a patch in the spec, and raising its release")
		// a line after build.sh's first, with context on both sides: patch
		// takes a hunk with none after it for a change at the end of the file
		head := strings.SplitN(readFile(filepath.Join(tree, "build.sh")), "\n", 3)
		Expect(os.WriteFile(filepath.Join(sources, "mine.patch"), []byte(fmt.Sprintf(`--- a/build.sh
+++ b/build.sh
@@ -1,2 +1,3 @@
 %s
+# a change as a patch
 %s
`, head[0], head[1])), 0o644)).To(Succeed())
		spec := filepath.Join(top, "SPECS/cachefiles-dkms.spec")
		text := readFile(spec)
		release := regexp.MustCompile(`(?m)^Release:.*$`)
		Expect(release.FindAllString(text, -1)).To(HaveLen(1), "the spec's Release lines")
		// a tag may stand anywhere in the preamble
		text = "Patch1: mine.patch\n" + release.ReplaceAllString(text, "Release: 1.local")
		Expect(os.WriteFile(spec, []byte(text), 0o644)).To(Succeed())

		By("building it")
		run(ctx, "rpmbuild", "-bb", "--define", "_topdir "+top, spec)
		rebuilt := glob(top, "RPMS/noarch/cachefiles-dkms-"+version+"-1.local.noarch.rpm")
		want, got := fileDigests(ctx, dkmsRPM), fileDigests(ctx, rebuilt)
		Expect(slices.Sorted(maps.Keys(got))).To(Equal(slices.Sorted(maps.Keys(want))), "the packages hold different files")
		var changed []string
		for file, digest := range want {
			if got[file] != digest {
				changed = append(changed, file)
			}
		}
		dir := "/usr/src/cachefiles-" + version
		Expect(changed).To(ConsistOf(dir+"/dkms.conf", dir+"/build.sh"))

		By("installing it over the package")
		run(ctx, "dnf", "-y", "install", rebuilt)
		Expect(readFile(dir + "/dkms.conf")).To(HaveSuffix("# a change in the tarball\n"))
		Expect(strings.SplitN(readFile(dir+"/build.sh"), "\n", 3)[:2]).To(Equal([]string{head[0], "# a change as a patch"}))
		Expect(dkmsStatus(ctx)).To(Equal("cachefiles/" + version + ": added"))

		By("going back to the package under test")
		run(ctx, "dnf", "-y", "downgrade", dkmsRPM)
		Expect(strings.TrimSpace(run(ctx, "rpm", "-q", "cachefiles-dkms"))).To(Equal("cachefiles-dkms-" + version + "-1.noarch"))
		Expect(dkmsStatus(ctx)).To(Equal("cachefiles/" + version + ": added"))
	})

	It("builds the module from AlmaLinux's source when a kernel is installed", func(ctx SpecContext) {
		query := run(ctx, "dnf", "-q", "--disablerepo=*", "--enablerepo=baseos-source", "repoquery", "--qf", "%{name}-%{version}-%{release}\n", "kernel-"+kver)
		inBaseosSource = slices.Contains(strings.Fields(query), "kernel-"+kver)
		if inBaseosSource {
			By("installing the kernel, whose source RPM baseos-source carries")
		} else {
			By("installing the kernel, whose source RPM the vault alone carries")
		}
		installKernel(ctx)
		Expect(dkmsStatus(ctx)).To(Equal(installedStatus(version)), lastFailedLog(version))
		Expect(kept).To(BeAnExistingFile(), "dkms did not keep AlmaLinux's module aside")
		theirs = srcversion(ctx, kept)
		log := builtLog(version)
		expectDownloadPath(log)
		Expect(log).To(ContainSubstring("kernel-" + kver + ".src.rpm: digests signatures OK"))
		Expect(log).To(ContainSubstring("srcversion " + theirs + " matches AlmaLinux's cachefiles.ko"))
		Expect(run(ctx, "modprobe", "-S", kernel, "--show-depends", "cachefiles")).To(ContainSubstring("insmod " + ours + " "))
		m := regexp.MustCompile(`Kept the source in (\S+) for the next build`).FindStringSubmatch(log)
		Expect(m).NotTo(BeNil(), "build.sh did not keep the source")
		cache = m[1]
		// where the package's %postun removes it
		Expect(cache).To(HavePrefix("/var/cache/cachefiles-dkms/"))
		Expect(filepath.Join(cache, "fs/cachefiles/Makefile")).To(BeAnExistingFile())
		// the next build runs its Makefile as root
		Expect(filepath.WalkDir(cache, func(path string, entry fs.DirEntry, err error) error {
			Expect(err).NotTo(HaveOccurred())
			info, err := os.Lstat(path)
			Expect(err).NotTo(HaveOccurred())
			owner := info.Sys().(*syscall.Stat_t)
			Expect([]uint32{owner.Uid, owner.Gid}).To(Equal([]uint32{0, 0}), "%s is not root's", path)
			Expect(info.Mode().Perm()&0o022).To(BeZero(), "%s is %v: writable by others than root", path, info.Mode())
			return nil
		})).To(Succeed())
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
		By("leaving sources kept for a kernel no longer installed, and in another format")
		goneKernel := filepath.Join(filepath.Dir(cache), "5.14.0-1.1.el9_9."+arch)
		goneFormat := filepath.Join(filepath.Dir(filepath.Dir(cache)), "an-old-format")
		for _, dir := range []string{goneKernel, filepath.Join(goneFormat, kernel)} {
			Expect(os.MkdirAll(filepath.Join(dir, "fs/cachefiles"), 0o755)).To(Succeed())
		}
		// and a link, which goes, not what it points to
		elsewhere := GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(elsewhere, "a-file"), nil, 0o644)).To(Succeed())
		link := filepath.Join(filepath.Dir(filepath.Dir(cache)), "a-link")
		Expect(os.Symlink(elsewhere, link)).To(Succeed())
		By("building with dnf reaching no repository")
		blockDownloads(ctx)
		build(ctx)
		log := builtLog(version)
		Expect(log).To(ContainSubstring("AlmaLinux's fs/cachefiles of " + kver + " from " + cache))
		Expect(log).To(ContainSubstring("srcversion " + theirs + " matches AlmaLinux's cachefiles.ko"))
		Expect(cache).To(BeADirectory(), "build.sh did not keep the source for the next build")
		Expect(goneKernel).NotTo(BeADirectory(), "the source of a kernel no longer installed is still kept")
		Expect(goneFormat).NotTo(BeADirectory(), "the sources kept in another format are still there")
		_, err := os.Lstat(link)
		Expect(err).To(MatchError(fs.ErrNotExist), "the link in the cache is still there")
		Expect(filepath.Join(elsewhere, "a-file")).To(BeAnExistingFile(), "the build removed what a link in the cache points to")
	})

	It("applies the package's patches alone, not those dkms adds from /etc/dkms", func(ctx SpecContext) {
		By("putting patches that apply to nothing in /etc/dkms/cachefiles/patches, one of them under our patch's name")
		// as patch_dir_in chooses them: those of the kernel's dist, el9_7 say, if any
		dir := filepath.Join("patches", kver[strings.LastIndex(kver, ".")+1:])
		if _, err := os.Stat(filepath.Join("/usr/src/cachefiles-"+version, dir)); err != nil {
			dir = "patches"
		}
		ourPatches, err := filepath.Glob(filepath.Join("/usr/src/cachefiles-"+version, dir, "*.patch"))
		Expect(err).NotTo(HaveOccurred())
		Expect(ourPatches).NotTo(BeEmpty())
		etc := filepath.Join("/etc/dkms/cachefiles", dir)
		Expect(os.MkdirAll(etc, 0o755)).To(Succeed())
		DeferCleanup(os.RemoveAll, "/etc/dkms/cachefiles")
		for _, name := range []string{filepath.Base(ourPatches[0]), "9999-of-ones-own.patch"} {
			Expect(os.WriteFile(filepath.Join(etc, name), []byte(`--- a/fs/cachefiles/main.c
+++ b/fs/cachefiles/main.c
@@ -1,1 +1,1 @@
-a line main.c does not have
+another
`), 0o644)).To(Succeed())
		}

		By("building")
		build(ctx)
		log := builtLog(version)
		Expect(log).To(ContainSubstring("Not applied: the patches in /etc/dkms/cachefiles/patches"))
		for _, p := range ourPatches {
			Expect(log).To(ContainSubstring("Applying " + p))
		}
		Expect(srcversion(ctx, ours)).To(Equal(srcversion(ctx, moduleIn(ctx, kmodRPM))))
	})

	It("builds nothing for a kernel of another flavour", func(ctx SpecContext) {
		out, errOut, err := command(ctx, "dkms", "build", "-m", "cachefiles", "-v", version, "-k", kernel+"+debug")
		var exit *exec.ExitError
		Expect(errors.As(err, &exit)).To(BeTrue(), "dkms build for %s+debug: %v\n%s%s", kernel, err, out, errOut)
		Expect(exit.ExitCode()).To(Equal(77), "dkms's code for a kernel the package excludes:\n%s%s", out, errOut)
		Expect(out + errOut).To(ContainSubstring("for module cachefiles/" + version + " includes BUILD_EXCLUSIVE directives"))
	})

	It("keeps the source when the build fails for another reason than the comparison", func(ctx SpecContext) {
		// AlmaLinux's module unreadable: the comparison cannot be made
		replaceFile(kept, []byte("not a module"))
		expectRefusal(ctx, "cannot read the srcversion of "+kept)
		Expect(cache).To(BeADirectory(), "the source is not kept after a build that failed for another reason")
	})

	It("refuses a source that is not that of the kernel's own module, and does not keep it", func(ctx SpecContext) {
		// Ours, in the place of AlmaLinux's: a module of another srcversion.
		module, err := os.ReadFile(ours)
		Expect(err).NotTo(HaveOccurred())
		replaceFile(kept, module)
		expectRefusal(ctx, "does not match AlmaLinux's cachefiles.ko ("+srcversion(ctx, ours)+")")
		Expect(cache).NotTo(BeADirectory(), "the source that failed the comparison is still kept")
	})

	It("does not install beside kmod-cachefiles", func(ctx SpecContext) {
		// a kmod-cachefiles of no content: the meta package is not built here
		dir := rpmbuild(ctx, "-bb", "kmod-cachefiles", `Name: kmod-cachefiles
Version: 1
Release: 1
Summary: Stands in for the kmod-cachefiles meta package
License: Apache-2.0
BuildArch: noarch

%description
Stands in for the kmod-cachefiles meta package.

%files
`)
		Expect(fails(ctx, "dnf", "-y", "--nogpgcheck", "install", glob(dir, "noarch/kmod-cachefiles-1-1.noarch.rpm"))).
			To(ContainSubstring("package cachefiles-dkms-" + version + "-1.noarch from @System conflicts with kmod-cachefiles provided by kmod-cachefiles-1-1.noarch"))
	})

	It("does not build the module beside the binary package's", func(ctx SpecContext) {
		run(ctx, "dnf", "-y", "--nogpgcheck", "install", kmodRPM)
		DeferCleanup(func(ctx SpecContext) { run(ctx, "dnf", "-y", "remove", "kmod-cachefiles-"+kernel) })
		expectRefusal(ctx, "kmod-cachefiles-"+kernel+", the binary package, installs the patched module for this kernel")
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

	It("takes the kernel's source RPM alone, not its binary package", func(ctx SpecContext) {
		dir := GinkgoT().TempDir()
		run(ctx, "dnf", append(append([]string{"-q", "download", "--destdir", dir}, vaultRepos()...), "kernel-"+kver)...)
		binary := glob(dir, "kernel-"+kver+".*.rpm")
		lib := filepath.Join("/usr/src/cachefiles-"+version, "cachefiles-source.sh")
		check := `source "$1" && check_alma_signature "$2" && check_kernel_srpm "$2" "$3"`
		Expect(fails(ctx, "bash", "-c", check, "bash", lib, binary, kver)).To(ContainSubstring(binary + " is AlmaLinux's binary package kernel-" + kver + ", not its source RPM"))
	})

	It("reads the signature check in any language", func(ctx SpecContext) {
		By("installing rpm's translations, which the image leaves out")
		// rpm reads every /etc/rpm/macros.*, so the file goes while the spec runs
		language := "/etc/rpm/macros.image-language-conf"
		content := readFile(language)
		Expect(os.Remove(language)).To(Succeed())
		DeferCleanup(os.WriteFile, language, []byte(content), os.FileMode(0o644))
		run(ctx, "dnf", "-y", "-q", "install", "glibc-langpack-de")
		run(ctx, "dnf", "-y", "-q", "reinstall", "rpm")
		dir := GinkgoT().TempDir()
		run(ctx, "dnf", "-q", "download", "--destdir", dir, "tzdata")
		alma := glob(dir, "tzdata-*.rpm")
		Expect(run(ctx, "env", "LC_ALL=de_DE.UTF-8", "rpmkeys", "--checksig", alma)).To(ContainSubstring("Prüfsummen Signaturen OK"), "rpm does not speak German, so the spec shows nothing")

		By("checking AlmaLinux's signature in German")
		lib := filepath.Join("/usr/src/cachefiles-"+version, "cachefiles-source.sh")
		run(ctx, "env", "LC_ALL=de_DE.UTF-8", "bash", "-c", `source "$1" && check_alma_signature "$2"`, "bash", lib, alma)
	})

	It("refuses a source RPM without AlmaLinux's signature from baseos-source", func(ctx SpecContext) {
		// so that the build downloads the source RPM
		Expect(os.RemoveAll(cache)).To(Succeed())
		serveStandIn(ctx)
		expectRefusal(ctx, "/kernel-"+kver+".src.rpm is not signed by AlmaLinux")
		Expect(failedLog(version)).NotTo(ContainSubstring("Not in baseos-source"), "the stand-in was not downloaded")
	})

	It("refuses another of AlmaLinux's source RPMs, which baseos-source names the kernel's", func(ctx SpecContext) {
		// so that the build downloads the source RPM
		Expect(os.RemoveAll(cache)).To(Succeed())
		By("serving AlmaLinux's tzdata source RPM, named the kernel's in file and metadata")
		run(ctx, "dnf", "-y", "-q", "install", "createrepo_c")
		download, repo := GinkgoT().TempDir(), GinkgoT().TempDir()
		run(ctx, "dnf", "-q", "--enablerepo=baseos-source", "download", "--source", "--destdir", download, "tzdata")
		tzdata := glob(download, "tzdata-*.src.rpm")
		theirVR := strings.Fields(run(ctx, "rpm", "-qp", "--nosignature", "--qf", "%{VERSION} %{RELEASE}", tzdata))
		Expect(theirVR).To(HaveLen(2))
		Expect(os.Rename(tzdata, filepath.Join(repo, "kernel-"+kver+".src.rpm"))).To(Succeed())
		run(ctx, "createrepo_c", "-q", "--no-database", repo)
		primary := run(ctx, "sh", "-c", `zcat "$1"/repodata/*-primary.xml.gz`, "sh", repo)
		base, release, _ := strings.Cut(kver, "-")
		for from, to := range map[string]string{
			"<name>tzdata</name>": "<name>kernel</name>",
			// the package's own version, not those of what it provides
			fmt.Sprintf(`<version epoch="0" ver="%s" rel="%s"/>`, theirVR[0], theirVR[1]): fmt.Sprintf(`<version epoch="0" ver="%s" rel="%s"/>`, base, release),
		} {
			Expect(strings.Count(primary, from)).To(Equal(1), "%s in the repository's metadata:\n%s", from, primary)
			primary = strings.Replace(primary, from, to, 1)
		}
		file := filepath.Join(GinkgoT().TempDir(), "primary.xml")
		Expect(os.WriteFile(file, []byte(primary), 0o644)).To(Succeed())
		run(ctx, "modifyrepo_c", "--remove", "primary", filepath.Join(repo, "repodata"))
		run(ctx, "modifyrepo_c", "--mdtype", "primary", file, filepath.Join(repo, "repodata"))
		serveAsBaseosSource(ctx, repo)

		By("building")
		expectRefusal(ctx, "/kernel-"+kver+".src.rpm is AlmaLinux's tzdata-"+theirVR[0]+"-"+theirVR[1]+", not kernel-"+kver)
		log := failedLog(version)
		Expect(log).To(ContainSubstring("/kernel-"+kver+".src.rpm: digests signatures OK"), "the signature check did not take it")
		Expect(log).NotTo(ContainSubstring("Not in baseos-source"), "the build did not download it from the stand-in")
	})

	It("downloads the source RPM when the machine excludes kernels from dnf", func(ctx SpecContext) {
		// so that the build downloads the source RPM
		Expect(os.RemoveAll(cache)).To(Succeed())
		By("excluding kernels")
		replaceFile("/etc/dnf/dnf.conf", []byte(readFile("/etc/dnf/dnf.conf")+"exclude=kernel*\n"))
		By("building")
		build(ctx)
		log := builtLog(version)
		expectDownloadPath(log)
		Expect(log).To(ContainSubstring("srcversion " + theirs + " matches AlmaLinux's cachefiles.ko"))
	})

	It("downloads the source RPM from the vault when the machine has no baseos-source and excludes kernels", func(ctx SpecContext) {
		// so that the build downloads the source RPM
		Expect(os.RemoveAll(cache)).To(Succeed())
		By("hiding baseos-source, and excluding kernels from dnf")
		hideBaseosSource(ctx)
		replaceFile("/etc/dnf/dnf.conf", []byte(readFile("/etc/dnf/dnf.conf")+"exclude=kernel*\n"))
		By("building")
		build(ctx)
		log := builtLog(version)
		Expect(log).To(ContainSubstring("Not in baseos-source; downloading it from https://vault.almalinux.org/" + minor + "/BaseOS/Source/"))
		Expect(log).To(ContainSubstring("kernel-" + kver + ".src.rpm: digests signatures OK"))
		Expect(log).To(ContainSubstring("srcversion " + theirs + " matches AlmaLinux's cachefiles.ko"))
	})

	It("upgrades to a newer package without the network, which builds the module again from the source kept", func(ctx SpecContext) {
		By("upgrading with dnf reaching no repository")
		blockDownloads(ctx)
		run(ctx, "dnf", "-y", "--disablerepo=*", "install", nextRPM)
		Expect(dkmsStatus(ctx)).To(Equal(installedStatus(next)), lastFailedLog(next))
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
	args := append([]string{"-y", "install"}, vaultRepos()...)
	args = append(args, "kernel-core-"+kver, "kernel-devel-"+kver, "kernel-devel-matched-"+kver)
	run(ctx, "dnf", args...)
}

// vaultRepos returns dnf's options that add the kernel's release on the
// vault, which has the binary packages of older releases alone.
func vaultRepos() []string {
	var args []string
	for _, repo := range []string{"BaseOS", "AppStream"} {
		id := "vault-" + strings.ToLower(repo)
		args = append(args,
			"--repofrompath="+id+",https://vault.almalinux.org/"+minor+"/"+repo+"/"+arch+"/os/",
			"--setopt="+id+".gpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-AlmaLinux-9",
			"--setopt="+id+".skip_if_unavailable=1")
	}
	return args
}

// expectDownloadPath expects a build's log to say that it downloaded the
// kernel's source RPM from baseos-source when it carries it, and from the
// vault otherwise.
func expectDownloadPath(log string) {
	GinkgoHelper()
	if inBaseosSource {
		Expect(log).NotTo(ContainSubstring("Not in baseos-source"), "baseos-source has kernel-%s, but the build did not take it from there", kver)
	} else {
		Expect(log).To(ContainSubstring("Not in baseos-source; downloading it from https://vault.almalinux.org/" + minor + "/BaseOS/Source/"))
	}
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
// Its spec is kernel.spec, as AlmaLinux's is: a build that went on past the
// refusal would read it, and fail on what it lacks.
func serveStandIn(ctx SpecContext) {
	GinkgoHelper()
	run(ctx, "dnf", "-y", "-q", "install", "createrepo_c")
	base, release, _ := strings.Cut(kver, "-")
	repo := rpmbuild(ctx, "-bs", "kernel", fmt.Sprintf(`Name: kernel
Version: %s
Release: %s
Summary: Not AlmaLinux's kernel
License: GPL-2.0-only

%%description
Stands in for AlmaLinux's kernel source RPM, without its signature.
`, base, release))
	Expect(filepath.Join(repo, "kernel-"+kver+".src.rpm")).To(BeAnExistingFile())
	run(ctx, "createrepo_c", "-q", repo)
	serveAsBaseosSource(ctx, repo)
}

// serveAsBaseosSource serves a repository directory as baseos-source, in
// the place of AlmaLinux's, until the spec ends.
func serveAsBaseosSource(ctx SpecContext, repo string) {
	GinkgoHelper()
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

// rpmbuild builds <name>.spec, of the given text, with rpmbuild in mode
// (-bs, -bb), and returns the directory it wrote the package to: binary
// packages in a directory per architecture.
func rpmbuild(ctx SpecContext, mode, name, spec string) string {
	GinkgoHelper()
	dir := GinkgoT().TempDir()
	file := filepath.Join(dir, name+".spec")
	Expect(os.WriteFile(file, []byte(spec), 0o644)).To(Succeed())
	out := filepath.Join(dir, "out")
	run(ctx, "rpmbuild", mode, "--define", "_topdir "+dir, "--define", "_srcrpmdir "+out, "--define", "_rpmdir "+out, file)
	return out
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
