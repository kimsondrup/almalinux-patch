#!/bin/bash
# Install kmod-sign in a GitHub Actions job and print the variables that
# turn signing on, for $GITHUB_ENV (see lib.sh: signing_setup).
#
# Pull requests and act sign with the throwaway keys the tools job made.
# Every other run signs with the signer at SIGNER_URL (config.env), which
# signs only for jobs of this repository's main branch (signing/internal/policy);
# the job needs "id-token: write".
#
# Usage: ci-signing.sh <tools dir>   (the "tools" artifact of build.yml)
# Runs as root (installs to /usr/local/bin).
# shellcheck source=lib.sh
source "$(dirname "$0")/lib.sh"

[[ $# -eq 1 ]] || die "usage: $0 <tools dir>"
tools=$(realpath "$1")
install -m 0755 "$tools/kmod-sign-$(uname -m)" /usr/local/bin/kmod-sign
echo "KMOD_SIGN=/usr/local/bin/kmod-sign"
if [[ ${GITHUB_EVENT_NAME:-} == pull_request || -n ${ACT:-} ]]; then
  [[ -d $tools/keys && -d $tools/private ]] || die "no throwaway keys in $tools"
  log "Signing with throwaway keys"
  echo "KMOD_SIGN_KEYS=$tools/keys"
  echo "KMOD_SIGN_LOCAL_KEYS=$tools/private"
else
  [[ -n $SIGNER_URL ]] || die "SIGNER_URL is empty in config.env: set up the signing service (docs/operations.md)"
  [[ -n ${ACTIONS_ID_TOKEN_REQUEST_URL:-} ]] || die "this job cannot get an OIDC token: it needs 'permissions: id-token: write'"
  log "Signing with the signer at $SIGNER_URL"
  echo "KMOD_SIGN_KEYS=$TOP/keys"
  echo "KMOD_SIGNER_URL=$SIGNER_URL"
fi
