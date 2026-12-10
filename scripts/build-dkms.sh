#!/bin/bash
# Build the cachefiles-dkms package (rpm/cachefiles-dkms.spec) from this
# checkout. Its /usr/src/cachefiles-<version> holds dkms/'s dkms.conf and
# build.sh, scripts/cachefiles-source.sh, which build.sh sources, patches/,
# and LICENSE for the scripts. Nothing in it is built: dkms builds the module
# on the machine. publish.sh builds the package with this; so can anyone,
# from a clone.
#
# Usage: build-dkms.sh <output dir>
# Env: DKMS_VERSION  the package's version (default: lib.sh: dkms_version,
#                    from the git history)
# Writes the package and its source RPM, which builds it again without this
# checkout, and prints the path of the package.
#
# Runs on AlmaLinux 9 with rpm-build, in a clone with full history.
# shellcheck source=lib.sh
source "$(dirname "$0")/lib.sh"

[[ $# -eq 1 ]] || die "usage: $0 <output dir>"
outdir=$(realpath -m "$1")
version=${DKMS_VERSION:-$(dkms_version)}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
shopt -u patsub_replacement 2>/dev/null || true # keep '&' literal in ${x//a/b}

tree=$work/cachefiles-$version
mkdir -p "$tree" "$work/src"
conf=$(<"$TOP/dkms/dkms.conf")
printf '%s\n' "${conf//@VERSION@/$version}" >"$tree/dkms.conf"
install -m 0644 "$TOP/dkms/build.sh" "$TOP/scripts/cachefiles-source.sh" "$TOP/LICENSE" "$tree/"
cp -r "$TOP/patches" "$tree/"
tar -C "$work" --sort=name --owner=0 --group=0 --numeric-owner --mtime=@0 \
  -czf "$work/src/cachefiles-$version.tar.gz" "cachefiles-$version"

spec=$(<"$TOP/rpm/cachefiles-dkms.spec")
spec=${spec//@VERSION@/$version}
spec=${spec//@URL@/$(repo_url)}
if [[ $spec =~ @[A-Z_]+@ ]]; then die "unfilled ${BASH_REMATCH[0]} left in the spec"; fi
printf '%s\n' "$spec" >"$work/src/cachefiles-dkms.spec"

mkdir -p "$outdir"
rpmbuild -ba --quiet --define "_topdir $work/rpmbuild" --define "_sourcedir $work/src" \
  --define "_rpmdir $outdir" --define "_srcrpmdir $outdir" \
  --define '_build_name_fmt %%{NAME}-%%{VERSION}-%%{RELEASE}.%%{ARCH}.rpm' \
  "$work/src/cachefiles-dkms.spec" >&2
rpm=$outdir/cachefiles-dkms-$version-1.noarch.rpm
srpm=$outdir/cachefiles-dkms-$version-1.src.rpm
[[ -f $rpm && -f $srpm ]] || die "rpmbuild did not produce $rpm and $srpm"
log "Wrote $rpm and $srpm"
echo "$rpm"
