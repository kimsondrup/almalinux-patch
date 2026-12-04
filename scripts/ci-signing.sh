#!/bin/bash
# Set up kmod-sign in a GitHub Actions job and print the variables that
# turn signing on, for $GITHUB_ENV (see lib.sh: signing_setup).
#
# Pull requests and act sign with the throwaway keys the tools job made.
# Every other run signs with the signer at SIGNER_URL (config.env), which
# signs only for jobs of this repository's main branch (signing/internal/policy);
# the job needs "id-token: write".
#
# Usage: ci-signing.sh <tools dir> [check]   (the "tools" artifact of build.yml)
#   check: kmod-sign and the public keys only, for a job that checks
#   signatures and signs nothing (build-rpm.sh: KMOD_SIGNED_MODULE)
# shellcheck source=lib.sh
source "$(dirname "$0")/lib.sh"

[[ $# -eq 1 || ($# -eq 2 && $2 == check) ]] || die "usage: $0 <tools dir> [check]"
tools=$(realpath "$1")
kmod_sign=$tools/kmod-sign-$(uname -m)
chmod 0755 "$kmod_sign" # artifacts do not keep the mode
echo "KMOD_SIGN=$kmod_sign"
if [[ ${GITHUB_EVENT_NAME:-} == pull_request || -n ${ACT:-} ]]; then
  [[ -d $tools/keys && -d $tools/private ]] || die "no throwaway keys in $tools"
  echo "KMOD_SIGN_KEYS=$tools/keys"
  if [[ ${2:-} == check ]]; then
    exit 0
  fi
  log "Signing with throwaway keys"
  echo "KMOD_SIGN_LOCAL_KEYS=$tools/private"
else
  echo "KMOD_SIGN_KEYS=$TOP/keys"
  if [[ ${2:-} == check ]]; then
    exit 0
  fi
  [[ -n $SIGNER_URL ]] || die "SIGNER_URL is empty in config.env: set up the signing service (docs/operations.md)"
  [[ -n ${ACTIONS_ID_TOKEN_REQUEST_URL:-} ]] || die "this job cannot get an OIDC token: it needs 'permissions: id-token: write'"
  log "Signing with the signer at $SIGNER_URL"
  echo "KMOD_SIGNER_URL=$SIGNER_URL"
fi
