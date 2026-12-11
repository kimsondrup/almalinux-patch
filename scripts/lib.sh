# shellcheck shell=bash
# Helpers shared by the build scripts. Source this file; do not run it.
set -euo pipefail
shopt -s inherit_errexit extglob

TOP=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
# shellcheck source=../config.env
source "$TOP/config.env"

log() { printf '==> %s\n' "$*" >&2; }
die() { printf 'ERROR: %s\n' "$*" >&2; exit 1; }

# 5.14.0-741.29.1.el9_9 -> 5.14.0
kbase() { echo "${1%%-*}"; }
# 5.14.0-741.29.1.el9_9 -> 741.29.1.el9_9
krel() { echo "${1#*-}"; }
# 5.14.0-741.29.1.el9_9 -> el9_9, the dist tag of the kernel's release
kdist() { echo "${1##*.}"; }
# 5.14.0-741.29.1.el9_9 -> 9.9, the vault directory the kernel is published in
alma_minor() {
  local d=${1##*.el}
  [[ $d =~ ^[0-9]+_[0-9]+$ ]] || die "cannot tell the AlmaLinux minor release of kernel '$1'"
  echo "${d/_/.}"
}
# 5.14.0-741.29.1.el9_9 -> el9
el_major() { local m; m=$(alma_minor "$1"); echo "el${m%%.*}"; }

# The commits of main that touched any of the paths given, one per line.
# Only main's own line of history (--first-parent): git's default history
# simplification can drop a merged branch's commits, so a merge could make
# the list shorter. Needs full git history.
revs() { git -C "$TOP" rev-list --first-parent HEAD -- "$@"; }

# The number of commits that touched any of the paths given: a release
# number that grows whenever one of them changes.
commits() {
  local n
  n=$(revs "$@" | wc -l)
  [[ $n -gt 0 ]] || die "no commit touches $* (shallow clone?)"
  echo "$n"
}

# The directory of the patches a kernel gets, from the top of the repository:
# patches/<dist tag> for a release with a backport of its own, because the
# patches in patches/ do not apply to its cachefiles; else patches. The
# release stands for its cachefiles here, which AlmaLinux has not always kept
# within a release: docs/patch-and-packages.md#one-set-of-patches-per-release.
patch_dir() { # kver
  local d
  d=patches/$(kdist "$1")
  [[ -d $TOP/$d ]] || d=patches
  echo "$d"
}

# The build number that goes into the RPM release of one kernel: it counts
# the commits to the patches in patches/, the kmod spec, the module
# certificate, which every module signature names, and the kernel's own
# release's patches/<dist tag>/, whether that exists or not, so rebuilt RPMs
# upgrade the earlier ones. Other releases' backports are left out, so a
# change to one release's backport rebuilds only that release. Counting the
# patches in patches/ for a release with a backport keeps its number from
# falling when the backport is added or removed.
pkgrel() { # kver
  local n
  n=$({
    revs patches ':(exclude)patches/*/*' rpm/cachefiles-kmod.spec keys/kmod-cachefiles-mok.der
    revs "patches/$(kdist "$1")"
  } | sort -u | wc -l)
  [[ $n -gt 0 ]] || die "no commit touches the patches of $1 (shallow clone?)"
  echo "$n"
}

# Name of the GitHub release (and git tag) holding one build: the SRPM's NVR.
release_tag() { # kver pkgrel
  echo "cachefiles-kmod-$(kbase "$1")-$(krel "$1").$2"
}

# Binary package name for one kernel, e.g. kmod-cachefiles-5.14.0-741.29.1.el9_9.x86_64
kmod_name() { # kver arch
  echo "kmod-cachefiles-$1.$2"
}

kmod_rpm_file() { # kver arch pkgrel
  echo "$(kmod_name "$1" "$2")-$(kbase "$1")-$(krel "$1").$3.$2.rpm"
}

fetch() { # url dest
  log "Downloading $1"
  curl -fsSL --retry 5 --retry-connrefused -o "$2" "$1"
}

# Like fetch, but try each URL in turn; for files that may be in one of
# several places. Usage: fetch_any dest url...
fetch_any() {
  local dest=$1 url
  shift
  for url; do
    if curl -fsSL --retry 5 --retry-connrefused -o "$dest" "$url" 2>/dev/null; then
      log "Downloaded $url"
      return 0
    fi
  done
  die "could not download $(basename "$dest") from any of: $*"
}

# Dies unless the RPM carries a valid signature by one of AlmaLinux's keys.
# It checks against an rpm database of its own, which holds AlmaLinux's keys
# alone: the system's holds every key imported on the machine, such as
# EPEL's.
check_alma_sig() { # rpm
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

# Dies unless the RPM is the package asked for, name-version-release.arch,
# with "src" for the architecture of a source RPM. A signature says who
# made a file, not which file it is: a mirror can serve any of AlmaLinux's
# signed packages under the name asked for, an older kernel's among them.
# The callers check AlmaLinux's signature first.
check_nvra() { # rpm name-version-release.arch
  local got
  got=$(rpm -qp --nosignature --nodigest --qf '%{NAME}-%{VERSION}-%{RELEASE}.%|SOURCEPACKAGE?{src}:{%{ARCH}}|' "$1") ||
    die "cannot read $1"
  [[ $got == "$2" ]] || die "$1 is AlmaLinux's $got, not $2"
  log "$1 is $got"
}

# Download an AlmaLinux binary RPM and check that it is the package asked
# for, signed by AlmaLinux. Binary packages of the current minor release are
# on repo.almalinux.org only, older ones on the vault only. Prints the local
# path.
fetch_alma_rpm() { # repo(BaseOS|AppStream) name kver arch destdir
  local repo=$1 name=$2 kver=$3 arch=$4 dir=$5 path file
  path="$(alma_minor "$kver")/$repo/$arch/os/Packages/$name-$kver.$arch.rpm"
  file="$dir/${path##*/}"
  fetch_any "$file" "$REPO_URL/$path" "$VAULT_URL/$path"
  check_alma_sig "$file"
  check_nvra "$file" "$name-$kver.$arch"
  echo "$file"
}

install_kernel_devel() { # kver arch
  local kver=$1 arch=$2 tmp rpm
  if [[ -d /usr/src/kernels/$kver.$arch ]]; then return 0; fi
  tmp=$(mktemp -d)
  rpm=$(fetch_alma_rpm AppStream kernel-devel "$kver" "$arch" "$tmp")
  dnf -y -q install "$rpm" >&2
  rm -rf "$tmp"
}

# Signing. With KMOD_SIGN set to the kmod-sign binary (signing/cmd/kmod-sign),
# the module, the packages and the repodata are signed: by the signer
# function at SIGNER_URL, with the job's GitHub Actions OIDC token, or with
# throwaway keys in KMOD_SIGN_LOCAL_KEYS (pull requests, act, tests). The
# public keys are read from KMOD_SIGN_KEYS (default keys/). Returns false when
# KMOD_SIGN is unset, and fails when it is set but cannot sign.
signing_setup() {
  [[ -n ${KMOD_SIGN:-} ]] || return 1
  [[ -x $KMOD_SIGN ]] || die "KMOD_SIGN=$KMOD_SIGN is not executable"
  export KMOD_SIGN_KEYS=${KMOD_SIGN_KEYS:-$TOP/keys}
  if [[ -z ${KMOD_SIGN_LOCAL_KEYS:-} ]]; then
    export KMOD_SIGNER_URL=${KMOD_SIGNER_URL:-$SIGNER_URL}
    [[ -n $KMOD_SIGNER_URL ]] || die "KMOD_SIGN is set, but neither SIGNER_URL (config.env) nor KMOD_SIGN_LOCAL_KEYS"
  fi
}

# "AB:CD:..." -> "abcd...", to compare key IDs from modinfo and openssl.
hexid() { tr -d ': \n' | tr 'A-F' 'a-f'; }
