# shellcheck shell=bash
# Helpers shared by the build scripts. Source this file; do not run it.
set -euo pipefail
shopt -s inherit_errexit extglob

TOP=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
# shellcheck source=../config.env
source "$TOP/config.env"

log() { printf '==> %s\n' "$*" >&2; }
die() { printf 'ERROR: %s\n' "$*" >&2; exit 1; }
# kdist, alma_minor, patch_dir_in, check_alma_signature and the steps of
# make-srpm.sh that the dkms package runs as well
# shellcheck source=cachefiles-source.sh
source "$TOP/scripts/cachefiles-source.sh"

# 5.14.0-741.29.1.el9_9 -> 5.14.0
kbase() { echo "${1%%-*}"; }
# 5.14.0-741.29.1.el9_9 -> 741.29.1.el9_9
krel() { echo "${1#*-}"; }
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

# The directory of the patches a kernel gets, from the top of the
# repository (cachefiles-source.sh: patch_dir_in).
patch_dir() { patch_dir_in "$TOP" "$1"; } # kver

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

# The version of the cachefiles-dkms package: the commits to what it is
# built from and to scripts/build-dkms.sh, which builds it, so it grows
# whenever the package would change.
dkms_version() {
  commits dkms scripts/cachefiles-source.sh scripts/build-dkms.sh patches rpm/cachefiles-dkms.spec LICENSE
}

# The repository's URL on GitHub, for the packages' URL field: from
# GITHUB_REPOSITORY in a workflow, else from the clone's origin.
repo_url() {
  local remote
  if [[ -n ${GITHUB_REPOSITORY:-} ]]; then
    echo "https://github.com/$GITHUB_REPOSITORY"
    return
  fi
  remote=$(git -C "$TOP" remote get-url origin 2>/dev/null || true)
  remote=${remote%.git}
  echo "https://github.com/${remote##*github.com[:/]}"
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

# Fail unless the RPM carries a valid AlmaLinux signature
# (cachefiles-source.sh: check_alma_signature). Also imports AlmaLinux's keys
# into the system's rpm database, for the rpm -i of build-rpm.sh's install
# test.
check_alma_sig() { # rpm
  rpmkeys --import /etc/pki/rpm-gpg/RPM-GPG-KEY-AlmaLinux*
  check_alma_signature "$1"
}

# Download an AlmaLinux binary RPM and check its signature. Binary packages
# of the current minor release are on repo.almalinux.org only, older ones on
# the vault only. Prints the local path.
fetch_alma_rpm() { # repo(BaseOS|AppStream) name kver arch destdir
  local repo=$1 name=$2 kver=$3 arch=$4 dir=$5 path file
  path="$(alma_minor "$kver")/$repo/$arch/os/Packages/$name-$kver.$arch.rpm"
  file="$dir/${path##*/}"
  fetch_any "$file" "$REPO_URL/$path" "$VAULT_URL/$path"
  check_alma_sig "$file"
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
