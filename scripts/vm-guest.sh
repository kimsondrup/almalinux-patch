#!/bin/bash
# Runs inside the VM that scripts/vm-test.sh boots, as root, with its output
# on the console, the serial port that vm-test.sh reads. It only sets up and
# sequences; the checks are the VM specs (test/vm), which it runs from the
# seed disc.
#
#   install <kernel>  first boot, from cloud-init: install the kernel and our
#                     package from the seed disc, and what the patch specs
#                     need from AlmaLinux's repositories; then reboot into
#                     the kernel
#   check <kernel>    second boot, from kmod-test.service: run the specs
#
# Each phase ends the VM on failure, so vm-test.sh need not wait for its
# timeout. It prints KMODTEST: lines, which vm-test.sh looks for.
set -uo pipefail
# Through /dev/console, not /dev/ttyS0: the serial getty hangs up every file
# open on /dev/ttyS0 when it starts, which can be in the middle of the specs,
# and writes to such a file are lost. A hangup leaves /dev/console's files
# alone.
exec >/dev/console 2>&1

phase=${1:-} kernel=${2:-}
seed=/mnt/seed

fail() {
  echo "KMODTEST: FAIL: $*"
  systemctl poweroff
  exit 1
}

[[ -n $kernel ]] || fail "usage: $0 install|check <kernel>"
if ! mountpoint -q "$seed"; then
  mkdir -p "$seed"
  mount -o ro LABEL=cidata "$seed" || fail "cannot mount the seed disc"
fi

case $phase in
install)
  set -x
  # AlmaLinux's kernel packages, with dnf checking their signatures as it
  # does a repository's
  dnf -y --setopt=localpkg_gpgcheck=1 install "$seed"/rpms/kernel-*.rpm || fail "dnf install of the kernel"
  # Ours carries no package signature yet: the publish job signs only what
  # passed this test, and checks every released package's signature
  # (publish.sh: require_ours). Its module signature is what this test checks.
  dnf -y --nogpgcheck install "$seed"/rpms/kmod-cachefiles-*.rpm || fail "dnf install of our package"
  dnf -y install nfs-utils cachefilesd container-selinux || fail "dnf install of the patch specs' packages"
  grubby --set-default "/boot/vmlinuz-$kernel" || fail "grubby"
  systemctl enable kmod-test.service || fail "enable kmod-test.service"
  systemctl reboot
  ;;
check)
  if ! KMOD_KERNEL=$kernel KMOD_SEED=$seed "$seed/vm.test" -ginkgo.v -ginkgo.no-color; then
    journalctl -k -b --no-pager | tail -n 30
    fail "the VM specs failed"
  fi
  echo "KMODTEST: PASS"
  systemctl poweroff
  ;;
*)
  fail "unknown phase '$phase'"
  ;;
esac
