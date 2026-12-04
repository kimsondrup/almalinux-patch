#!/bin/bash
# Publish the packages built by this run and generate the dnf repository.
#
#  1. sign the new packages (when KMOD_SIGN is set)
#  2. upload them to one GitHub release per build, named after the SRPM
#  3. download every released package, refuse any without a valid signature
#     of ours (when KMOD_SIGN is set), add the kmod-cachefiles meta package
#     and write the repository site:
#       <site>/kmod-cachefiles.repo, RPM-GPG-KEY-kmod-cachefiles, index.html
#       <site>/el9/{x86_64,aarch64,source}/  packages and repodata
#
# The GitHub releases are the permanent store; the site is rebuilt from them
# every time, so it can be thrown away and redeployed at will.
#
# Usage: publish.sh <dist dir> <site dir>
#   <dist dir>  the packages this run built
#   <site dir>  where to write the site (must not exist, or be empty)
# Prints "changed=true|false" for GitHub Actions.
# Env:
#   GH_TOKEN, GITHUB_REPOSITORY, GITHUB_SHA
#   PUBLISH_LOCAL=1         leave GitHub alone and make the site from <dist dir>
#                           only (the default when running under act)
#   REBUILD_SITE=1          make the site even when <dist dir> is empty
#   KMOD_SIGN               kmod-sign, to sign packages and repodata (see
#                           lib.sh: signing_setup); the public key and the
#                           module certificate are published from
#                           $KMOD_SIGN_KEYS (default keys/)
#   PAGES_URL               base URL of the site (default: asked from GitHub)
#
# Runs on AlmaLinux 9 with createrepo_c, rpm-build, python3-rpm-macros, rpm-sign,
# gh and jq.
# shellcheck source=lib.sh
source "$(dirname "$0")/lib.sh"

: "${GITHUB_REPOSITORY:?set GITHUB_REPOSITORY to owner/repo}"
[[ $# -eq 2 ]] || die "usage: $0 <dist dir> <site dir>"
# Stdout is the step's output file, so only the result goes there: what
# the commands print (gh prints a release's URL) goes to the log.
exec {result}>&1 >&2
dist=$(realpath "$1")
site=$(realpath -m "$2")
local_only=${PUBLISH_LOCAL:-${ACT:+1}}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
shopt -s nullglob
shopt -u patsub_replacement 2>/dev/null || true

mkdir -p "$site"
[[ -z $(ls -A "$site") ]] || die "$site is not empty"

rpmq() { rpm -qp --nosignature --nodigest --qf "$1" "$2"; }

new=("$dist"/*.rpm)
if [[ ${#new[@]} -eq 0 && -z ${REBUILD_SITE:-} ]]; then
  log "Nothing new to publish"
  echo "changed=false" >&"$result"
  exit 0
fi

# --- 1. signing --------------------------------------------------------------
signing=0
if signing_setup; then
  keyid=$("$KMOD_SIGN" key-id)
  # rpmsign runs %__gpg as "gpg"; kmod-sign then acts as gpg would.
  mkdir "$work/bin"
  ln -s "$KMOD_SIGN" "$work/bin/gpg"
  signing=1
  log "Signing with OpenPGP key $keyid (kmod-sign, ${KMOD_SIGNER_URL:-throwaway keys})"
else
  log "KMOD_SIGN not set: packages and repodata will NOT be signed"
fi
# Sign packages this run built. It is called for nothing else: a package
# that reached a release any other way is never signed by us.
sign_rpms() {
  [[ $signing == 1 && $# -gt 0 ]] || return 0
  log "Signing $# package(s)"
  rpmsign --addsign --define "__gpg $work/bin/gpg" --define "_gpg_name $keyid" "$@"
}
# Die unless every package given carries a valid signature by our key, as
# rpm checks it against a database that holds our key alone. Anyone who can
# write to the releases can add a package there; dnf would refuse one
# without our signature, and so does the site.
require_ours() {
  [[ $signing == 1 && $# -gt 0 ]] || return 0
  local db=$work/rpmdb f out bad=()
  mkdir "$db"
  rpmdb --dbpath "$db" --initdb
  rpmkeys --dbpath "$db" --import "$KMOD_SIGN_KEYS/RPM-GPG-KEY-kmod-cachefiles"
  for f; do
    # an unsigned package passes the digest check alone: "digests OK"
    if ! out=$(rpmkeys --dbpath "$db" --checksig "$f" 2>&1) || [[ $out != *": digests signatures OK" ]]; then
      bad+=("${f##*/}")
    fi
  done
  [[ ${#bad[@]} -eq 0 ]] || die "released packages without a valid signature of ours: ${bad[*]}"
}
sign_rpms "${new[@]}"

# --- 2. GitHub releases --------------------------------------------------------
if [[ -z $local_only ]]; then
  declare -A by_tag=()
  for f in "${new[@]}"; do
    tag=cachefiles-kmod-$(rpmq '%{VERSION}-%{RELEASE}' "$f")
    by_tag[$tag]+="$f"$'\n'
  done
  for tag in "${!by_tag[@]}"; do
    mapfile -t files <<<"${by_tag[$tag]%$'\n'}"
    if existing=$(gh release view "$tag" --repo "$GITHUB_REPOSITORY" --json assets --jq '.assets[].name' 2>/dev/null); then
      upload=()
      for f in "${files[@]}"; do
        # The source RPM of a build never changes; keep the one released first.
        if [[ $f == *.src.rpm ]] && grep -qxF "$(basename "$f")" <<<"$existing"; then continue; fi
        upload+=("$f")
      done
      log "Adding ${#upload[@]} package(s) to release $tag"
      if [[ ${#upload[@]} -gt 0 ]]; then
        gh release upload "$tag" --repo "$GITHUB_REPOSITORY" --clobber "${upload[@]}"
      fi
    else
      vr=${tag#cachefiles-kmod-}
      kver=${vr%.*}
      srpm=$(printf '%s\n' "${files[@]}" | grep '\.src\.rpm$' | head -1 || true)
      {
        echo "cachefiles.ko for the AlmaLinux kernel \`$kver\`, build ${vr##*.}, made from ${GITHUB_SHA:-HEAD}."
        echo
        if [[ -n $srpm ]]; then rpmq '%{DESCRIPTION}\n' "$srpm"; echo; fi
        echo "Install it from the dnf repository; see the README."
      } >"$work/notes.md"
      log "Creating release $tag"
      gh release create "$tag" --repo "$GITHUB_REPOSITORY" --target "${GITHUB_SHA:?}" \
        --title "cachefiles.ko for $kver (build ${vr##*.})" --notes-file "$work/notes.md" "${files[@]}"
    fi
  done
fi

# --- 3. the repository -----------------------------------------------------------
pool=$work/pool
mkdir "$pool"
if [[ -n $local_only ]]; then
  if [[ ${#new[@]} -gt 0 ]]; then cp "${new[@]}" "$pool/"; fi
else
  gh release list --repo "$GITHUB_REPOSITORY" --limit 1000 --json tagName --jq '.[].tagName' |
    grep '^cachefiles-kmod-' |
    while read -r tag; do
      gh release download "$tag" --repo "$GITHUB_REPOSITORY" --pattern '*.rpm' --dir "$pool" --skip-existing
    done
fi
pkgs=("$pool"/*.rpm)
require_ours "${pkgs[@]}"

for f in "${pkgs[@]}"; do
  rel=$(rpmq '%{RELEASE}' "$f")
  [[ $rel =~ \.(el[0-9]+)_ ]] || die "cannot tell the EL release of $f"
  if [[ $f == *.src.rpm ]]; then
    dir=$site/${BASH_REMATCH[1]}/source
  else
    dir=$site/${BASH_REMATCH[1]}/$(rpmq '%{ARCH}' "$f")
  fi
  mkdir -p "$dir"
  mv "$f" "$dir/"
done

url=https://github.com/$GITHUB_REPOSITORY
stamp=$(date -u +%Y%m%d%H%M%S)
for dir in "$site"/el*/*/; do
  dir=${dir%/}
  arch=${dir##*/}
  [[ $arch != source ]] || continue
  requires=$(
    for f in "$dir"/kmod-cachefiles-*.el*.rpm; do rpmq '%{NAME}\n' "$f"; done | sort -uV |
      while read -r name; do
        echo "Requires:       ($name if kernel-uname-r = ${name#kmod-cachefiles-})"
      done
  )
  spec=$(<"$TOP/rpm/kmod-cachefiles.spec")
  spec=${spec//@RELEASE@/$stamp}
  spec=${spec//@URL@/$url}
  spec=${spec//@REQUIRES@/$requires}
  printf '%s\n' "$spec" >"$work/kmod-cachefiles.spec"
  rpmbuild -bb --quiet --target "$arch" \
    --define "_topdir $work/meta" --define "_sourcedir $TOP/rpm" --define "_rpmdir $dir" \
    --define '_build_name_fmt %%{NAME}-%%{VERSION}-%%{RELEASE}.%%{ARCH}.rpm' \
    "$work/kmod-cachefiles.spec"
  sign_rpms "$dir/kmod-cachefiles-1-$stamp.$arch.rpm"
done

for dir in "$site"/el*/*/; do
  createrepo_c --quiet --general-compress-type=gz "$dir"
  if [[ $signing == 1 ]]; then
    "$KMOD_SIGN" openpgp --armor -o "$dir/repodata/repomd.xml.asc" "$dir/repodata/repomd.xml"
  fi
done

# --- keys, .repo file, index page ------------------------------------------------
pages_url=${PAGES_URL:-}
if [[ -z $pages_url && -z $local_only ]]; then
  pages_url=$(gh api "repos/$GITHUB_REPOSITORY/pages" --jq .html_url 2>/dev/null || true)
fi
if [[ -z $pages_url ]]; then
  owner=${GITHUB_REPOSITORY%%/*}
  pages_url=https://${owner,,}.github.io/${GITHUB_REPOSITORY#*/}/
fi
pages_url=${pages_url%/}/

if [[ $signing == 1 ]]; then
  cp "$KMOD_SIGN_KEYS/RPM-GPG-KEY-kmod-cachefiles" "$site/"
  # Every module was signed for this certificate (build-rpm.sh checks).
  cp "$KMOD_SIGN_KEYS/kmod-cachefiles-mok.der" "$site/"
  gpgcheck="gpgcheck=1
repo_gpgcheck=1
gpgkey=${pages_url}RPM-GPG-KEY-kmod-cachefiles"
else
  gpgcheck="gpgcheck=0
repo_gpgcheck=0"
fi

cat >"$site/kmod-cachefiles.repo" <<EOF
[kmod-cachefiles]
name=Patched cachefiles.ko for AlmaLinux \$releasever - \$basearch
baseurl=${pages_url}el\$releasever/\$basearch/
enabled=1
# kmod-cachefiles holds new kernels back until it sees their module here
metadata_expire=6h
$gpgcheck

[kmod-cachefiles-source]
name=Patched cachefiles.ko for AlmaLinux \$releasever - Source
baseurl=${pages_url}el\$releasever/source/
enabled=0
$gpgcheck
EOF

{
  cat <<EOF
<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>kmod-cachefiles: patched cachefiles.ko for AlmaLinux</title>
<style>
  body { font: 16px/1.5 system-ui, sans-serif; max-width: 52rem; margin: 2rem auto; padding: 0 1rem; color: #1f2328; }
  pre { background: #f6f8fa; padding: .75rem 1rem; overflow-x: auto; border-radius: 6px; }
  code { font: 14px ui-monospace, monospace; }
  table { border-collapse: collapse; } td, th { padding: .2rem .8rem .2rem 0; text-align: left; }
  .warn { background: #fff8c5; padding: .5rem 1rem; border-radius: 6px; }
</style>
</head>
<body>
<h1>kmod-cachefiles</h1>
<p>AlmaLinux's own <code>cachefiles.ko</code>, rebuilt with the patches from
<a href="$url">$url</a>, for each new AlmaLinux kernel.</p>
EOF
  if [[ $signing != 1 ]]; then
    echo '<p class="warn">The packages in this repository are not signed.</p>'
  fi
  cat <<EOF
<pre><code>sudo dnf config-manager --add-repo ${pages_url}kmod-cachefiles.repo
sudo dnf install kmod-cachefiles</code></pre>
<p>Read the <a href="$url#readme">README</a> before you install it.</p>
<h2>Kernels</h2>
<table>
<tr><th>Package</th><th>Build</th></tr>
EOF
  for f in "$site"/el*/*/kmod-cachefiles-*.el*.rpm; do
    printf '<tr><td><a href="%s">%s</a></td><td>%s</td></tr>\n' \
      "${f#"$site"/}" "$(rpmq '%{NAME}' "$f")" "$(rpmq '%{RELEASE}' "$f" | sed 's/.*\.//')"
  done | sort -rV
  echo '</table>'
  echo "<p>Updated $(date -u '+%Y-%m-%d %H:%M UTC').</p>"
  echo '</body>'
  echo '</html>'
} >"$site/index.html"

log "Repository written to $site:"
(cd "$site" && find . -name '*.rpm' | sort)
echo "changed=true" >&"$result"
