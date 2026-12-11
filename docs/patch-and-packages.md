# The patch and the packages

## The problem the patch fixes

A task confined by SELinux, for example a container running as
`container_t`, that reads an NFS mount with fscache (`-o fsc`) cannot use the
cache. Every cache read is denied and the data is fetched from the server
again:

```
avc:  denied  { read } for  pid=... comm=...
  scontext=system_u:system_r:container_t:s0:c355,c657
  tcontext=system_u:object_r:cachefiles_var_t:s0 tclass=file
```

`cachefiles` opens the backing files with the cache's credentials, but does
not switch to them for reads and writes, so the kernel checks the calling
task's SELinux context against the cache file. The patch,
[cachefiles: Use the cache's credentials for reads and writes](https://lore.kernel.org/netfs/20261203120210.2-1-kim@sondrup.io/)
([patches/](../patches/)), switches to the cache's credentials around them.
AlmaLinux 9.7's older cachefiles gets the same change as a backport,
[patches/el9_7/](../patches/el9_7/): a release whose cachefiles the patches
in `patches/` do not apply to has its own in `patches/<dist tag>/`
([lib.sh: patch_dir](../scripts/lib.sh)).
Access is still checked on the NFS inode itself, so the task gains nothing it
could not already read.

Until AlmaLinux ships the fix, this repository rebuilds AlmaLinux's own
`cachefiles.ko` with the patch, for each kernel. Only the module is replaced;
the kernel and its updates stay AlmaLinux's.

## Rebuilding AlmaLinux's module

AlmaLinux 9 kernels are a base tarball plus hundreds of backported patches,
so `fs/cachefiles` in the tarball is not what AlmaLinux compiled.
[scripts/make-srpm.sh](../scripts/make-srpm.sh) reconstructs the source
AlmaLinux compiled and checks it before adding anything:

```mermaid
flowchart TD
  dl["Download kernel-VERSION.src.rpm<br/>from vault.almalinux.org"] --> sig{"The kernel's source RPM,<br/>signed by AlmaLinux?"}
  sig -- no --> fail1["fail"]
  sig -- yes --> take["Take fs/cachefiles and COPYING<br/>from the tarball"]
  take --> alma["Apply AlmaLinux's kernel patches<br/>in the order kernel.spec does"]
  alma --> build0["Build it unchanged<br/>against kernel-devel"]
  build0 --> same{"srcversion equals<br/>AlmaLinux's cachefiles.ko?"}
  same -- no --> fail2["fail: this is not<br/>AlmaLinux's source"]
  same -- yes --> ours["Check the kernel's patches:<br/>only fs/cachefiles, no fuzz"]
  ours --> srpm["Build cachefiles-kmod.src.rpm<br/>from rpm/cachefiles-kmod.spec"]
```

`srcversion` is a hash of the module's source files that the kernel build
embeds in every module: MD4, leaving out blank space and `/* */` comments
(`scripts/mod/sumversion.c` in the kernel source). Equal values mean the
reconstructed source is the code AlmaLinux built, which catches a
reconstruction that went wrong, such as an AlmaLinux patch missed. What
stops a forged source is AlmaLinux's signature on the kernel source RPM. The
source RPM then stands on its own:
`rpmbuild --rebuild` on a machine with the matching `kernel-devel` builds the
module again.

If AlmaLinux ships the fix itself, the patch stops applying and the build
fails. That is the signal to retire the repository (see
[Operations](operations.md#retiring-the-repository)).

## Versions and names

| Thing | Format | Example |
|---|---|---|
| Kernel version | `<version>-<release>` as AlmaLinux names it | `5.14.0-741.29.1.el9_9` |
| Build number (`PKGREL`), per kernel | commits that changed the kernel's patches (`patches/`, or its release's backport), `rpm/cachefiles-kmod.spec` or the module certificate ([lib.sh: pkgrel](../scripts/lib.sh)) | `3` |
| RPM release | `<kernel release>.<build>` | `741.29.1.el9_9.3` |
| Binary package | `kmod-cachefiles-<uname -r>` | `kmod-cachefiles-5.14.0-741.29.1.el9_9.x86_64` |
| GitHub release and tag | the source RPM's name-version-release | `cachefiles-kmod-5.14.0-741.29.1.el9_9.3` |
| Meta package release | commits that changed its spec or its files, then the number of kernels it lists ([publish.sh](../scripts/publish.sh)) | `2-2.3` |
| Its GitHub release and tag | its name-version-release | `kmod-cachefiles-2-2.3` |

A new version of the patch is a new commit to `patches/`, which raises the
build number, so the newest kernels are built again and get a newer release.
A change to a backport in `patches/<dist tag>/` raises only that release's.
A new module certificate does the same: every module signature names it.

The meta package's release changes only when the package would: when its
spec or files change, or a kernel joins the repository. A publish that
changes neither takes the signed package from its GitHub release, and builds
and signs nothing.

## The packages

| Package | Built by | What it is |
|---|---|---|
| `kmod-cachefiles-<uname -r>` | [rpm/cachefiles-kmod.spec](../rpm/cachefiles-kmod.spec), once per kernel and architecture | The patched module for exactly that kernel, in `/lib/modules/<kernel>/extra/cachefiles/`. It requires that kernel and is removed with it. |
| `kmod-cachefiles` | [rpm/kmod-cachefiles.spec](../rpm/kmod-cachefiles.spec), by publish.sh when its release is new | One `Requires: (kmod-cachefiles-X if kernel-uname-r = X)` per kernel in the repository, so dnf adds the module for each installed kernel. Contains the dnf plugin. |
| `cachefiles-kmod` (source) | make-srpm.sh | The reconstructed source plus the patch; in the disabled `kmod-cachefiles-source` repository. |

### Why the patched module wins

Nothing of AlmaLinux's is replaced or excluded. Its module stays where
`kernel-modules-core` puts it, and depmod's search order picks ours:

```mermaid
flowchart LR
  modprobe["modprobe cachefiles"] --> depmod["modules.dep, written by depmod<br/>using /etc/depmod.d/dist.conf:<br/>search updates extra built-in weak-updates"]
  depmod --> extra["extra/cachefiles/cachefiles.ko<br/>kmod-cachefiles-KERNEL"]
  depmod -. "only without our package" .-> builtin["kernel/fs/cachefiles/cachefiles.ko<br/>kernel-modules-core"]
```

`extra` comes before `built-in`, AlmaLinux's name for the kernel's own
modules. Remove the package and depmod points at AlmaLinux's module again.
[build-rpm.sh](../scripts/build-rpm.sh) checks both cases for every build,
and the [VM test](testing.md#the-secure-boot-vm-test) checks the first on a
booted system.

## Holding back kernels

A new AlmaLinux kernel reaches users' mirrors before this repository has
built its module, which happens at build.yml's next scheduled run
([Build pipeline](build-pipeline.md#when-it-runs)). Installed then, the
kernel would boot with AlmaLinux's unpatched module. The dnf plugin in `kmod-cachefiles`
([rpm/kmod_cachefiles.py](../rpm/kmod_cachefiles.py)) prevents that:

```mermaid
flowchart TD
  start["dnf loads its package lists"] --> kernels["For each kernel build that is available<br/>but not installed"]
  kernels --> has{"kmod-cachefiles-VERSION.ARCH<br/>installed or in an enabled repository?"}
  has -- yes --> ok["Leave it: dnf upgrade installs<br/>the kernel and its module together"]
  has -- no --> hide["Hide every package built from that<br/>kernel's source RPM (kernel, kernel-core,<br/>kernel-devel, kernel-headers, perf, ...)"]
  hide --> say["Print: kernel X is held back until<br/>kmod-cachefiles-X is published"]
```

The rest of the upgrade goes ahead. dnf looks for new builds as often as
`metadata_expire` in the `.repo` file says (publish.sh sets it), and the
first upgrade after the module is published installs both.

Other ways to do this were ruled out:

- **`Conflicts:` on newer kernels** makes all of `dnf upgrade` fail on
  AlmaLinux, because dnf insists on the newest kernel: AlmaLinux 9's
  `/etc/dnf/dnf.conf` sets `best=True` (read in the `almalinux:9` image on
  2026-12-04), and with it dnf takes the highest available version or fails
  ([dnf.conf](https://dnf.readthedocs.io/en/latest/conf_ref.html)). A late
  build would block every other update.
- **`exclude=` or `dnf versionlock`** lists are fixed. Something would have
  to rewrite them on every machine for every new kernel and build.

The plugin only runs inside dnf and dnf-automatic. PackageKit (Cockpit,
GNOME Software) and plain `rpm` do not run it; a kernel installed that way
uses AlmaLinux's module until `dnf upgrade` adds ours. The
[README](../README.md#kernel-updates) has the commands to override the hold.

## Limits

- Only the standard kernel is built: not `kernel-rt`, `kernel-64k` or
  `kernel-debug`.
- Architectures are x86_64 and aarch64 ([config.env](../config.env)). The VM
  test covers x86_64 only.
- By default the newest 3 kernels of the current AlmaLinux 9 minor release
  are built, matching dnf's `installonly_limit=3`. Older builds stay
  published.

### One set of patches per release

A kernel gets the patches of its release: `patches/<dist tag>/` if that
exists, else `patches/` ([lib.sh: patch_dir](../scripts/lib.sh)). That
holds while AlmaLinux changes `fs/cachefiles` only at a new minor release,
and AlmaLinux has changed it within one: in 9.8, `cachefiles.ko` up to
kernel 687.17.1 has 9.7's `srcversion`, and from 687.19.1 on 9.9's
(AlmaLinux's `kernel-modules-core` packages, measured 2026-12-11). The
build never met that change, because 9.8's kernels from before it were no
longer among the newest it builds.

If such a change needed other patches, they could not be given to the
kernels after it alone. Until a backport is added, the release's new kernels
fail to build, and the plugin holds them back. A backport in
`patches/<dist tag>/` raises the release's build number, so its newest
kernels are built again, and those from before the change then fail, until
newer kernels replace them among the newest built. Their packages from
earlier builds stay published.
