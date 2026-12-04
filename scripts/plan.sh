#!/bin/bash
# Work out what to build: the newest kernels of each AlmaLinux release in
# config.env that do not yet have a GitHub release with an RPM for every
# architecture. Prints GitHub Actions outputs (name=value lines):
#
#   pkgrel=<build number>
#   srpm=["<kver>", ...]                               source RPMs to build
#   rpm={"include":[{"kver":..,"arch":..,"runner":..}]} binary RPMs to build
#   module={"include":[{.., "build":1}, {.., "build":2}]} the module of each,
#                                                      built twice
#   count=<number of binary RPMs to build>
#   vmtest=["<kver>", ...]                             kernels whose x86_64 RPM
#                                                      is built, for the VM test
#
# Env:
#   GH_TOKEN, GITHUB_REPOSITORY  to read the existing releases (gh)
#   KERNELS     build these kernel versions instead (space separated)
#   PLAN_LIMIT  only the newest N kernels
#   PLAN_ALL=1  build even what is already released (pull request checks)
#   ARCHES, ALMA_RELEASES, KERNELS_PER_RELEASE  override config.env
#
# Runs on AlmaLinux 9 (needs dnf, jq, gh and git with full history).
# shellcheck source=lib.sh
source "$(dirname "$0")/lib.sh"

: "${GITHUB_REPOSITORY:?set GITHUB_REPOSITORY to owner/repo}"
pkgrel=${PKGREL:-$(pkgrel)}

if [[ -n ${KERNELS:-} ]]; then
  kernels=$(tr ' ' '\n' <<<"$KERNELS" | sed '/^$/d' | sort -uV)
else
  kernels=$(
    for rel in $ALMA_RELEASES; do
      repo=vault-${rel//./_}
      dnf -q repoquery --repofrompath="$repo,$VAULT_URL/$rel/BaseOS/Source/" --repo="$repo" \
        --arch src --latest-limit "$KERNELS_PER_RELEASE" --qf '%{version}-%{release}\n' kernel
    done | sed '/^$/d' | sort -uV
  )
fi
[[ -n $kernels ]] || die "found no kernels"
if [[ -n ${PLAN_LIMIT:-} ]]; then
  kernels=$(tail -n "$PLAN_LIMIT" <<<"$kernels")
fi
while read -r k; do
  [[ $k =~ ^[0-9]+\.[0-9]+\.[0-9]+-[0-9.]+\.el[0-9]+_[0-9]+$ ]] || die "not an AlmaLinux kernel version: '$k'"
done <<<"$kernels"

assets=''
if [[ ${PLAN_ALL:-0} != 1 ]]; then
  # shellcheck disable=SC2016 # $t is a jq variable
  assets=$(gh api --paginate "repos/$GITHUB_REPOSITORY/releases?per_page=100" \
    --jq '.[] | .tag_name as $t | .assets[] | "\($t)/\(.name)"')
fi

runner() {
  case $1 in
    x86_64) echo ubuntu-24.04 ;;
    aarch64) echo ubuntu-24.04-arm ;;
    *) die "unsupported architecture $1" ;;
  esac
}

srpms=() rpms=() vmtests=() summary=''
while read -r kver; do
  tag=$(release_tag "$kver" "$pkgrel")
  todo=()
  for arch in $ARCHES; do
    if grep -qxF "$tag/$(kmod_rpm_file "$kver" "$arch" "$pkgrel")" <<<"$assets"; then
      continue
    fi
    todo+=("$arch")
    label=$(runner "$arch")
    entry=$(jq -cn --arg kver "$kver" --arg arch "$arch" --arg runner "$label" \
      '{kver: $kver, arch: $arch, runner: $runner}')
    rpms+=("$entry")
  done
  if [[ " ${todo[*]} " == *" x86_64 "* ]]; then
    vmtests+=("$kver")
  fi
  if [[ ${#todo[@]} -gt 0 ]]; then
    srpms+=("$kver")
    summary+="| $kver | $tag | build ${todo[*]} |"$'\n'
  else
    summary+="| $kver | $tag | released |"$'\n'
  fi
done <<<"$kernels"

{
  echo "### Build plan (build number $pkgrel)"
  echo
  echo "| Kernel | Release | Status |"
  echo "|---|---|---|"
  printf '%s' "$summary"
} | tee -a "${GITHUB_STEP_SUMMARY:-/dev/null}" >&2

srpm_json=$(jq -cn '$ARGS.positional' --args "${srpms[@]}")
rpm_json=$(printf '%s\n' "${rpms[@]}" | jq -cs '{include: .}')
echo "pkgrel=$pkgrel"
echo "srpm=$srpm_json"
echo "rpm=$rpm_json"
echo "module=$(jq -c '{include: [.include[] | (. + {build: 1}), (. + {build: 2})]}' <<<"$rpm_json")"
echo "count=${#rpms[@]}"
echo "vmtest=$(jq -cn '$ARGS.positional' --args "${vmtests[@]}")"
