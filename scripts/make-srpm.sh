#!/bin/bash
# Build the cachefiles-kmod source RPM for one AlmaLinux kernel:
#
#  1. download the kernel source RPM from vault.almalinux.org and check its
#     AlmaLinux signature, and that it is the kernel's source RPM
#  2. take fs/cachefiles from its tarball and apply AlmaLinux's own kernel
#     patches to it, in the order kernel.spec applies them
#  3. prove that this is the source AlmaLinux built: compile it unchanged and
#     compare its srcversion with the cachefiles.ko AlmaLinux ships
#  4. check that the kernel's patches (lib.sh: patch_dir) only change
#     fs/cachefiles and apply cleanly
#  5. build the source RPM from rpm/cachefiles-kmod.spec
#
# Steps 2 to 4 are cachefiles-source.sh's, which the cachefiles-dkms package
# runs as well.
#
# Usage: make-srpm.sh <kernel version-release> <output dir>
#   e.g. make-srpm.sh 5.14.0-741.29.1.el9_9 out
# Env: PKGREL  build number for the RPM release (default: from git history)
#
# Runs on AlmaLinux 9 (or a container of it) with rpm-build, cpio, git-core,
# gcc, make, elfutils-libelf-devel and kmod installed, as root (it installs
# kernel-devel).
# shellcheck source=lib.sh
source "$(dirname "$0")/lib.sh"

[[ $# -eq 2 ]] || die "usage: $0 <kernel-version-release> <outdir>"
kver=$1
minor=$(alma_minor "$kver")
outdir=$(realpath -m "$2")
pkgrel=${PKGREL:-$(pkgrel "$kver")}
arch=$(uname -m)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
shopt -u patsub_replacement 2>/dev/null || true # keep '&' literal in ${x//a/b}

# --- 1. the AlmaLinux kernel source RPM ------------------------------------
fetch "$VAULT_URL/$minor/BaseOS/Source/Packages/kernel-$kver.src.rpm" "$work/kernel.src.rpm"
check_alma_sig "$work/kernel.src.rpm"
check_kernel_srpm "$work/kernel.src.rpm" "$kver"
unpack_kernel_srpm "$work/kernel.src.rpm" "$work/srpm"
rm "$work/kernel.src.rpm"

# --- 2. fs/cachefiles as AlmaLinux builds it -------------------------------
tree=$work/cachefiles-$kver
alma_cachefiles "$work/srpm" "$arch" "$tree"

# --- 3. same source as the shipped module? --------------------------------
install_kernel_devel "$kver" "$arch"
kmc=$(fetch_alma_rpm BaseOS kernel-modules-core "$kver" "$arch" "$work")
mkdir "$work/stock"
(cd "$work/stock" && rpm2cpio "$kmc" | cpio -idm --quiet '*/kernel/fs/cachefiles/cachefiles.ko*')
rm "$kmc"
stock=$(find "$work/stock" -name 'cachefiles.ko*' -print -quit)
[[ -n $stock ]] || die "kernel-modules-core-$kver.$arch has no cachefiles.ko"
prove_alma_source "$tree" "/usr/src/kernels/$kver.$arch" "$stock"

# --- 4. our patches ---------------------------------------------------------
shopt -s nullglob
pdir=$(patch_dir "$kver")
patches=("$TOP/$pdir"/*.patch)
[[ ${#patches[@]} -gt 0 ]] || die "no patches in $pdir"
log "Patches from $pdir"
cp -a "$tree" "$work/check"
apply_patches "$work/check" "${patches[@]}"
patch_lines='' subjects=''
i=0
for p in "${patches[@]}"; do
  i=$((i + 1))
  patch_lines+="Patch$i: $(basename "$p")"$'\n'
  subject=$(sed -n 's/^Subject: *\(\[[^]]*\] *\)\{0,1\}//p' "$p" | head -1)
  subjects+="  * ${subject:-$(basename "$p")}"$'\n'
done

# --- 5. source RPM -----------------------------------------------------------
src=$work/rpmsrc
mkdir "$src"
cp "${patches[@]}" "$src/"
tar -C "$work" --sort=name --owner=0 --group=0 --numeric-owner --mtime=@0 \
  -cJf "$src/cachefiles-$kver.tar.xz" "cachefiles-$kver"

url=$(repo_url)
spec=$(<"$TOP/rpm/cachefiles-kmod.spec")
spec=${spec//@KVER@/$kver}
spec=${spec//@KBASE@/$(kbase "$kver")}
spec=${spec//@KREL@/$(krel "$kver")}
spec=${spec//@PKGREL@/$pkgrel}
spec=${spec//@URL@/$url}
spec=${spec//@PATCHES@/${patch_lines%$'\n'}}
spec=${spec//@PATCH_SUBJECTS@/${subjects%$'\n'}}
if [[ $spec =~ @[A-Z_]+@ ]]; then die "unfilled ${BASH_REMATCH[0]} left in the spec"; fi
printf '%s\n' "$spec" >"$src/cachefiles-kmod.spec"

mkdir -p "$outdir"
rpmbuild -bs --quiet --define "_sourcedir $src" --define "_srcrpmdir $outdir" "$src/cachefiles-kmod.spec" >&2
srpm="$outdir/$(release_tag "$kver" "$pkgrel").src.rpm"
[[ -f $srpm ]] || die "rpmbuild did not produce $srpm"
log "Wrote $srpm"
echo "$srpm"
