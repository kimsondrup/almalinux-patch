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

## Rebuilding exactly AlmaLinux's module

AlmaLinux 9 kernels are a base tarball plus hundreds of backported patches,
so `fs/cachefiles` in the tarball is not what AlmaLinux compiled.
[scripts/make-srpm.sh](../scripts/make-srpm.sh) reconstructs the real source
and proves it before adding anything. The steps from the tarball to the
patches are in [scripts/cachefiles-source.sh](../scripts/cachefiles-source.sh),
which the [dkms package](#the-dkms-package) runs on users' machines as well.

```mermaid
flowchart TD
  dl["Download kernel-VERSION.src.rpm<br/>from vault.almalinux.org"] --> sig{"AlmaLinux<br/>signature valid?"}
  sig -- no --> fail1["fail"]
  sig -- yes --> take["Take fs/cachefiles and COPYING<br/>from the tarball"]
  take --> alma["Apply AlmaLinux's kernel patches<br/>in the order kernel.spec does"]
  alma --> build0["Build it unchanged<br/>against kernel-devel"]
  build0 --> same{"srcversion equals<br/>AlmaLinux's cachefiles.ko?"}
  same -- no --> fail2["fail: this is not<br/>AlmaLinux's source"]
  same -- yes --> ours["Check the kernel's patches:<br/>only fs/cachefiles, no fuzz"]
  ours --> srpm["Build cachefiles-kmod.src.rpm<br/>from rpm/cachefiles-kmod.spec"]
```

`srcversion` is a hash of the module's sources that the kernel build embeds
in every module, so equal values prove the reconstructed source is exactly
what AlmaLinux built. The source RPM then stands on its own:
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
| dkms package version | commits that changed what it is built from or how: `dkms/`, `scripts/cachefiles-source.sh`, `scripts/build-dkms.sh`, `patches/`, its spec, `LICENSE` ([lib.sh: dkms_version](../scripts/lib.sh)) | `7` |
| Its GitHub release and tag | its name-version-release | `cachefiles-dkms-7-1` |

A new version of the patch is a new commit to `patches/`, which raises the
build number, so the newest kernels are built again and get a newer release.
A change to a backport in `patches/<dist tag>/` raises only that release's.
A new module certificate does the same: every module signature names it.

The meta package's release changes only when the package would: when its
spec or files change, or a kernel joins the repository. A publish that
changes neither takes the signed package from its GitHub release, and builds
and signs nothing. The dkms package works the same way, with no kernel in
it: a new kernel needs no new version.

## The packages

| Package | Built by | What it is |
|---|---|---|
| `kmod-cachefiles-<uname -r>` | [rpm/cachefiles-kmod.spec](../rpm/cachefiles-kmod.spec), once per kernel and architecture | The patched module for exactly that kernel, in `/lib/modules/<kernel>/extra/cachefiles/`. It requires that kernel and is removed with it. |
| `kmod-cachefiles` | [rpm/kmod-cachefiles.spec](../rpm/kmod-cachefiles.spec), by publish.sh when its release is new | One `Requires: (kmod-cachefiles-X if kernel-uname-r = X)` per kernel in the repository, so dnf adds the module for each installed kernel. Contains the dnf plugin. |
| `cachefiles-kmod` (source) | make-srpm.sh | The reconstructed source plus the patch; in the disabled `kmod-cachefiles-source` repository. |
| `cachefiles-dkms` | [rpm/cachefiles-dkms.spec](../rpm/cachefiles-dkms.spec), by [build-dkms.sh](../scripts/build-dkms.sh) when publish.sh finds its version new | No module: the patches and the scripts with which dkms builds the module on the machine, for each kernel ([The dkms package](#the-dkms-package)). noarch, in each architecture's repository. Conflicts with `kmod-cachefiles`. |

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

## The dkms package

`cachefiles-dkms` is for those who would rather build the module than install
one of ours. It installs `/usr/src/cachefiles-<version>/`: [dkms.conf](../dkms/dkms.conf),
[build.sh](../dkms/build.sh), `cachefiles-source.sh` and `patches/`. dkms runs
`build.sh` for each installed kernel when the package is installed, and for
each kernel installed later, through its kernel-install hook. For one kernel,
`build.sh`:

1. downloads the kernel's source RPM with `dnf download --source`: from the
   machine's `baseos-source` repository, which AlmaLinux's `.repo` files define
   disabled and `build.sh` enables for that download alone, or else from the
   kernel's release on vault.almalinux.org, which keeps older releases'
   kernels;
2. checks AlmaLinux's signature against AlmaLinux's keys alone, in an rpm
   database of its own: the system's holds every key imported on the
   machine, EPEL's and ours among them; and that the package is
   `kernel-<version>-<release>`, as a repository could serve any of
   AlmaLinux's under that name (cachefiles-source.sh: `check_kernel_srpm`,
   which make-srpm.sh runs too);
3. takes `fs/cachefiles` as AlmaLinux built it, builds it unpatched and
   compares its `srcversion` with the kernel's own module, as make-srpm.sh
   does, and keeps the source, proven, in
   `/var/cache/cachefiles-dkms/<format>/<kernel>/`;
4. applies the package's patches for the kernel's release, from its
   directory in `/usr/src`, and builds the module.

A later build for the same kernel takes the kept source instead of steps 1
and 2, and needs no network, unless `cache_format` grew in between; step 3
proves it again, and a source that fails the comparison is not kept, while
any other failure leaves it. The kept source is root's and writable by root
alone, whatever AlmaLinux's tarball says, as a build runs its Makefile as
root. A build
drops the sources kept for kernels no longer installed, and in another
format (`build.sh`'s `cache_format`, which grows when what a source holds
changes); removing the package drops them all.

dkms then signs the module with its own key, `/var/lib/dkms/mok.key`, which
it creates the first time, and installs it as
`/lib/modules/<kernel>/extra/cachefiles.ko.xz`. It moves AlmaLinux's module
into its own tree, `/var/lib/dkms/cachefiles/original_module/`, and puts it
back when the module is removed; `build.sh` finds it there for the comparison
when the module is built again. [dkms.conf](../dkms/dkms.conf) sets
`NO_WEAK_MODULES`, because the module fits the one kernel it was built for,
and builds for AlmaLinux 9's kernels of the default flavour alone. dkms
copies `/etc/dkms/cachefiles/patches/` into its build directory, over the
package's patches; `build.sh` takes them from the package's own directory,
which `dkms.conf` passes it, so a change of one's own goes through the
source RPM, below.

The package's `%posttrans` adds the version to dkms and installs the module
for each installed kernel: it runs after every package of the transaction is
in, `kernel-devel` among them. Its `%preun` removes the version from every
kernel, on an upgrade too: the new version's `%posttrans` runs after it and
builds its own from the kept source. EPEL's dkms rebuilds the initramfs of
every kernel after each `dkms install` and `dkms remove`
(`post_transaction` in its configuration), so an upgrade does that once per
kernel and once more.

Nothing holds kernels back for the dkms package: the plugin cannot know
before a kernel is installed whether its build will succeed. When it fails,
the kernel keeps the module it had: AlmaLinux's for a new kernel, and after
an upgrade of the package, whose `%preun` took the old version's out. dkms
names the log of the build, which the module's next build replaces, and
nothing tries again by itself: `dkms autoinstall --kernelver <kernel>` does.

Its source RPM goes to `el9/source/` beside the binary packages'. It builds
the package again without a clone of this repository, and with changes of
one's own: the spec's `%autosetup -p1` applies the `PatchN:` lines one adds,
and a raised `Release` installs it over ours, as the
[README](../README.md#with-changes-of-your-own) shows.

## Limits

- Only the standard kernel is built: not `kernel-rt`, `kernel-64k` or
  `kernel-debug`.
- Architectures are x86_64 and aarch64 ([config.env](../config.env)). The VM
  test covers x86_64 only.
- By default the newest 3 kernels of the current AlmaLinux 9 minor release
  are built, matching dnf's `installonly_limit=3`. Older builds stay
  published.
