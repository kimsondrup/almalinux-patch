// Package dkms checks the cachefiles-dkms package where users install it: on
// AlmaLinux 9, with dkms from EPEL, building the module for an AlmaLinux
// kernel installed after the package, as dkms does for every new kernel.
// The specs are Ginkgo specs in dkms_test.go, behind the build tag dkms.
//
// They check that the module is built from AlmaLinux's own source: the
// kernel's source RPM is checked against AlmaLinux's keys alone, and its
// fs/cachefiles builds to the srcversion of the kernel's own module; and
// that, patched, it has the srcversion of the binary package's module for
// the same kernel, so both come from the same source. They check the
// refusals (a source that is not AlmaLinux's module's, a source RPM that
// AlmaLinux did not sign, another of AlmaLinux's served as the kernel's, the
// binary package installed beside it), the download from the vault when the
// machine has no baseos-source, the upgrade to a newer package, and the
// removal, which gives the kernel its own module back; and that the
// package's source RPM builds it again, with changes of one's own, as a
// package that installs over it.
//
// It is a Go module of its own so that Ginkgo and Gomega stay out of the
// other modules.
//
// The specs install packages and kernels and download each kernel's source
// RPM several times. They refuse to run but as root on AlmaLinux 9, with
// the kernel not installed yet: in a fresh almalinux:9 container, which
// build.yml's dkms job gives them:
//
//	CGO_ENABLED=0 GOARCH=amd64 go test -c -tags dkms -o dkms.test .
//	DKMS_RPM=cachefiles-dkms-<v>-1.noarch.rpm DKMS_SRPM=cachefiles-dkms-<v>-1.src.rpm \
//	  DKMS_RPM_NEXT=cachefiles-dkms-<v+1>-1.noarch.rpm \
//	  KMOD_KERNEL=<kernel, as uname -r says it> KMOD_RPM=kmod-cachefiles-<kernel>-<build>.rpm \
//	  ./dkms.test -ginkgo.v
package dkms
