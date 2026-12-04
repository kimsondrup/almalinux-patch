#!/bin/bash
# Sign the kernel modules that two builds made byte for byte the same, for
# build.yml's sign job, which builds nothing. A module whose two builds
# differ, or that only one build made, is not signed.
#
# Usage: sign-modules.sh <modules dir> <out dir>
#   <modules dir>/module-<kver>-<arch>-<build>/cachefiles.ko, build 1 and 2
#   (build.yml's module artifacts), signed as <out dir>/<kver>-<arch>.ko
# Env: as lib.sh: signing_setup (scripts/ci-signing.sh prints it)
# shellcheck source=lib.sh
source "$(dirname "$0")/lib.sh"

[[ $# -eq 2 ]] || die "usage: $0 <modules dir> <out dir>"
signing_setup || die "signing is not set up (scripts/ci-signing.sh)"
mkdir -p "$2"
failed=0
for first in "$1"/module-*-1/cachefiles.ko; do
  [[ -e $first ]] || die "no module in $1"
  name=$(basename "$(dirname "$first")")
  name=${name#module-}
  name=${name%-1}
  second=$1/module-$name-2/cachefiles.ko
  if [[ ! -f $second ]]; then
    echo "::error::$name: only one build made the module, so it is not signed"
    failed=1
  elif ! cmp -s "$first" "$second"; then
    echo "::error::$name: the two builds made different modules, so it is not signed"
    failed=1
  else
    cp "$first" "$2/$name.ko"
    "$KMOD_SIGN" module "$2/$name.ko"
  fi
done
exit "$failed"
