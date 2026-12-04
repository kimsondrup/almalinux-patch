// Package vm checks a built module where users run it: in an AlmaLinux 9
// VM with Secure Boot on, booted from the kernel the package is for. The
// specs are Ginkgo specs in vm_test.go, behind the build tag vm.
//
// They check that the kernel trusts the module certificate enrolled as a
// MOK, refuses the module without its signature, and loads ours; and that
// the patch works: a task confined as container_t reads a file on an NFS
// mount with fscache back from the cache, where AlmaLinux's own module
// has every cache read denied.
//
// It is a Go module of its own so that Ginkgo and Gomega stay out of the
// other modules. Renovate does not merge its updates by itself: build.yml
// runs the specs, and their result decides what is published.
//
// The specs load and unload kernel modules, start services and change
// SELinux booleans, so they refuse to run anywhere but in that VM.
// scripts/vm-test.sh boots it; scripts/vm-guest.sh runs the binary there,
// from the seed disc, with no Go:
//
//	CGO_ENABLED=0 GOARCH=amd64 go test -c -tags vm -o vm.test .
//	scripts/vm-test.sh <kmod RPM> <certificate> vm.test
package vm
