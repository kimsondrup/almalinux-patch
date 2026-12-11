#!/bin/bash
# Build the cachefiles-kmod source RPM for one AlmaLinux kernel:
#
#  1. download the kernel source RPM from vault.almalinux.org and check that
#     it is that kernel's, signed by AlmaLinux
#  2. take fs/cachefiles from its tarball and apply AlmaLinux's own kernel
#     patches to it, in the order kernel.spec applies them
#  3. check that this is the code AlmaLinux built: compile it unchanged and
#     compare its srcversion with the cachefiles.ko AlmaLinux ships
#  4. check that the kernel's patches (lib.sh: patch_dir) only change
#     fs/cachefiles and apply cleanly
#  5. build the source RPM from rpm/cachefiles-kmod.spec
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

# git apply in dir, a directory under $work, as a plain patch tool. Inside
# a git repository, git apply leaves out a git patch's files outside the
# directory it runs in, and names a plain diff's files from the
# repository's top, where --include and step 4's check do not expect them:
# run from a checkout's subdirectory, --numstat lists none of a git patch's
# files, so step 4 would pass a patch that changes anything; and with a .git
# above $work, it applies nothing and succeeds.
git_apply() { # dir git-apply-args...
  GIT_CEILING_DIRECTORIES=$work git -C "$1" apply "${@:2}"
}

# --- 1. the AlmaLinux kernel source RPM ------------------------------------
fetch "$VAULT_URL/$minor/BaseOS/Source/Packages/kernel-$kver.src.rpm" "$work/kernel.src.rpm"
check_alma_sig "$work/kernel.src.rpm"
check_nvra "$work/kernel.src.rpm" "kernel-$kver.src"
mkdir "$work/srpm"
(cd "$work/srpm" && rpm2cpio ../kernel.src.rpm | cpio -idm --quiet 'kernel.spec' '*.patch*' 'linux-*.tar.xz')
rm "$work/kernel.src.rpm"

# --- 2. fs/cachefiles as AlmaLinux builds it -------------------------------
# kernel.spec %prep applies its patches with "ApplyPatch <file>" and
# "ApplyOptionalPatch <file>" (skipped when the file has 9 lines or fewer),
# using git apply. rpmspec -P resolves the macros and %if blocks.
rpmspec -P --target "$arch" "$work/srpm/kernel.spec" >"$work/kernel.spec.parsed"
mapfile -t alma_patches < <(
  sed -n '/^%prep/,/^%build/ s/^[[:space:]]*Apply\(Optional\)\{0,1\}Patch[[:space:]]\{1,\}\([^$[:space:]][^[:space:]]*\.patch[^[:space:]]*\).*/\2 \1/p' \
    "$work/kernel.spec.parsed")
# kernel.spec always has at least "ApplyOptionalPatch linux-kernel-test.patch";
# finding nothing means its %prep has changed and this script must follow.
[[ ${#alma_patches[@]} -gt 0 ]] || die "found no ApplyPatch lines in the %prep of kernel.spec"

tree=$work/cachefiles-$kver
mkdir "$tree"
log "Extracting fs/cachefiles from $(basename "$work"/srpm/linux-*.tar.xz)"
tar -xJf "$work"/srpm/linux-*.tar.xz -C "$tree" --strip-components=1 \
  --wildcards --no-wildcards-match-slash '*/fs/cachefiles' '*/COPYING'
[[ -f $tree/fs/cachefiles/Makefile && -f $tree/COPYING ]] || die "tarball has no fs/cachefiles"

decompress() { # patch file -> stdout
  case $1 in
    *.bz2) bunzip2 -c "$1" ;; *.gz) gunzip -c "$1" ;; *.xz) unxz -c "$1" ;; *) cat "$1" ;;
  esac
}
for entry in "${alma_patches[@]}"; do
  read -r name optional <<<"$entry"
  file=$work/srpm/$name
  [[ -f $file ]] || die "kernel.spec applies $name, which is not in the source RPM"
  lines=$(decompress "$file" | wc -l)
  if [[ -n $optional && $lines -le 9 ]]; then continue; fi
  # Only the part of each patch that touches fs/cachefiles matters here.
  stats=$(decompress "$file" | git_apply "$tree" --include='fs/cachefiles/*' --numstat) ||
    die "cannot read AlmaLinux patch $name"
  if [[ -n $stats ]]; then
    log "AlmaLinux patch $name changes fs/cachefiles"
    decompress "$file" | git_apply "$tree" --include='fs/cachefiles/*' ||
      die "cannot apply AlmaLinux patch $name to fs/cachefiles"
  fi
done

# --- 3. same source as the shipped module? --------------------------------
# With CONFIG_MODULE_SRCVERSION_ALL every module carries a srcversion, an MD4
# hash of its source files that leaves out blank space and /* */ comments
# (scripts/mod/sumversion.c), so equal srcversions mean the same code. That
# catches a reconstruction that went wrong; what stops a forged source is
# AlmaLinux's signature, checked in step 1.
install_kernel_devel "$kver" "$arch"
kmc=$(fetch_alma_rpm BaseOS kernel-modules-core "$kver" "$arch" "$work")
mkdir "$work/stock"
(cd "$work/stock" && rpm2cpio "$kmc" | cpio -idm --quiet '*/kernel/fs/cachefiles/cachefiles.ko*')
rm "$kmc"
stock=$(find "$work/stock" -name 'cachefiles.ko*' -print -quit)
[[ -n $stock ]] || die "kernel-modules-core-$kver.$arch has no cachefiles.ko"
want=$(modinfo -F srcversion "$stock")
cp -a "$tree/fs/cachefiles" "$work/verify"
log "Building the unpatched module to compare it with AlmaLinux's"
make -s -C "/usr/src/kernels/$kver.$arch" M="$work/verify" modules >&2
got=$(modinfo -F srcversion "$work/verify/cachefiles.ko")
[[ -n $want && $got == "$want" ]] ||
  die "fs/cachefiles srcversion $got does not match AlmaLinux's cachefiles.ko ($want): the extracted source differs from what AlmaLinux built"
log "srcversion $got matches AlmaLinux's cachefiles.ko"

# --- 4. our patches ---------------------------------------------------------
shopt -s nullglob
pdir=$(patch_dir "$kver")
patches=("$TOP/$pdir"/*.patch)
[[ ${#patches[@]} -gt 0 ]] || die "no patches in $pdir"
log "Patches from $pdir"
cp -a "$tree" "$work/check"
patch_lines='' subjects=''
i=0
for p in "${patches[@]}"; do
  i=$((i + 1))
  outside=$(git_apply "$work/check" --numstat "$p" | awk '$3 !~ /^fs\/cachefiles\// {print $3}')
  [[ -z $outside ]] || die "$(basename "$p") changes files outside fs/cachefiles, but only cachefiles.ko is rebuilt: $outside"
  # %autosetup applies them with patch -p1 and no fuzz; do the same here.
  patch -d "$work/check" -p1 -F0 -s <"$p" || die "$(basename "$p") does not apply to the cachefiles of $kver"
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

url=https://github.com/${GITHUB_REPOSITORY:-}
if [[ -z ${GITHUB_REPOSITORY:-} ]]; then
  remote=$(git -C "$TOP" remote get-url origin 2>/dev/null || true)
  remote=${remote%.git}
  url=https://github.com/${remote##*github.com[:/]}
fi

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
