#!/bin/bash
# Boot a built module the way users get it, in a VM with Secure Boot on, and
# run the VM specs (test/vm) there.
#
# An AlmaLinux 9 cloud image boots through shim with the firmware's Microsoft
# keys, and with the module certificate in the MOK list, as if a user had
# enrolled it with mokutil. On the first boot, scripts/vm-guest.sh installs
# the AlmaLinux kernel and our package from the seed disc, and reboots into
# that kernel. On the second, it runs the VM specs, which check that:
#   - Secure Boot is on, the kernel is locked down, and it trusts the module
#     certificate from the MOK list
#   - a copy of our module without its signature is refused
#   - modprobe loads ours, and the kernel is not tainted as having loaded an
#     unsigned module
#   - the patch works: with AlmaLinux's module, a confined task's reads from
#     the fscache cache are denied; with ours they succeed
#
# Usage: vm-test.sh <kmod-cachefiles-<kernel>.x86_64 RPM> <certificate> <vm.test>
#   <certificate>  the module certificate, kmod-cachefiles-mok.der: keys/'s,
#                  or a throwaway one made by kmod-sign init-local
#   <vm.test>      the VM specs, compiled for x86_64 (test/vm/doc.go says how)
# Env:
#   VM_CACHE    where to keep the cloud image (default ~/.cache/kmod-cachefiles-vm)
#   VM_TIMEOUT  minutes to wait for the VM (default 40)
#   TMPDIR      where the VM's disk grows while it runs
#
# Runs on Ubuntu 24.04 with qemu-system-x86, ovmf, python3-virt-firmware,
# genisoimage, openssl, jq and curl. Uses KVM when /dev/kvm is usable, else
# TCG (much slower). Prints the VM's serial console. A spec's warning, a
# "KMODTEST: WARN:" line, becomes a warning annotation in GitHub Actions.
# shellcheck source=lib.sh
source "$(dirname "$0")/lib.sh"

images=https://repo.almalinux.org/almalinux/9/cloud/x86_64/images

# The latest GenericCloud image, downloaded into the cache once, as an
# overlay disk at $1.
disk_image() { # disk
  local sums sum image cache=${VM_CACHE:-$HOME/.cache/kmod-cachefiles-vm}
  sums=$(curl -fsSL --retry 5 "$images/CHECKSUM")
  sum=$(awk '$2 == "AlmaLinux-9-GenericCloud-latest.x86_64.qcow2" {print $1}' <<<"$sums")
  image=$(awk -v s="$sum" '$1 == s && $2 !~ /latest/ {print $2; exit}' <<<"$sums")
  [[ -n $sum && -n $image ]] || die "cannot find the latest GenericCloud image in $images/CHECKSUM"
  mkdir -p "$cache"
  if [[ ! -f $cache/$image ]]; then
    rm -f "$cache"/AlmaLinux-9-GenericCloud-*.qcow2
    fetch "$images/$image" "$cache/$image.part"
    mv "$cache/$image.part" "$cache/$image"
  fi
  sha256sum -c --quiet <<<"$sum  $cache/$image" || die "$image: checksum mismatch"
  log "Image $image"
  qemu-img create -q -f qcow2 -b "$cache/$image" -F qcow2 "$1" 20G
}

# UEFI variables for Secure Boot with Microsoft's keys and the module
# certificate $2 as a MOK, at $1.
firmware_vars() { # vars cert.der
  openssl x509 -inform DER -in "$2" -out "$work/mok.pem"
  # The owner GUID mokutil gives the certificates it enrolls (shim's).
  virt-fw-vars --input /usr/share/OVMF/OVMF_VARS_4M.ms.fd --output "$1" \
    --add-mok 605dab50-e046-4300-abb6-3dd810dd8b23 "$work/mok.pem" >&2
}

# The cloud-init seed disc at $1: the packages, the keys and the specs, and
# user-data that installs scripts/vm-guest.sh with the unit that runs its
# check phase, and runs its install phase.
seed_disc() { # iso
  local seed=$work/seed p path unit
  mkdir -p "$seed/rpms"
  cp "$rpm" "$seed/rpms/"
  for p in kernel-core kernel-modules-core; do
    path="$(alma_minor "$kver")/BaseOS/x86_64/os/Packages/$p-$kver.x86_64.rpm"
    fetch_any "$seed/rpms/${path##*/}" "$REPO_URL/$path" "$VAULT_URL/$path"
  done
  cp "$cert" "$seed/kmod-cachefiles-mok.der"
  install -m 0755 "$specs" "$seed/vm.test"
  cat >"$seed/meta-data" <<'EOF'
instance-id: kmod-vm-test
local-hostname: kmod-vm-test
EOF
  unit="[Unit]
Description=kmod-cachefiles VM specs
After=auditd.service
[Service]
Type=oneshot
ExecStart=/usr/local/sbin/kmod-vm-guest check $kuname
[Install]
WantedBy=multi-user.target
"
  {
    echo '#cloud-config'
    # JSON is YAML, so cloud-init reads what jq writes
    jq -n --rawfile guest "$(dirname "$0")/vm-guest.sh" --arg unit "$unit" --arg kernel "$kuname" '{
      ssh_pwauth: false,
      write_files: [
        {path: "/usr/local/sbin/kmod-vm-guest", permissions: "0755", content: $guest},
        {path: "/etc/systemd/system/kmod-test.service", content: $unit}
      ],
      runcmd: [["/usr/local/sbin/kmod-vm-guest", "install", $kernel]]
    }'
  } >"$seed/user-data"
  genisoimage -quiet -output "$1" -volid cidata -joliet -rock "$seed"
}

# Boot the VM until it powers off, its serial console on stdout and in $1.
boot() { # console log
  local accel
  if [[ -w /dev/kvm ]]; then
    accel=(-accel kvm -cpu host)
  else
    log "No usable /dev/kvm: emulating (TCG), this is slow"
    accel=(-accel tcg -cpu max)
  fi
  log "Booting $kuname with Secure Boot"
  timeout "${VM_TIMEOUT:-40}m" qemu-system-x86_64 "${accel[@]}" \
    -machine q35,smm=on -m 2048 -smp 2 \
    -global driver=cfi.pflash01,property=secure,value=on \
    -drive if=pflash,format=raw,unit=0,readonly=on,file=/usr/share/OVMF/OVMF_CODE_4M.secboot.fd \
    -drive if=pflash,format=raw,unit=1,file="$work/vars.fd" \
    -drive if=virtio,format=qcow2,file="$work/disk.qcow2" \
    -drive media=cdrom,format=raw,readonly=on,file="$work/seed.iso" \
    -netdev user,id=net0 -device virtio-net-pci,netdev=net0 \
    -display none -serial stdio </dev/null | tee "$1" || true
}

# Die unless the console log $1 says the specs passed; warnings become
# annotations.
report() { # console log
  local lines
  lines=$(tr -d '\r' <"$1" | grep -o 'KMODTEST: .*' || true)
  printf '%s\n' "$lines" >&2
  if [[ -n ${GITHUB_ACTIONS:-} ]]; then
    sed -n 's/^KMODTEST: WARN: /::warning::/p' <<<"$lines"
  fi
  grep -qx 'KMODTEST: PASS' <<<"$lines" || die "VM test failed for $kuname"
  log "VM test passed for $kuname"
}

[[ $# -eq 3 ]] || die "usage: $0 <kmod RPM> <certificate> <vm.test>"
rpm=$(realpath "$1")
cert=$(realpath "$2")
specs=$(realpath "$3")
name=$(basename "$rpm")
[[ $name =~ ^kmod-cachefiles-(.+)\.x86_64-[^-]+-[^-]+\.x86_64\.rpm$ ]] || die "$name is not an x86_64 kmod-cachefiles package"
kver=${BASH_REMATCH[1]}
kuname=$kver.x86_64
[[ -f $cert ]] || die "$cert is missing"
[[ -x $specs ]] || die "$specs is not an executable"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

disk_image "$work/disk.qcow2"
firmware_vars "$work/vars.fd" "$cert"
seed_disc "$work/seed.iso"
boot "$work/console.log"
report "$work/console.log"
