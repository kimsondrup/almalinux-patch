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
#     check that it is AlmaLinux's kernel-<version>-<release>, signed
#  2. take fs/cachefiles from it as AlmaLinux built it
#  3. build that unpatched and compare its srcversion with the kernel's own
#     cachefiles.ko; and keep the source, proven, in /var/cache/cachefiles-dkms
#  4. apply the package's patches, from its directory in /usr/src, and build
#     fs/cachefiles/cachefiles.ko
#
# A later build for the kernel, a rebuild or the package's upgrade, takes
# the source from that cache instead of steps 1 and 2, and needs no network;
# step 3 proves it again. Steps 2 to 4 are those scripts/make-srpm.sh runs
# for the binary packages (cachefiles-source.sh). When a step fails, the
# kernel keeps the module it had, AlmaLinux's or the one an earlier build
# installed, and dkms names the log that holds what this printed, which the
# module's next build replaces.
#
# Usage: build.sh <kernel> <kernel build directory> <dkms tree> <package directory>
#   e.g. build.sh 5.14.0-741.33.1.el9_9.x86_64 /lib/modules/5.14.0-741.33.1.el9_9.x86_64/build \
#          /var/lib/dkms /usr/src/cachefiles-5
set -euo pipefail
shopt -s inherit_errexit nullglob extglob

# The paths this deletes under, and what they are made of, are readonly once
# set, so they cannot be pointed elsewhere: an assignment to one stops the
# script, and a function's local of the same name is refused. Not arch,
# which cachefiles-source.sh's alma_cachefiles takes as a local.
here=$(cd "$(dirname "$0")" && pwd)
readonly here
# shellcheck source=../scripts/cachefiles-source.sh
source "$here/cachefiles-source.sh"

[[ $# -eq 4 ]] || die "usage: $0 <kernel> <kernel build directory> <dkms tree> <package directory>"
readonly kernel=$1 kdir=$2 dkms_tree=$3 pkg=$4
[[ -d $pkg/patches ]] || die "$pkg, the package's directory, has no patches"
arch=${kernel##*.}
readonly kver=${kernel%.*}
minor=$(alma_minor "$kver")
readonly minor

# Its module would sit beside ours in extra/, and depmod would pick one.
if rpm -q "kmod-cachefiles-$kernel" >/dev/null; then
  die "kmod-cachefiles-$kernel, the binary package, installs the patched module for this kernel: remove it to have dkms build the module"
fi

# AlmaLinux's own module, for step 3: where the kernel's package put it until
# dkms installs ours. dkms then keeps it in its tree, and puts it back when
# ours goes.
ko='cachefiles.ko?(.xz|.gz|.zst)'
# shellcheck disable=SC2206 # $ko is a glob
alma=(/lib/modules/"$kernel"/kernel/fs/cachefiles/$ko "$dkms_tree/cachefiles/original_module/$kernel/$arch"/$ko)
[[ ${#alma[@]} -gt 0 ]] || die "found AlmaLinux's cachefiles.ko of kernel $kernel neither in /lib/modules/$kernel/kernel/fs/cachefiles nor in $dkms_tree/cachefiles/original_module"

# The source RPM and the linux tarball in it are large: not in /tmp, which
# may be in memory.
work=$(mktemp -d -p /var/tmp cachefiles-dkms.XXXXXX)
readonly work
trap 'rm -rf "${work:?}"' EXIT

# A kept source is fs/cachefiles and COPYING as alma_cachefiles writes them.
# A change to what it holds is a new format: the sources kept in another go.
readonly cache_format=1 cache_root=/var/cache/cachefiles-dkms
readonly cache=$cache_root/$cache_format/$kernel
from_cache=
if [[ -d $cache ]] && cp -a "$cache" "$work/tree"; then
  from_cache=1
  log "AlmaLinux's fs/cachefiles of $kver from $cache, which an earlier build kept"
else
  rm -rf "${work:?}/tree" # what a copy that failed left

  # --- 1. the kernel's source RPM --------------------------------------------
  # Kernels excluded from upgrades (exclude= in dnf.conf) are excluded from
  # downloads as well.
  srpm=kernel-$kver.src.rpm
  log "Downloading $srpm"
  if ! dnf -q --disableexcludes=all --disablerepo='*' --enablerepo=baseos-source \
    download --source --destdir "$work" "kernel-$kver" >&2; then
    vault=https://vault.almalinux.org/$minor/BaseOS/Source/
    log "Not in baseos-source; downloading it from $vault"
    dnf -q --disableexcludes=all --disablerepo='*' --repofrompath="cachefiles-vault,$vault" --enablerepo=cachefiles-vault \
      download --source --destdir "$work" "kernel-$kver" >&2 || die "cannot download $srpm"
  fi
  [[ -f $work/$srpm ]] || die "dnf did not download $srpm"
  check_alma_signature "$work/$srpm"
  check_kernel_srpm "$work/$srpm" "$kver"
  unpack_kernel_srpm "$work/$srpm" "$work/srpm"
  rm "$work/$srpm"

  # --- 2. fs/cachefiles as AlmaLinux built it --------------------------------
  alma_cachefiles "$work/srpm" "$arch" "$work/tree"
  rm -rf "${work:?}/srpm"
fi
readonly from_cache

# --- 3. the source of the kernel's own module? ---------------------------------
# A kept source that fails the comparison goes; any other failure leaves it.
prove_alma_source "$work/tree" "$kdir" "${alma[0]}" ${from_cache:+"$cache"}

# The sources kept in another format, or for kernels no longer installed, go.
# Without its trailing slash, a symbolic link goes, not what it points to.
drop_other_sources() {
  local d status=0
  for d in "$cache_root"/*/; do
    d=${d%/}
    [[ $d == "$cache_root/$cache_format" ]] || rm -rf "${d:?}" || status=1
  done
  for d in "$cache_root/$cache_format"/*/; do
    d=${d%/}
    [[ -d /lib/modules/${d##*/}/kernel ]] || rm -rf "${d:?}" || status=1
  done
  return "$status"
}
# This kernel's is replaced whole, so a build that stops halfway leaves none.
# The next build runs its Makefile as root: it is root's and writable by
# root alone, whatever owners and modes AlmaLinux's tarball gave it.
keep_source() {
  mkdir -p "$cache_root/$cache_format" && rm -rf "${cache:?}.new" &&
    cp -a "$work/tree" "$cache.new" &&
    chown -R 0:0 "$cache.new" && chmod -R go-w "$cache.new" &&
    mv -T "$cache.new" "$cache"
}
drop_other_sources || log "Could not remove all the sources kept in $cache_root for other kernels"
if [[ -z $from_cache ]]; then
  if keep_source; then
    log "Kept the source in $cache for the next build"
  else
    log "Could not keep the source in $cache: the next build downloads it again"
  fi
fi

# --- 4. our patches, and the module ----------------------------------------------
pdir=$(patch_dir_in "$pkg" "$kver")
patches=("$pkg/$pdir"/*.patch)
[[ ${#patches[@]} -gt 0 ]] || die "no patches in $pkg/$pdir"
if [[ -d /etc/dkms/cachefiles/patches ]]; then
  log "Not applied: the patches in /etc/dkms/cachefiles/patches. To build the package with changes of your own, see its README"
fi
apply_patches "$work/tree" "${patches[@]}"
rm -rf "${here:?}/fs"
mkdir "$here/fs"
cp -a "$work/tree/fs/cachefiles" "$here/fs/"
make -C "$kdir" M="$here/fs/cachefiles" modules
