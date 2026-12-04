//go:build vm

package vm_test

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	exportDir   = "/srv/kmod-test"
	exportsFile = "/etc/exports.d/kmod-test.exports"
	mountDir    = "/mnt/kmod-test"
	fileSize    = 64 << 20
	cacheDir    = "/var/cache/fscache" // cachefilesd.conf's dir
	auditLog    = "/var/log/audit/audit.log"
	// The confined task: an unprivileged container's type and level.
	reader = "container_t:s0:c1,c2"
)

// serveFile exports a file of random bytes over NFS to this machine, until
// the specs of the container that calls it have run. The export is a
// tmpfs: exported from the root file system (XFS), the cached file is
// invalidated between the two reads, so the second comes from the server
// whatever the module.
func serveFile(ctx context.Context) {
	GinkgoHelper()
	Expect(os.MkdirAll(exportDir, 0o755)).To(Succeed())
	run(ctx, "mount", "-t", "tmpfs", "-o", "size=128m", "tmpfs", exportDir)
	DeferCleanup(run, "umount", exportDir)
	data := make([]byte, fileSize)
	_, err := rand.Read(data)
	Expect(err).NotTo(HaveOccurred())
	Expect(os.WriteFile(filepath.Join(exportDir, "data"), data, 0o644)).To(Succeed())

	Expect(os.WriteFile(exportsFile, []byte(exportDir+" 127.0.0.1(ro,no_subtree_check,fsid=7001)\n"), 0o644)).To(Succeed())
	run(ctx, "systemctl", "start", "nfs-server")
	// The server keeps files of the export open for a while after the
	// export is gone, and the umount above fails meanwhile ("target is
	// busy", with KVM); stopping it closes them.
	DeferCleanup(run, "systemctl", "stop", "nfs-server")
	run(ctx, "exportfs", "-ra")
	DeferCleanup(func(ctx SpecContext) {
		Expect(os.Remove(exportsFile)).To(Succeed())
		run(ctx, "exportfs", "-ra")
	})
	Expect(os.MkdirAll(mountDir, 0o755)).To(Succeed())
}

// readResult is what readTwice measured.
type readResult struct {
	nfsReads    int      // READs to the NFS server during the second read
	cacheFailed int      // reads from the cache that failed, in both reads
	denials     []string // AVC denials of access to the cache, in both reads
}

// readTwice loads module as cachefiles, starts cachefilesd on an empty
// cache and mounts the export with fscache. A task confined as reader reads
// the file, the page cache is dropped once the copy into the cache has been
// written, and it reads the file again: that read should come from the
// cache. All of it is undone when the spec ends.
func readTwice(ctx context.Context, module string) readResult {
	GinkgoHelper()
	By("loading " + module)
	unloadCachefiles(ctx)
	loadDependencies(ctx, module)
	run(ctx, "insmod", module)
	DeferCleanup(unloadCachefiles)
	Expect(loadedSrcversion()).To(Equal(srcversion(ctx, module)))

	By("starting cachefilesd on an empty cache, and mounting the export with fsc")
	entries, err := os.ReadDir(cacheDir)
	Expect(err).NotTo(HaveOccurred())
	for _, e := range entries {
		Expect(os.RemoveAll(filepath.Join(cacheDir, e.Name()))).To(Succeed())
	}
	run(ctx, "systemctl", "start", "cachefilesd")
	run(ctx, "mount", "-t", "nfs", "-o", "vers=4.2,fsc", "127.0.0.1:"+exportDir, mountDir)
	DeferCleanup(run, "umount", mountDir)

	auditFrom := auditSize()
	before := fscacheStats()
	read := func() {
		GinkgoHelper()
		run(ctx, "runcon", "-t", "container_t", "-l", "s0:c1,c2", "dd", "if="+mountDir+"/data", "of=/dev/null", "bs=1M")
	}

	By("reading the file as " + reader)
	read()
	// The copy into the cache is written after the read returns. fscacheStats
	// fails the spec at once on a counter it cannot read, which waiting
	// would not bring.
	Eventually(func() map[string]int {
		s := fscacheStats()
		return map[string]int{"written": s["WR"] - before["WR"], "unfinished": s["WR"] - s["ws"] - s["wf"]}
	}).WithTimeout(time.Minute).Should(SatisfyAll(
		HaveKeyWithValue("unfinished", 0), HaveKeyWithValue("written", BeNumerically(">", 0))),
		"the copy of the file into the cache")
	Expect(fscacheStats()["wf"]-before["wf"]).To(BeZero(), "writes to the cache failed")
	run(ctx, "sync")
	Expect(os.WriteFile("/proc/sys/vm/drop_caches", []byte("3"), 0)).To(Succeed())

	By("reading it again, which should come from the cache")
	nfsBefore := nfsReadOps()
	read()
	return readResult{
		nfsReads:    nfsReadOps() - nfsBefore,
		cacheFailed: fscacheStats()["rf"] - before["rf"],
		denials:     cacheDenials(auditFrom),
	}
}

// fscacheStats returns the counters on /proc/fs/fscache/stats' RdHelp
// lines, such as RD, rs and rf (reads from the cache: issued, succeeded,
// failed) and WR, ws and wf (writes to it).
func fscacheStats() map[string]int {
	GinkgoHelper()
	stats := map[string]int{}
	for line := range strings.Lines(readFile("/proc/fs/fscache/stats")) {
		rest, ok := strings.CutPrefix(line, "RdHelp :")
		if !ok {
			continue
		}
		for _, f := range strings.Fields(rest) {
			k, v, _ := strings.Cut(f, "=")
			n, err := strconv.Atoi(v)
			Expect(err).NotTo(HaveOccurred(), "fscache stats: %q", line)
			stats[k] = n
		}
	}
	for _, k := range []string{"RD", "rs", "rf", "WR", "ws", "wf"} {
		Expect(stats).To(HaveKey(k), "/proc/fs/fscache/stats has no counter %s", k)
	}
	return stats
}

// nfsReadOps returns the READ and READ_PLUS calls of the mount on mountDir,
// from /proc/self/mountstats.
func nfsReadOps() int {
	GinkgoHelper()
	var ops int
	var found, ours bool
	for line := range strings.Lines(readFile("/proc/self/mountstats")) {
		f := strings.Fields(line)
		if len(f) >= 5 && f[0] == "device" {
			ours = f[4] == mountDir
			continue
		}
		if ours && len(f) >= 2 && (f[0] == "READ:" || f[0] == "READ_PLUS:") {
			n, err := strconv.Atoi(f[1])
			Expect(err).NotTo(HaveOccurred(), "mountstats: %q", line)
			ops += n
			found = true
		}
	}
	Expect(found).To(BeTrue(), "no READ statistics for %s in /proc/self/mountstats", mountDir)
	return ops
}

func auditSize() int64 {
	GinkgoHelper()
	fi, err := os.Stat(auditLog)
	Expect(err).NotTo(HaveOccurred())
	return fi.Size()
}

// cacheDenials returns the AVC denials of access to the cache's files that
// auditd logged after offset. While auditd runs, they go to its log and not
// to the kernel's.
func cacheDenials(offset int64) []string {
	GinkgoHelper()
	data := readFile(auditLog)
	Expect(int64(len(data))).To(BeNumerically(">=", offset), "%s was rotated", auditLog)
	var denials []string
	for line := range strings.Lines(data[offset:]) {
		if strings.Contains(line, "avc:  denied") && strings.Contains(line, "tcontext=system_u:object_r:cachefiles_var_t:") {
			denials = append(denials, strings.TrimSpace(line))
		}
	}
	return denials
}

// notByReader returns the denials whose source is not reader, whatever its
// SELinux user and role.
func notByReader(denials []string) []string {
	ofReader := regexp.MustCompile(`scontext=\S+:` + regexp.QuoteMeta(reader) + ` `)
	return slices.DeleteFunc(slices.Clone(denials), ofReader.MatchString)
}

// warn reports something a spec found that does not fail it.
func warn(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	AddReportEntry("warning", msg)
	// scripts/vm-test.sh turns this line into a warning annotation
	fmt.Printf("KMODTEST: WARN: %s\n", msg)
}
