#!/bin/bash
# Build the kmod RPM for this machine's architecture from a cachefiles-kmod
# source RPM, then test it: install it next to the real AlmaLinux kernel
# packages and check that modprobe resolves cachefiles to the patched module.
#
# Usage: build-rpm.sh <cachefiles-kmod .src.rpm> <output dir>
# Env (optional, for Secure Boot), one of
#   KMOD_SIGNED_MODULE, with KMOD_SIGN and KMOD_SIGN_KEYS  a signed copy of the
#     module this build makes, which kmod-sign apply puts in its place
#   KMOD_SIGN (and the variables in lib.sh: signing_setup)  sign with kmod-sign;
#     the signature must be by the certificate in $KMOD_SIGN_KEYS
#   MODULE_SIGNING_KEY and MODULE_SIGNING_CERT  a PEM private key and
#     certificate, for the kernel's sign-file
# Without them the module is not signed.
#   MODULE_OUT  copy the module there and stop before the install test
#
# Runs on AlmaLinux 9 (or a container of it) as root, with rpm-build, cpio,
# gcc, make, elfutils-libelf-devel and kmod installed. The test installs
# kernel-core and kernel-modules-core, so do not run it on a machine you care
# about; use a container.
# shellcheck source=lib.sh
source "$(dirname "$0")/lib.sh"

[[ $# -eq 2 ]] || die "usage: $0 <srpm> <outdir>"
srpm=$(realpath "$1")
outdir=$(realpath -m "$2")
arch=$(uname -m)
vr=$(rpm -qp --qf '%{VERSION}-%{RELEASE}' "$srpm") # 5.14.0-741.29.1.el9_9.3
kver=${vr%.*}
pkgrel=${vr##*.}
kuname=$kver.$arch
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

install_kernel_devel "$kver" "$arch"

sign_args=()
mok=
if [[ -n ${KMOD_SIGNED_MODULE:-} ]]; then
  # build.yml signs modules in a job that builds nothing (sign-modules.sh):
  # the package gets the signed module only if this build made that module.
  [[ -f $KMOD_SIGNED_MODULE ]] || die "$KMOD_SIGNED_MODULE is missing: the module was not signed"
  [[ -x ${KMOD_SIGN:-} ]] || die "KMOD_SIGNED_MODULE needs KMOD_SIGN, the kmod-sign that checks it"
  export KMOD_SIGN_KEYS=${KMOD_SIGN_KEYS:-$TOP/keys}
  mok=$KMOD_SIGN_KEYS/kmod-cachefiles-mok.der
  sign_args=(--define "kmod_sign_cmd $KMOD_SIGN apply $(realpath "$KMOD_SIGNED_MODULE")")
  log "Putting in the module signed in $KMOD_SIGNED_MODULE, if this build made it"
elif signing_setup; then
  mok=$KMOD_SIGN_KEYS/kmod-cachefiles-mok.der
  sign_args=(--define "kmod_sign_cmd $KMOD_SIGN module")
  log "Signing the module with kmod-sign (${KMOD_SIGNER_URL:-throwaway keys in $KMOD_SIGN_LOCAL_KEYS})"
elif [[ -n ${MODULE_SIGNING_KEY:-} && -n ${MODULE_SIGNING_CERT:-} ]]; then
  (umask 077 && printf '%s\n' "$MODULE_SIGNING_KEY" >"$work/key.pem")
  printf '%s\n' "$MODULE_SIGNING_CERT" >"$work/cert.pem"
  subject=$(openssl x509 -noout -subject -in "$work/cert.pem") || die "MODULE_SIGNING_CERT is not a PEM certificate"
  sign_args=(--define "kmod_sign_key $work/key.pem" --define "kmod_sign_cert $work/cert.pem")
  log "Signing the module with $subject"
else
  log "Neither KMOD_SIGN nor MODULE_SIGNING_KEY/MODULE_SIGNING_CERT set: the module will not be signed"
fi
[[ -z $mok || -f $mok ]] || die "$mok is missing (signing-admin export-keys, or kmod-sign init-local)"

mkdir -p "$outdir"
rpmbuild --rebuild --quiet \
  --define "_topdir $work/rpmbuild" \
  --define "_rpmdir $outdir" \
  --define '_build_name_fmt %%{NAME}-%%{VERSION}-%%{RELEASE}.%%{ARCH}.rpm' \
  "${sign_args[@]}" "$srpm" >&2
rm -f "$work/key.pem"

rpm=$outdir/$(kmod_rpm_file "$kver" "$arch" "$pkgrel")
[[ -f $rpm ]] || die "rpmbuild did not produce $rpm"

# --- the module in the package ---------------------------------------------
mkdir "$work/pkg"
(cd "$work/pkg" && rpm2cpio "$rpm" | cpio -idm --quiet)
ko=$work/pkg/lib/modules/$kuname/extra/cachefiles/cachefiles.ko
[[ -f $ko ]] || die "$rpm does not contain extra/cachefiles/cachefiles.ko"
vermagic=$(modinfo -F vermagic "$ko")
[[ $vermagic == "$kuname "* ]] || die "module vermagic '$vermagic' is not for $kuname"
if [[ ${#sign_args[@]} -gt 0 ]]; then
  [[ -n $(modinfo -F signer "$ko") ]] || die "module is not signed"
fi
if [[ -n $mok ]]; then
  # kmod-sign checked the signature itself; this checks it names the
  # certificate users enroll, the way the kernel finds the key: by issuer
  # (modinfo: signer) and serial number (sig_key).
  want=$(openssl x509 -inform DER -in "$mok" -noout -serial | cut -d= -f2 | hexid)
  got=$(modinfo -F sig_key "$ko" | hexid)
  cn=$(openssl x509 -inform DER -in "$mok" -noout -issuer -nameopt multiline | sed -n 's/^ *commonName *= *//p')
  [[ -n $want && ${got##+(0)} == "${want##+(0)}" && $(modinfo -F signer "$ko") == "$cn" ]] ||
    die "module signed by '$(modinfo -F signer "$ko")' $got, not by $mok: '$cn' $want"
fi
modinfo "$ko" | grep -E '^(filename|vermagic|srcversion|depends|signer|sig_key|sig_hashalgo):' >&2

# build.yml's module jobs build each module twice for the sign job; the job
# that packages the signed module runs the install test.
if [[ -n ${MODULE_OUT:-} ]]; then
  install -D -m 0644 "$ko" "$MODULE_OUT"
  log "The module is in $MODULE_OUT"
  exit 0
fi

# --- install test ------------------------------------------------------------
# Install the AlmaLinux kernel packages without their scriptlets (no
# initramfs or boot loader in a container), run depmod as they would, then
# install our package normally and ask modprobe which file it would load.
for p in kernel-core kernel-modules-core; do
  fetch_alma_rpm BaseOS "$p" "$kver" "$arch" "$work" >/dev/null
done
rpm -i --nodeps --noscripts --excludedocs "$work/kernel-core-$kuname.rpm" "$work/kernel-modules-core-$kuname.rpm"
depmod -a "$kuname"
rpm -i "$rpm"
resolved=$(modprobe -S "$kuname" --show-depends cachefiles | awk '/cachefiles\.ko/ {print $2}')
expected=/lib/modules/$kuname/extra/cachefiles/cachefiles.ko
[[ $resolved == "$expected" ]] || die "modprobe would load '$resolved', not $expected"
log "modprobe -S $kuname cachefiles loads $resolved"
rpm -e "$(rpm -qp --qf '%{NAME}' "$rpm")"
resolved=$(modprobe -S "$kuname" --show-depends cachefiles | awk '/cachefiles\.ko/ {print $2}')
[[ $resolved == */kernel/fs/cachefiles/cachefiles.ko* ]] || die "after removal modprobe would load '$resolved'"
rpm -e --nodeps --noscripts "kernel-modules-core-$kver" "kernel-core-$kver"

log "Wrote $rpm"
echo "$rpm"
