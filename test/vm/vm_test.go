//go:build vm

package vm_test

import (
	"os"
	"path/filepath"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestVM(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "kmod-cachefiles in a Secure Boot VM")
}

// Set in the BeforeSuite, from the environment scripts/vm-guest.sh gives.
var (
	kernel  string // the release the package is for, as uname -r says it
	ours    string // our module, as the package installs it
	theirs  string // AlmaLinux's module, from kernel-modules-core
	certDER []byte // the module certificate enrolled as a MOK
)

var _ = BeforeSuite(func() {
	Expect(os.Geteuid()).To(BeZero(), "run as root, in the VM scripts/vm-test.sh boots")
	kernel = os.Getenv("KMOD_KERNEL")
	seed := os.Getenv("KMOD_SEED")
	Expect(kernel).NotTo(BeEmpty(), "set KMOD_KERNEL to the kernel the package is for")
	Expect(seed).NotTo(BeEmpty(), "set KMOD_SEED to the seed disc's mount point")
	modules := filepath.Join("/lib/modules", kernel)
	ours = filepath.Join(modules, "extra/cachefiles/cachefiles.ko")
	Expect(ours).To(BeAnExistingFile())
	matches, err := filepath.Glob(filepath.Join(modules, "kernel/fs/cachefiles/cachefiles.ko*"))
	Expect(err).NotTo(HaveOccurred())
	Expect(matches).To(HaveLen(1), "AlmaLinux's cachefiles.ko under %s", modules)
	theirs = matches[0]
	certDER, err = os.ReadFile(filepath.Join(seed, "kmod-cachefiles-mok.der"))
	Expect(err).NotTo(HaveOccurred())
})

var _ = Describe("The VM", func() {
	It("runs the kernel the package is for", func(ctx SpecContext) {
		Expect(runningKernel(ctx)).To(Equal(kernel))
	})

	It("has Secure Boot on and the kernel locked down", func() {
		Expect(secureBoot()).To(BeTrue(), "Secure Boot is off")
		Expect(lockdown()).To(BeElementOf("integrity", "confidentiality"))
	})

	It("trusts the module certificate from the MOK list", func(ctx SpecContext) {
		Expect(kernelLog(ctx)).To(ContainSubstring("Loaded X.509 cert '" + keyDescription(certDER) + "'"))
	})
})

var _ = Describe("Our module", Ordered, func() {
	BeforeAll(func(ctx SpecContext) {
		unloadCachefiles(ctx)
		loadDependencies(ctx, ours)
	})

	It("is refused without its signature", func(ctx SpecContext) {
		Expect(fails(ctx, "insmod", withoutSignature(ctx, ours))).To(ContainSubstring("Key was rejected by service"))
	})

	It("is the one modprobe loads, and taints nothing", func(ctx SpecContext) {
		run(ctx, "modprobe", "cachefiles")
		DeferCleanup(unloadCachefiles)
		Expect(loadedSrcversion()).To(Equal(srcversion(ctx, ours)), "the loaded module is not %s", ours)
		Expect(srcversion(ctx, ours)).NotTo(Equal(srcversion(ctx, theirs)), "the patched module has AlmaLinux's srcversion")
		Expect(taintedUnsigned()).To(BeFalse(), "the kernel is tainted by a module without a valid signature")
	})
})

// The patch makes cachefiles read and write the cache with the cache's
// credentials. Without it, a task confined as container_t that reads a file
// on an NFS mount with fscache has every read from the cache denied by
// SELinux, and the data is fetched from the server again.
var _ = Describe("The patch", Ordered, func() {
	BeforeAll(func(ctx SpecContext) {
		Expect(readFile("/sys/fs/selinux/enforce")).To(Equal("1"), "SELinux is not enforcing")
		run(ctx, "setsebool", "virt_use_nfs", "1") // container_t may read NFS files
		serveFile(ctx)
	})

	It("is needed: AlmaLinux's module has a confined task's cache reads denied", func(ctx SpecContext) {
		r := readTwice(ctx, theirs)
		if r.nfsReads == 0 && len(r.denials) == 0 {
			warn("AlmaLinux's module of %s read from the cache with no denials: the patch may no longer be needed for it", kernel)
			return
		}
		Expect(r.denials).NotTo(BeEmpty(), "no denials, yet %d of the second read's READs went to the server: the cache was not used, so this does not reproduce the bug", r.nfsReads)
		Expect(notByReader(r.denials)).To(BeEmpty(), "denials of another task than the reader")
		Expect(r.cacheFailed).To(BeNumerically(">", 0), "denials, but no failed cache read")
	})

	It("works: with ours, the confined task reads from the cache, with no denials", func(ctx SpecContext) {
		r := readTwice(ctx, ours)
		Expect(r.denials).To(BeEmpty())
		Expect(r.cacheFailed).To(BeZero(), "failed cache reads")
		Expect(r.nfsReads).To(BeZero(), "READs to the server in the second read")
	})
})
