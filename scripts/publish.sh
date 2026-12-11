#!/bin/bash
# Publish the packages built by this run and generate the dnf repository.
#
#  1. sign the new packages (when KMOD_SIGN is set)
#  2. upload them to one GitHub release per build, named after the SRPM
#  3. download every released package, refuse any without a valid signature
#     of ours (when KMOD_SIGN is set), add the kmod-cachefiles meta package
#     and the cachefiles-dkms package (each built and signed only when it
#     changed, else taken from its release) and write the repository site:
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
# gh, jq and git, in a clone with full history.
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
  local db f out bad=()
  db=$(mktemp -d -p "$work")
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
  gh release list --repo "$GITHUB_REPOSITORY" --limit 1000 --json tagName \
    --jq '.[].tagName | select(startswith("cachefiles-kmod-"))' |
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

# The meta package's release is the number of commits to the files it is
# built from, then the number of kernels it lists, so it changes exactly when
# the package would; a change to how this loop fills in the template must
# touch the spec as well. A release already out is taken from its GitHub
# release, kmod-cachefiles-<version>-<release>, instead of being built and
# signed again.
url=https://github.com/$GITHUB_REPOSITORY
meta_commits=$(commits rpm/kmod-cachefiles.spec rpm/kmod_cachefiles.py rpm/kmod_cachefiles.conf rpm/LICENSE)
for dir in "$site"/el*/*/; do
  dir=${dir%/}
  arch=${dir##*/}
  [[ $arch != source ]] || continue
  mapfile -t names < <(for f in "$dir"/kmod-cachefiles-*.el*.rpm; do rpmq '%{NAME}\n' "$f"; done | sort -uV)
  requires=$(
    for name in "${names[@]}"; do
      echo "Requires:       ($name if kernel-uname-r = ${name#kmod-cachefiles-})"
    done
  )
  spec=$(<"$TOP/rpm/kmod-cachefiles.spec")
  spec=${spec//@RELEASE@/$meta_commits.${#names[@]}}
  spec=${spec//@URL@/$url}
  spec=${spec//@REQUIRES@/$requires}
  printf '%s\n' "$spec" >"$work/kmod-cachefiles.spec"
  vr=$(rpmspec -q --srpm --qf '%{VERSION}-%{RELEASE}' "$work/kmod-cachefiles.spec")
  tag=kmod-cachefiles-$vr
  file=$tag.$arch.rpm

  assets=
  if [[ -z $local_only ]]; then
    assets=$(gh release view "$tag" --repo "$GITHUB_REPOSITORY" --json assets --jq '.assets[].name' 2>/dev/null || true)
  fi
  if grep -qxF "$file" <<<"$assets"; then
    gh release download "$tag" --repo "$GITHUB_REPOSITORY" --pattern "$file" --dir "$dir"
    require_ours "$dir/$file"
    # The release counts kernels without naming them: once every release of
    # a kernel is deleted, the same count can stand for other kernels.
    listed=$(rpmq '[%{REQUIRENAME}\n]' "$dir/$file" | sed -n 's/^(\(kmod-cachefiles-[^ ]*\) if .*/\1/p' | sort -uV)
    [[ $listed == "$(printf '%s\n' "${names[@]}")" ]] ||
      die "release $tag lists other kernels than the repository has; commit a change to rpm/kmod-cachefiles.spec to give the meta package a new release"
    log "kmod-cachefiles $vr ($arch) is unchanged: taken from release $tag"
    continue
  fi

  rpmbuild -bb --quiet --target "$arch" \
    --define "_topdir $work/meta" --define "_sourcedir $TOP/rpm" --define "_rpmdir $dir" \
    --define '_build_name_fmt %%{NAME}-%%{VERSION}-%%{RELEASE}.%%{ARCH}.rpm' \
    "$work/kmod-cachefiles.spec"
  sign_rpms "$dir/$file"
  if [[ -n $local_only ]]; then
    continue
  elif [[ -n $assets ]]; then
    log "Adding $file to release $tag"
    gh release upload "$tag" --repo "$GITHUB_REPOSITORY" "$dir/$file"
  else
    log "Creating release $tag"
    gh release create "$tag" --repo "$GITHUB_REPOSITORY" --target "${GITHUB_SHA:?}" --latest=false \
      --title "kmod-cachefiles $vr" \
      --notes "The kmod-cachefiles meta package. Install it from the dnf repository; see the README." \
      "$dir/$file"
  fi
done

# The dkms package (build-dkms.sh), noarch, goes to each architecture of
# el9, and its source RPM to el9/source. Like the meta package, they are
# built and signed only when their version has no release yet,
# cachefiles-dkms-<version>-1, and taken from that release otherwise; one
# the release lacks, as when an upload failed, is built and added to it.
dkms_file=cachefiles-dkms-$(dkms_version)-1.noarch.rpm
dkms_tag=${dkms_file%.noarch.rpm}
dkms_src=$dkms_tag.src.rpm
released=''
assets=''
if [[ -z $local_only ]] &&
  assets=$(gh release view "$dkms_tag" --repo "$GITHUB_REPOSITORY" --json assets --jq '.assets[].name' 2>/dev/null); then
  released=1
fi
present=() missing=()
for f in "$dkms_file" "$dkms_src"; do
  if grep -qxF "$f" <<<"$assets"; then present+=("$f"); else missing+=("$f"); fi
done
if [[ ${#missing[@]} -gt 0 ]]; then
  "$TOP/scripts/build-dkms.sh" "$work" >/dev/null
  sign_rpms "${missing[@]/#/$work/}"
fi
if [[ ${#present[@]} -gt 0 ]]; then
  # the released files, not those just built, which differ in their bytes
  gh release download "$dkms_tag" --repo "$GITHUB_REPOSITORY" --clobber --dir "$work" "${present[@]/#/--pattern=}"
  require_ours "${present[@]/#/$work/}"
  log "Taken from release $dkms_tag: ${present[*]}"
fi
if [[ -n $local_only || ${#missing[@]} -eq 0 ]]; then
  :
elif [[ -n $released ]]; then
  log "Adding ${missing[*]} to release $dkms_tag"
  gh release upload "$dkms_tag" --repo "$GITHUB_REPOSITORY" "${missing[@]/#/$work/}"
else
  log "Creating release $dkms_tag"
  gh release create "$dkms_tag" --repo "$GITHUB_REPOSITORY" --target "${GITHUB_SHA:?}" --latest=false \
    --title "cachefiles-dkms ${dkms_tag#cachefiles-dkms-}" \
    --notes "The cachefiles-dkms package and its source RPM. Install it from the dnf repository; see the README." \
    "$work/$dkms_file" "$work/$dkms_src"
fi
# A signature of ours says who made a file, not which package it is.
for f in "$dkms_file" "$dkms_src"; do
  [[ $(rpmq '%{NAME}-%{VERSION}-%{RELEASE}' "$work/$f") == "$dkms_tag" ]] ||
    die "$f of release $dkms_tag is $(rpmq '%{NAME}-%{VERSION}-%{RELEASE}' "$work/$f"), not $dkms_tag"
done
[[ $(rpmq '%{SOURCEPACKAGE}' "$work/$dkms_src") == 1 ]] || die "$dkms_src of release $dkms_tag is not a source RPM"
[[ $(rpmq '%{SOURCEPACKAGE}' "$work/$dkms_file") != 1 ]] || die "$dkms_file of release $dkms_tag is a source RPM"
for dir in "$site"/el9/*/; do
  [[ ${dir%/} != */source ]] || continue
  cp "$work/$dkms_file" "$dir"
done
mkdir -p "$site/el9/source"
cp "$work/$dkms_src" "$site/el9/source/"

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
# if this site cannot be reached, dnf goes on without it; kmod-cachefiles
# then holds back every kernel that is not installed yet
skip_if_unavailable=1
$gpgcheck

[kmod-cachefiles-source]
name=Patched cachefiles.ko for AlmaLinux \$releasever - Source
baseurl=${pages_url}el\$releasever/source/
enabled=0
$gpgcheck
EOF

# One table row per package on the site, newest kernel first and the meta
# and dkms packages above them all; within a kernel, newest build first.
package_rows() {
  local f name version release arch built kernel build dkms_listed=
  for f in "$site"/el*/*/*.rpm; do
    IFS=$'\t' read -r name version release arch built < <(rpmq '%{NAME}\t%{VERSION}\t%{RELEASE}\t%{ARCH}\t%{BUILDTIME}\n' "$f")
    case $name in
      kmod-cachefiles) kernel=all build=$release ;;
      cachefiles-dkms)
        if [[ $f == *.src.rpm ]]; then
          kernel=all build=$version arch=source
        else # the same file is in each architecture's directory
          [[ -z $dkms_listed ]] || continue
          dkms_listed=1 kernel=all build=$version
        fi ;;
      kmod-cachefiles-*) kernel=${name#kmod-cachefiles-} build=${release##*.} ;;
      cachefiles-kmod) kernel=$version-${release%.*} build=${release##*.} arch=source ;;
      *) die "no row for package $f" ;;
    esac
    kernel=${kernel%."$arch"}
    printf '%s\t%s\t%s\t<tr><td><a href="%s">%s</a></td><td>%s</td><td>%s</td><td>%s</td><td>%s</td><td>%s</td></tr>\n' \
      "$kernel" "$build" "$arch" "${f#"$site"/}" "${f##*/}" "$kernel" "$arch" "$build" \
      "$(numfmt --to=iec-i --suffix=B "$(stat -c %s "$f")")" "$(date -u -d "@$built" +%F)"
  done | sort -t $'\t' -k1,1Vr -k2,2Vr -k3,3 | cut -f4-
}

{
  cat <<EOF
<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>kmod-cachefiles: patched cachefiles.ko for AlmaLinux</title>
<style>
  body { font: 16px/1.5 system-ui, sans-serif; max-width: 72rem; margin: 2rem auto; padding: 0 1rem; color: #1f2328; }
  pre { background: #f6f8fa; padding: .75rem 1rem; overflow-x: auto; border-radius: 6px; }
  code, td:first-child { font: 14px ui-monospace, monospace; }
  .warn { background: #fff8c5; padding: .5rem 1rem; border-radius: 6px; }
  .scroll { overflow-x: auto; }
  table { border-collapse: collapse; width: 100%; }
  th, td { padding: .35rem 1rem .35rem 0; text-align: left; white-space: nowrap; }
  thead th { border-bottom: 2px solid #d0d7de; }
  tbody td { border-bottom: 1px solid #eaeef2; }
  tbody tr:hover { background: #f6f8fa; }
  input[type=search] { font: inherit; padding: .3rem .6rem; width: 22rem; max-width: 100%; border: 1px solid #d0d7de; border-radius: 6px; }
  #count { color: #59636e; margin-left: .5rem; }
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
<p>Or have dkms build the module on the machine, from AlmaLinux's own
source:</p>
<pre><code>sudo dnf config-manager --add-repo ${pages_url}kmod-cachefiles.repo
sudo dnf install epel-release
sudo dnf install cachefiles-dkms</code></pre>
<p>Read the <a href="$url#readme">README</a> before you install it.</p>
<h2>Packages</h2>
EOF
  cat <<'EOF'
<p class="filter" hidden><label for="filter">Filter</label>
<input id="filter" type="search" placeholder="741.29 x86_64" autocomplete="off">
<span id="count"></span></p>
<div class="scroll">
<table id="packages">
<thead><tr><th>File</th><th>Kernel</th><th>Arch</th><th>Build</th><th>Size</th><th>Built</th></tr></thead>
<tbody>
EOF
  package_rows
  cat <<'EOF'
</tbody>
</table>
</div>
<script>
// Shows the rows that contain every word typed in the filter.
const filter = document.getElementById("filter");
const count = document.getElementById("count");
const rows = Array.from(document.querySelectorAll("#packages tbody tr"), (row) => ({
  row,
  text: Array.from(row.cells, (cell) => cell.textContent).join(" ").toLowerCase(),
}));
function apply() {
  const words = filter.value.toLowerCase().split(/\s+/).filter(Boolean);
  let shown = 0;
  for (const { row, text } of rows) {
    row.hidden = !words.every((word) => text.includes(word));
    if (!row.hidden) shown++;
  }
  count.textContent = shown + " of " + rows.length + " packages";
}
filter.addEventListener("input", apply);
document.querySelector(".filter").hidden = false;
apply();
</script>
EOF
  echo "<p>Updated $(date -u '+%Y-%m-%d %H:%M UTC').</p>"
  echo '</body>'
  echo '</html>'
} >"$site/index.html"

log "Repository written to $site:"
(cd "$site" && find . -name '*.rpm' | sort)
echo "changed=true" >&"$result"
