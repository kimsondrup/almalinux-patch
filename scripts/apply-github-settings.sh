#!/bin/bash
# Apply the repository settings, mostly those the signing service relies on
# (docs/security.md):
#
#  - the rulesets in .github/rulesets/*.json: main only changes through
#    pull requests that pass the checks workflow and build.yml's VM test
#    (its vm job), with signed commits, no force pushes and no deletion.
#    Everything on main can sign, so this is what keeps signing in reviewed
#    hands.
#  - the "publish" environment, deployable from main only. The signer signs
#    packages and repodata only for jobs in it.
#  - auto-merge allowed, for the updates .github/renovate.json5 lets Renovate
#    merge once the checks pass (why they cannot reach signing is beside
#    the rule there).
#  - a pull request's branch deleted once it is merged. Signing does not
#    rely on it: merged branches only pile up without it.
#
# Usage: apply-github-settings.sh [owner/repo]   (default: this repository)
# Needs gh, logged in as a repository admin. Safe to run again: it updates
# what exists.
set -euo pipefail

top=$(cd "$(dirname "$0")/.." && pwd)
repo=${1:-$(gh repo view --json nameWithOwner --jq .nameWithOwner)}
log() { printf '==> %s\n' "$*" >&2; }

for f in "$top"/.github/rulesets/*.json; do
  name=$(jq -r .name "$f")
  id=$(gh api "repos/$repo/rulesets" | jq -r --arg name "$name" '.[] | select(.name == $name) | .id')
  if [[ -n $id ]]; then
    log "Updating ruleset $name ($id)"
    gh api -X PUT "repos/$repo/rulesets/$id" --input "$f" >/dev/null
  else
    log "Creating ruleset $name"
    gh api -X POST "repos/$repo/rulesets" --input "$f" >/dev/null
  fi
done

log "Allowing auto-merge (Renovate, see .github/renovate.json5) and deleting merged branches"
gh api -X PATCH "repos/$repo" -F allow_auto_merge=true -F delete_branch_on_merge=true >/dev/null

log "Environment publish: deployments from main only"
gh api -X PUT "repos/$repo/environments/publish" --input - >/dev/null <<<'{"deployment_branch_policy": {"protected_branches": false, "custom_branch_policies": true}}'
policies=$(gh api "repos/$repo/environments/publish/deployment-branch-policies" --jq '.branch_policies[] | "\(.type // "branch") \(.name)"')
if ! grep -qx 'branch main' <<<"$policies"; then
  gh api -X POST "repos/$repo/environments/publish/deployment-branch-policies" -f name=main -f type=branch >/dev/null
fi
extra=$(grep -vx 'branch main' <<<"$policies" || true)
[[ -z $extra ]] || log "WARNING: publish also allows: $extra (remove them in Settings > Environments)"
log "Done: https://github.com/$repo/settings/rules"
