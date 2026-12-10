#!/bin/bash
# Builds the patched cachefiles.ko for one installed AlmaLinux kernel from
# AlmaLinux's own source. dkms runs it (dkms.conf: MAKE) in its build
# directory, a copy of /usr/src/cachefiles-<version>, when a kernel or the
# cachefiles-dkms package is installed; dkms then signs the module and
# installs it.
#
#  1. download the kernel's source RPM with dnf: from the machine's
#     baseos-source repository, or else from the kernel's release on
#     vault.almalinux.org, which keeps the kernels of older releases; and
#     check AlmaLinux's signature
#  2. take fs/cachefiles from it as AlmaLinux built it
#  3. build that unpatched and compare its srcversion with the kernel's own
#     cachefiles.ko, which is where the kernel's package put it until dkms
#     installs ours: dkms then keeps it in its tree, and puts it back when
#     ours goes
#  4. apply our patches and build fs/cachefiles/cachefiles.ko
#
# Steps 2 to 4 are those scripts/make-srpm.sh runs for the binary packages
# (cachefiles-source.sh). When a step fails, the kernel keeps AlmaLinux's
# own module; dkms says so, and keeps what this printed in make.log in its
# build directory.
#
# Usage: build.sh <kernel> <kernel build directory> <dkms tree>
#   e.g. build.sh 5.14.0-741.33.1.el9_9.x86_64 /lib/modules/5.14.0-741.33.1.el9_9.x86_64/build /var/lib/dkms
set -euo pipefail
shopt -s inherit_errexit nullglob extglob

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=../scripts/cachefiles-source.sh
source "$here/cachefiles-source.sh"

[[ $# -eq 3 ]] || die "usage: $0 <kernel> <kernel build directory> <dkms tree>"
kernel=$1 kdir=$2 dkms_tree=$3
arch=${kernel##*.}
kver=${kernel%.*}
minor=$(alma_minor "$kver")

# Its module would sit beside ours in extra/, and depmod would pick one.
if rpm -q "kmod-cachefiles-$kernel" >/dev/null; then
  die "kmod-cachefiles-$kernel, the binary package, installs the patched module for this kernel: remove it to have dkms build the module"
fi

# The source RPM and the linux tarball in it are large: not in /tmp, which
# may be in memory.
work=$(mktemp -d -p /var/tmp cachefiles-dkms.XXXXXX)
trap 'rm -rf "$work"' EXIT

# --- 1. the kernel's source RPM ----------------------------------------------
srpm=kernel-$kver.src.rpm
log "Downloading $srpm"
if ! dnf -q --disablerepo='*' --enablerepo=baseos-source download --source --destdir "$work" "kernel-$kver" >&2; then
  vault=https://vault.almalinux.org/$minor/BaseOS/Source/
  log "Not in baseos-source; downloading it from $vault"
  dnf -q --disablerepo='*' --repofrompath="cachefiles-vault,$vault" --enablerepo=cachefiles-vault \
    download --source --destdir "$work" "kernel-$kver" >&2 || die "cannot download $srpm"
fi
[[ -f $work/$srpm ]] || die "dnf did not download $srpm"
check_alma_signature "$work/$srpm"
unpack_kernel_srpm "$work/$srpm" "$work/srpm"
rm "$work/$srpm"

# --- 2. fs/cachefiles as AlmaLinux built it ----------------------------------
alma_cachefiles "$work/srpm" "$arch" "$work/tree"
rm -rf "$work/srpm"

# --- 3. the source of the kernel's own module? ---------------------------------
ko='cachefiles.ko?(.xz|.gz|.zst)'
# shellcheck disable=SC2206 # $ko is a glob
alma=(/lib/modules/"$kernel"/kernel/fs/cachefiles/$ko "$dkms_tree/cachefiles/original_module/$kernel/$arch"/$ko)
[[ ${#alma[@]} -gt 0 ]] || die "found AlmaLinux's cachefiles.ko of kernel $kernel neither in /lib/modules/$kernel/kernel/fs/cachefiles nor in $dkms_tree/cachefiles/original_module"
prove_alma_source "$work/tree" "$kdir" "${alma[0]}"

# --- 4. our patches, and the module ----------------------------------------------
pdir=$(patch_dir_in "$here" "$kver")
patches=("$here/$pdir"/*.patch)
[[ ${#patches[@]} -gt 0 ]] || die "no patches in $pdir"
log "Patches from $pdir"
apply_patches "$work/tree" "${patches[@]}"
rm -rf "$here/fs"
mkdir "$here/fs"
cp -a "$work/tree/fs/cachefiles" "$here/fs/"
make -C "$kdir" M="$here/fs/cachefiles" modules
