// Package el9 checks kmod-sign's signatures with AlmaLinux 9's own
// verifiers: rpm and rpmsign (running kmod-sign as gpg), gpg, modinfo,
// openssl, and the kernel's scripts/sign-file, which must make the same
// module signature with the same key. The specs are Ginkgo specs in
// el9_test.go, behind the build tag el9.
//
// It is a Go module of its own so that Ginkgo and Gomega, and Renovate's
// updates to them, stay out of signing/go.mod. There, version selection
// could raise a module the handlers also use, which changes the function
// zip (internal/bundle) and so makes a function release.
//
// The specs install packages with dnf and import a key into rpm's database,
// so they refuse to run anywhere but AlmaLinux 9, as root. The checks
// workflow compiles them in its go job and runs the binary in the el9 job,
// in an almalinux:9 container that has no Go:
//
//	CGO_ENABLED=0 go test -c -tags el9 -o el9.test .
//	KMOD_SIGN=/path/kmod-sign MODULE_RPM=/path/package.rpm ./el9.test -ginkgo.v
//
// MODULE_RPM is any RPM with cachefiles.ko or cachefiles.ko.xz: one of ours,
// or AlmaLinux's kernel-modules-core. A signature on its module is removed
// first.
package el9
