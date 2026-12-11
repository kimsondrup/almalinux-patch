# kmod-cachefiles: patched cachefiles.ko for AlmaLinux 9

AlmaLinux's own `cachefiles.ko`, rebuilt for every new AlmaLinux 9 kernel, and
for the last kernels of 9.7 and 9.8, with this patch:

- [cachefiles: Use the cache's credentials for reads and writes](https://lore.kernel.org/netfs/20261203120210.2-1-kim@sondrup.io/)
  ([patches/](patches/); 9.7 gets a backport of it, [patches/el9_7/](patches/el9_7/))

Without the patch, a task confined by SELinux (for example a container running
as `container_t`) that reads from NFS with fscache (`-o fsc`) cannot read the
cache. Every cache read is denied (`avc: denied { read } ... tcontext=...cachefiles_var_t`)
and the data is fetched from the server again.

Only the module is packaged. You keep running AlmaLinux's kernel and get its
updates as usual.

Everything is signed with keys that never leave Scaleway Key Manager, and
only for code merged to `main`. GitHub holds no secret, and there are no API
keys to rotate ([How it is made](#how-it-is-made)).

## Install

The repository is at
[kimsondrup.github.io/almalinux-patch](https://kimsondrup.github.io/almalinux-patch/),
which also lists every package with a filter.

```sh
sudo curl -fsSLo /etc/yum.repos.d/kmod-cachefiles.repo \
    https://kimsondrup.github.io/almalinux-patch/kmod-cachefiles.repo
sudo dnf install kmod-cachefiles
```

dnf asks you to accept the repository's signing key the first time it reads
each of the file's repositories, and again for a user who runs dnf without
`sudo`, as `dnf download` below.

`kmod-cachefiles` installs the patched module for each installed kernel that
has a build in the repository, and from then on `dnf upgrade` adds it for new
kernels as well. It also holds back new kernels until their module is out; see
[Kernel updates](#kernel-updates). To install it for one kernel only, use that
kernel's package (then nothing holds back kernel updates):

```sh
sudo dnf install "kmod-cachefiles-$(uname -r)"
```

The new module is used the next time `cachefiles` is loaded. Reboot, or reload
it:

```sh
sudo systemctl stop cachefilesd
sudo modprobe -r cachefiles
sudo systemctl start cachefilesd
```

Check that the patched module is the one loaded:

```sh
modinfo -n cachefiles   # /lib/modules/<kernel>/extra/cachefiles/cachefiles.ko
[ "$(cat /sys/module/cachefiles/srcversion)" = "$(modinfo -F srcversion cachefiles)" ] && echo patched
```

### Secure Boot

With Secure Boot on, the kernel only loads modules signed by a key it trusts.
The modules in this repository are signed with its own key. Enroll that key once
per machine (every x86_64 build is booted this way before it is published;
aarch64 builds are not booted):

```sh
curl -fsSLO https://kimsondrup.github.io/almalinux-patch/kmod-cachefiles-mok.der
sudo mokutil --import kmod-cachefiles-mok.der   # choose a one-time password
sudo reboot                                     # MokManager: Enroll MOK, enter it
```

Without Secure Boot the module loads without that step. The kernel then marks
itself tainted: `O` because the module was built outside the kernel tree, and `E`
unless the signing key is enrolled.

### Uninstall

```sh
sudo dnf remove 'kmod-cachefiles*'
```

AlmaLinux's own `cachefiles.ko` is used again the next time the module is loaded.

### Or build it on the machine, with dkms

`cachefiles-dkms` holds no module of ours: only the patch and the scripts that
build the module on the machine ([dkms/build.sh](dkms/build.sh)). For each
installed kernel, and each kernel installed later, dkms downloads AlmaLinux's
source RPM of that kernel and checks AlmaLinux's signature. It then proves that
the RPM's `fs/cachefiles` is the source of the kernel's own `cachefiles.ko`, by
building it and comparing `srcversion`, applies the patch and builds the module.
dkms comes from EPEL:

```sh
sudo curl -fsSLo /etc/yum.repos.d/kmod-cachefiles.repo \
    https://kimsondrup.github.io/almalinux-patch/kmod-cachefiles.repo
sudo dnf install epel-release
sudo dnf install cachefiles-dkms
```

It does not install beside `kmod-cachefiles`, and builds nothing for a kernel
whose `kmod-cachefiles-<kernel>` is installed: remove them first, with
`sudo dnf remove 'kmod-cachefiles*'`, and install none of them beside it. What
differs from the packages above:

- **The source is downloaded when a kernel is installed**, from the machine's
  `baseos-source` repository (disabled in AlmaLinux's `.repo` files;
  `build.sh` enables it for that download alone), or else from
  vault.almalinux.org, so the machine must reach one of them. The source of
  each kernel is kept, once proven, in `/var/cache/cachefiles-dkms`: a
  rebuild, or the upgrade of `cachefiles-dkms`, needs no network, and
  proves it again; unless the upgrade keeps the source in a new form.
- **Each kernel needs its `kernel-devel`.** dkms brings that of the newest
  kernel, and that kernel's `kernel-core` with it if it is missing. For a
  kernel the machine runs that is not the newest, install its own too, or
  upgrade and reboot into the newest kernel before installing:

  ```sh
  sudo dnf install "kernel-devel-$(uname -r)"
  ```

- **Nothing holds kernels back.** When the build fails (the source cannot be
  downloaded, the patch no longer applies, ...), the kernel keeps the module
  it had: AlmaLinux's own for a new kernel, and after an upgrade of
  `cachefiles-dkms`, which takes the old version's module out first. dkms
  names the log of the build, and `dkms status` shows no `installed` line for
  that kernel. To try again: `sudo dkms autoinstall --kernelver <kernel>`.
- **Secure Boot trusts a key on the machine.** dkms signs the module with a key
  of its own, which it creates the first time, `/var/lib/dkms/mok.key`:
  unencrypted, and readable by root. Enroll its certificate instead of ours.
  Anyone who is root on the machine can then sign any module the kernel will
  load.

  ```sh
  sudo mokutil --import /var/lib/dkms/mok.pub   # choose a one-time password
  sudo reboot                                   # MokManager: Enroll MOK, enter it
  ```

- dkms installs the module as `/lib/modules/<kernel>/extra/cachefiles.ko.xz`,
  and keeps AlmaLinux's own aside until the package is removed
  (`sudo dnf remove cachefiles-dkms`).

The module built this way has the `srcversion` of our binary package's module
for the same kernel: the same source. The build workflow checks that for each
new kernel, on x86_64.

#### With changes of your own

The package's source RPM builds it again, with changes of your own and
without a clone of this repository. On AlmaLinux 9, with the repository file
above:

```sh
sudo dnf install rpm-build dnf-plugins-core
dnf download --source --enablerepo=kmod-cachefiles-source cachefiles-dkms
rpm -i cachefiles-dkms-*.src.rpm   # into ~/rpmbuild
```

Change the files in its tarball:

```sh
cd ~/rpmbuild/SOURCES
tar -xzf cachefiles-<version>.tar.gz
# edit cachefiles-<version>/: build.sh, patches/, ...
tar -czf cachefiles-<version>.tar.gz cachefiles-<version>
```

or put a patch in `~/rpmbuild/SOURCES` and name it in the spec,
`Patch1: mine.patch`: it applies to the tarball's `cachefiles-<version>/`
with `-p1`. Patches in `/etc/dkms/cachefiles/patches`, which dkms copies
into its build directory, are not applied: `build.sh` says so in its log.
Raise the spec's `Release`, to `1.local` say: with ours, dnf
takes your package for the one installed, and installs nothing. Then build
and install it:

```sh
rpmbuild -bb ~/rpmbuild/SPECS/cachefiles-dkms.spec
sudo dnf install ~/rpmbuild/RPMS/noarch/cachefiles-dkms-*.noarch.rpm
```

While our repository is enabled, dnf replaces your package with our next
version: `excludepkgs=cachefiles-dkms` in its `[kmod-cachefiles]` section
keeps yours. A clone of this repository builds the package as well, with
[scripts/build-dkms.sh](scripts/build-dkms.sh).

## How it takes precedence over AlmaLinux's module

Nothing of AlmaLinux's is replaced or excluded. `kmod-cachefiles-<kernel>`
adds a second `cachefiles.ko` in `/lib/modules/<kernel>/extra/cachefiles/`,
and AlmaLinux's depmod configuration prefers `extra` to the kernel's own
modules. Remove the package and AlmaLinux's module is used again.
[The patch and the packages](docs/patch-and-packages.md) explains the
packages in detail.

## Kernel updates

The repository looks for new AlmaLinux kernels on vault.almalinux.org
several times a day and builds them (the schedule is in
[build.yml](.github/workflows/build.yml)); GitHub starts scheduled runs
late, sometimes by many hours. Until then, the dnf plugin in
`kmod-cachefiles` ([rpm/kmod_cachefiles.py](rpm/kmod_cachefiles.py)) holds
that kernel back:
`dnf upgrade` (and `dnf-automatic`) updates everything else and says

```
kmod-cachefiles: kernel 5.14.0-741.30.1.el9_9 is held back until kmod-cachefiles-5.14.0-741.30.1.el9_9.x86_64 is published (dnf --disableplugin=kmod_cachefiles installs it anyway)
```

The first `dnf upgrade` after the module is out installs the kernel and its
module together, so the new kernel never boots with AlmaLinux's own
`cachefiles.ko`. Everything built from that kernel's source (`kernel-devel`,
`kernel-headers`, `perf`, ...) waits with it. dnf looks for new builds in this
repository every 6 hours (`metadata_expire` in the `.repo` file, which
[scripts/publish.sh](scripts/publish.sh) writes).

dnf has no built-in rule for "install this kernel only together with a module
that does not exist yet"; [Holding back kernels](docs/patch-and-packages.md#holding-back-kernels)
explains why the plugin does it this way.

The plugin only works inside dnf. PackageKit (Cockpit's software updates, GNOME
Software) and plain `rpm` don't run it. A kernel installed that way uses
AlmaLinux's `cachefiles.ko` until its build is out and `dnf upgrade` adds it.

- Install a held kernel anyway: `sudo dnf --disableplugin=kmod_cachefiles upgrade`
- Turn the hold off: `enabled = 0` in `/etc/dnf/plugins/kmod_cachefiles.conf`
- See which installed kernels have the patched module:
  `ls /lib/modules/*/extra/cachefiles/cachefiles.ko`

Only the standard kernel is built: not `kernel-rt`, `kernel-64k` or `kernel-debug`.

If AlmaLinux ever ships the fix itself, the patch no longer applies and new
kernels are no longer built. A last update of `kmod-cachefiles` then
removes the plugin, so the `dnf upgrade` after it installs new kernels
again, and the repository will say so; remove the packages
(`sudo dnf remove 'kmod-cachefiles*'`) whenever you like.

## How it is made

On a schedule, a GitHub Actions workflow
([build.yml](.github/workflows/build.yml)) looks for new AlmaLinux kernels.
For each one it reconstructs the exact source of AlmaLinux's `cachefiles.ko`
and proves it by comparing `srcversion`, adds the patch, builds the module for
x86_64 and aarch64, and boots it in a VM with Secure Boot on. Only then does
it sign the packages, release them on GitHub and regenerate the
[repository on GitHub Pages](https://kimsondrup.github.io/almalinux-patch/).

The signing is built so that only code merged to `main` gets a signature,
and so that nothing needs renewing:

- **The keys never leave Scaleway Key Manager.** The module, the packages
  and the repodata are signed by a function on Scaleway that asks Key
  Manager for each signature.
- **Only `main` gets a signature.** The function checks each request's
  GitHub OIDC token and signs only for this repository's workflows on
  `main`, so every signature comes from code that reached `main` through a
  pull request.
- **A module is signed only when two builds of it agree**, in a job that
  builds nothing itself. Both builds compile the same source RPM, which is
  built once, and `kmod-sign` is built once, by a job that cannot sign.
- **Nothing to rotate.** GitHub holds no secret at all: each job proves who
  it is with a short-lived token from GitHub. The functions' own Scaleway API
  keys never leave Scaleway and do not expire, and neither do the signing
  keys, so nothing has to be renewed on a schedule. [Accepted
  risks](docs/security.md#accepted-risks) says why that is safe.

The [documentation](docs/README.md) covers the rest:

| Document | About |
|---|---|
| [Architecture](docs/architecture.md) | The parts and how they connect |
| [The patch and the packages](docs/patch-and-packages.md) | The fix, the source reconstruction, the packages, the kernel hold |
| [Build pipeline](docs/build-pipeline.md) | The build workflow, job by job, and the site |
| [Signing](docs/signing.md) | Keys in Key Manager, the signer, kmod-sign |
| [Function releases](docs/function-releases.md) | How the Scaleway functions are released and deployed |
| [Telemetry](docs/telemetry.md) | Traces, logs and cron monitoring in Sentry |
| [Security model](docs/security.md) | Who can get a signature |
| [Testing](docs/testing.md) | Every check, the Secure Boot VM test, running it locally |
| [Operations](docs/operations.md) | Setting up a copy, changing things, troubleshooting |

## License

Apache-2.0 ([LICENSE](LICENSE)), except:

- [patches/](patches/) are GPL-2.0-or-later ([patches/LICENSE](patches/LICENSE)),
  the license of the kernel file they change.
- The `kmod-cachefiles-<kernel>` packages hold the kernel's `cachefiles`
  module built with the patch, so they are GPL-2.0-only, like the kernel,
  and carry its `COPYING`. Their source RPMs are published next to them.
