# shellcheck shell=bash
# fs/cachefiles as AlmaLinux built it, from an AlmaLinux kernel source RPM,
# and our patches on top. scripts/make-srpm.sh (through lib.sh) makes the
# source of the binary packages with it, and dkms/build.sh the module that
# dkms builds on a user's machine, so both take the source the same way, and
# prove the same way that it is the kernel's and the source of its module.
# Source this file; do not run it.
#
# Needs rpm (rpmkeys, rpm2cpio), rpm-build (rpmspec), cpio, xz, git-core
# (git apply), patch, make, gcc and kmod (modinfo).

# The caller's log and die, if it has them (lib.sh does).
declare -F log >/dev/null || log() { printf '==> %s\n' "$*" >&2; }
declare -F die >/dev/null || die() { printf 'ERROR: %s\n' "$*" >&2; exit 1; }

# 5.14.0-741.29.1.el9_9 -> el9_9, the dist tag of the kernel's release
kdist() { echo "${1##*.}"; }
# 5.14.0-741.29.1.el9_9 -> 9.9, the vault directory the kernel is published in
alma_minor() {
  local d=${1##*.el}
  [[ $d =~ ^[0-9]+_[0-9]+$ ]] || die "cannot tell the AlmaLinux minor release of kernel '$1'"
  echo "${d/_/.}"
}

# The directory of our patches for a kernel, relative to the top of a
# checkout or of the dkms package: patches/<dist tag> for a release with a
# backport of its own, because the patches in patches/ do not apply to its
# cachefiles; else patches.
patch_dir_in() { # top kver
  local d
  d=patches/$(kdist "$2")
  [[ -d $1/$d ]] || d=patches
  echo "$d"
}

# Dies unless the RPM carries a valid signature by one of AlmaLinux's keys,
# as rpm checks it against a database that holds AlmaLinux's keys alone:
# the system's holds every key imported on the machine, EPEL's and ours
# among them.
check_alma_signature() { # rpm
  local db out
  db=$(mktemp -d)
  # in English whatever the locale: the result is read from the text
  out=$({ rpmdb --dbpath "$db" --initdb &&
    rpmkeys --dbpath "$db" --import /etc/pki/rpm-gpg/RPM-GPG-KEY-AlmaLinux* &&
    LC_ALL=C rpmkeys --dbpath "$db" --checksig "$1"; } 2>&1) || true
  rm -rf "${db:?}"
  # an unsigned package passes the digest check alone: "digests OK"
  [[ $out == *": digests signatures OK" ]] || die "$1 is not signed by AlmaLinux: $out"
  log "$out"
}

# Unpacks from a kernel source RPM what alma_cachefiles reads: kernel.spec,
# its patches and the linux tarball.
unpack_kernel_srpm() { # srpm dir
  local srpm
  srpm=$(realpath "$1")
  mkdir -p "$2"
  (cd "$2" && rpm2cpio "$srpm" | cpio -idm --quiet 'kernel.spec' '*.patch*' 'linux-*.tar.xz')
}

# Writes fs/cachefiles and COPYING as AlmaLinux built them for an
# architecture into tree, from a kernel source RPM that unpack_kernel_srpm
# unpacked: the linux tarball's, with each of AlmaLinux's patches that
# changes fs/cachefiles applied in the order kernel.spec applies them.
alma_cachefiles() { # srpm-dir arch tree
  local srpm=$1 arch=$2 tree=$3 entry name optional file lines stats
  local -a alma_patches
  # kernel.spec %prep applies its patches with "ApplyPatch <file>" and
  # "ApplyOptionalPatch <file>" (skipped when the file has 9 lines or
  # fewer), using git apply. rpmspec -P resolves the macros and %if blocks.
  rpmspec -P --target "$arch" "$srpm/kernel.spec" >"$srpm/kernel.spec.parsed"
  mapfile -t alma_patches < <(
    sed -n '/^%prep/,/^%build/ s/^[[:space:]]*Apply\(Optional\)\{0,1\}Patch[[:space:]]\{1,\}\([^$[:space:]][^[:space:]]*\.patch[^[:space:]]*\).*/\2 \1/p' \
      "$srpm/kernel.spec.parsed")
  # kernel.spec always has at least "ApplyOptionalPatch linux-kernel-test.patch";
  # finding nothing means its %prep has changed and this script must follow.
  [[ ${#alma_patches[@]} -gt 0 ]] || die "found no ApplyPatch lines in the %prep of kernel.spec"

  mkdir -p "$tree"
  log "Extracting fs/cachefiles from $(basename "$srpm"/linux-*.tar.xz)"
  tar -xJf "$srpm"/linux-*.tar.xz -C "$tree" --strip-components=1 \
    --wildcards --no-wildcards-match-slash '*/fs/cachefiles' '*/COPYING'
  [[ -f $tree/fs/cachefiles/Makefile && -f $tree/COPYING ]] || die "tarball has no fs/cachefiles"

  for entry in "${alma_patches[@]}"; do
    read -r name optional <<<"$entry"
    file=$srpm/$name
    [[ -f $file ]] || die "kernel.spec applies $name, which is not in the source RPM"
    lines=$(decompress "$file" | wc -l)
    if [[ -n $optional && $lines -le 9 ]]; then continue; fi
    # Only the part of each patch that touches fs/cachefiles matters here.
    stats=$(decompress "$file" | git apply --include='fs/cachefiles/*' --numstat) ||
      die "cannot read AlmaLinux patch $name"
    if [[ -n $stats ]]; then
      log "AlmaLinux patch $name changes fs/cachefiles"
      # git looks for a repository in tree and its parents, and applies the
      # patch to one it finds, such as a .git someone made in /var/tmp: in
      # tree's alone
      decompress "$file" | GIT_CEILING_DIRECTORIES=$(dirname "$tree") git -C "$tree" apply --include='fs/cachefiles/*' ||
        die "cannot apply AlmaLinux patch $name to fs/cachefiles"
    fi
  done
}

decompress() { # patch file -> stdout
  case $1 in
    *.bz2) bunzip2 -c "$1" ;; *.gz) gunzip -c "$1" ;; *.xz) unxz -c "$1" ;; *) cat "$1" ;;
  esac
}

# check_kernel_srpm refuses a package that is not the source RPM of
# kernel-<kver>. A signature says who made a file, not which it is: a
# repository or a mirror can serve any of AlmaLinux's signed packages under
# the kernel's name, the binary kernel package among them, and
# alma_cachefiles parses the spec of what unpack_kernel_srpm unpacks. The
# callers check the signature first.
check_kernel_srpm() { # file kver
  local nvr is_source
  nvr=$(rpm -qp --nosignature --nodigest --qf '%{NAME}-%{VERSION}-%{RELEASE}' "$1") || die "cannot read $1"
  [[ $nvr == "kernel-$2" ]] || die "$1 is AlmaLinux's $nvr, not kernel-$2"
  is_source=$(rpm -qp --nosignature --nodigest --qf '%{SOURCEPACKAGE}' "$1")
  [[ $is_source == 1 ]] || die "$1 is AlmaLinux's binary package kernel-$2, not its source RPM"
}

# Dies unless the unpatched fs/cachefiles in tree, built against a kernel's
# build directory, has the srcversion of AlmaLinux's cachefiles.ko for that
# kernel. With CONFIG_MODULE_SRCVERSION_ALL the srcversion is a hash of the
# module's source files, so equal srcversions mean equal sources. It builds
# a copy beside tree, <tree>.unpatched, so the caller's clean-up of tree's
# directory takes it too when the build fails. When the srcversions differ,
# it removes the kept copy of tree the caller names, so it is not used again.
prove_alma_source() { # tree kernel-build-dir alma-module [kept copy of tree]
  local verify=$1.unpatched want got
  want=$(modinfo -F srcversion "$3") || die "cannot read the srcversion of $3"
  mkdir "$verify"
  cp -a "$1/fs/cachefiles/." "$verify/"
  log "Building the unpatched module to compare it with AlmaLinux's"
  make -s -C "$2" M="$verify" modules >&2
  got=$(modinfo -F srcversion "$verify/cachefiles.ko")
  rm -rf "${verify:?}"
  if [[ -z $want || $got != "$want" ]]; then
    [[ -z ${4:-} ]] || rm -rf "${4:?}"
    die "fs/cachefiles srcversion $got does not match AlmaLinux's cachefiles.ko ($want): the extracted source differs from what AlmaLinux built"
  fi
  log "srcversion $got matches AlmaLinux's cachefiles.ko"
}

# Applies patches to tree as %autosetup does, with patch -p1 and no fuzz,
# and dies on a patch that changes anything outside fs/cachefiles: only
# cachefiles.ko is rebuilt.
apply_patches() { # tree patch...
  local tree=$1 p outside
  shift
  for p; do
    log "Applying $p"
    outside=$(git apply --numstat "$p" | awk '$3 !~ /^fs\/cachefiles\// {print $3}')
    [[ -z $outside ]] || die "$(basename "$p") changes files outside fs/cachefiles, but only cachefiles.ko is rebuilt: $outside"
    patch -d "$tree" -p1 -F0 -s <"$p" || die "$(basename "$p") does not apply to this kernel's fs/cachefiles"
  done
}
