#!/bin/bash
# Run the build workflow locally with act (https://github.com/nektos/act),
# with Docker or Podman (set DOCKER_HOST to Podman's socket).
#
# Usage: scripts/act.sh [kernel versions] [architectures]
#   e.g. scripts/act.sh 5.14.0-741.29.1.el9_9
# Without kernel versions it builds the newest ones, as config.env says.
# Architectures default to x86_64.
#
# The publish job then builds the repository from the packages it has just
# built and leaves GitHub releases and Pages alone; the site is saved as the
# "site" artifact under $ACT_ARTIFACTS (default /tmp/act-artifacts). The
# deploy, vmtest and dkms jobs are skipped. Everything is signed with
# throwaway keys (scripts/ci-signing.sh). More act flags can follow the two
# arguments.
#
# act 0.2.99's artifact server rejects artifact actions newer than v4
# (nektos/act#6022), so this runs a copy of the workflow that uses the v4
# ones below. The jobs without a container of their own run in the image
# build.yml's plan job names. Needs yq (mikefarah/yq).
set -euo pipefail

# renovate: datasource=github-tags depName=actions/upload-artifact
upload=actions/upload-artifact@ea165f8d65b6e75b540449e92b4886f43607fa02 # v4.6.2
# renovate: datasource=github-tags depName=actions/download-artifact
download=actions/download-artifact@d3f86a106a0bac45b974a628896c90dbdf5c8093 # v4.3.0

top=$(cd "$(dirname "$0")/.." && pwd)
kernels=${1:-}
arches=${2:-x86_64}
shift $(($# < 2 ? $# : 2))
artifacts=${ACT_ARTIFACTS:-/tmp/act-artifacts}

wf=$(mktemp --suffix=.yml)
trap 'rm -f "$wf"' EXIT
UPLOAD=$upload DOWNLOAD=$download yq '
  with(.jobs[].steps[] | select(.uses // "" | test("^actions/upload-artifact@"));
    .uses = strenv(UPLOAD) | .uses line_comment = "") |
  with(.jobs[].steps[] | select(.uses // "" | test("^actions/download-artifact@"));
    .uses = strenv(DOWNLOAD) | .uses line_comment = "")
' "$top/.github/workflows/build.yml" >"$wf"
image=$(yq -e '.jobs.plan.container' "$top/.github/workflows/build.yml")

if [[ -z ${GITHUB_TOKEN:-} ]]; then
  GITHUB_TOKEN=$(gh auth token) # plan.sh reads the releases with it
fi
export GITHUB_TOKEN

cd "$top"
act workflow_dispatch -W "$wf" \
  --input kernels="$kernels" --input arches="$arches" \
  -s GITHUB_TOKEN -P "ubuntu-24.04=$image" \
  --artifact-server-path "$artifacts" --container-daemon-socket - "$@"
