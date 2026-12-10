# The el9 specs

Part of [`write-or-review-a-test`](SKILL.md): read its core questions first.
This file is what is particular to a Ginkgo spec in `signing/test/el9/`,
which takes kmod-sign's signatures to AlmaLinux 9's own tools.
[`doc.go`](../../../signing/test/el9/doc.go) says how it runs.

## The mutation

The specs run on AlmaLinux 9 as root, so the mutation runs in a container:

```sh
$EDITOR signing/internal/modsign/modsign.go     # break the one behaviour
# build kmod-sign and el9.test into out/ and run them in almalinux:9, as
# docs/testing.md#running-it-locally shows; must fail, naming your reason
$EDITOR signing/internal/modsign/modsign.go     # put it back, by an inverse edit
```

The commit message records which mutation, and what each spec failed for.

## Blocking: it passes while the behaviour is broken

- **An expectation taken from kmod-sign.** The specs are evidence because
  `rpm`, `gpg`, `openssl`, `modinfo` and the kernel's `sign-file` judge the
  output. A spec that checks kmod-sign's output against something kmod-sign
  or its Go packages computed agrees with any bug in them.
- **A refusal asserted by its exit status.** `fails` returns the output, and
  the spec asserts the words that name the cause (`BAD signature`, `asked
  for key`): a tool that is missing or crashes also exits non-zero.
- **A partial comparison.** Hold the whole difference, as the PKCS#7 spec
  holds `sign-file`'s to the certificate alone.

## Major: it can fail, or pass, for a reason that is not the behaviour

- **State shared between specs without saying so.** The specs are one
  `Ordered` container. What every spec needs is made in a `BeforeAll`; in the
  OpenPGP container, later specs also use what earlier ones made (the key
  rpm imported, the signature gpg checked), so `-ginkgo.focus` must take that
  whole container. A new spec that leans on another spec says so in its name
  or a comment.
- **A tagged file outside this package.** `el9.test` is compiled from this
  one package, so an `el9` file elsewhere compiles under `go vet -tags el9`
  and runs nowhere.
- **The global `Expect` inside an `Eventually` callback.** It fails the spec
  on the first poll instead of retrying; assert with the `g Gomega` passed in.

## The Ginkgo and Gomega mechanics worth knowing

- A container's body runs at tree construction, before any `BeforeAll`.
  Declare in the container; assign in `BeforeAll`, `BeforeEach` or the `It`.
- `GinkgoHelper()` first in every helper that asserts, so a failure names the
  spec's line and not the helper's.
- The API is the one `go.mod` pins. Run `go doc github.com/onsi/ginkgo/v2 <Name>`
  (or `github.com/onsi/gomega`) in `signing/test/el9` before using something
  newer documentation names.
- `By` for each step, so a failure says which step it was in.

## The reader at failure time, in Gomega

- Pass both values to a matcher. `Expect(strings.Contains(a, b)).To(BeTrue())`
  prints `false` and nothing else; `ContainSubstring` prints both.
- Annotate an assertion whose error does not already say what was read.

## The VM specs

[`test/vm`](../../../test/vm/doc.go) runs in the Secure Boot VM, as root, and
changes it: it loads modules, starts services and mounts file systems.
`vm_test.go` holds the specs, each reading as what it checks; the work is in
`system_test.go` and `cache_test.go`.

- **Every spec leaves the VM as it found it**, with `DeferCleanup`: Ginkgo
  runs the top-level containers in random order. Give a cleanup no context:
  Ginkgo passes it a new one, and the spec's is cancelled by then.
- **The patch specs prove themselves on every run.** The same reads run with
  AlmaLinux's module, which must show the bug, then with ours. A change to
  how they measure is proven by running the "works" spec with `theirs` in
  place of `ours`: it must fail on the denials.
- **The expectations come from the kernel**: fscache's counters, NFS's
  `mountstats` and auditd's log, never from our code.

## The dkms specs

[`test/dkms`](../../../test/dkms/doc.go) runs as root in a fresh
`almalinux:9` container and changes it: it installs the package, a kernel
and dkms, and downloads the kernel's source RPM.

- **The specs are `Ordered`**, each from the state the one before left,
  which the `Describe`'s comment says; a spec that needs another state for
  its own sake sets it, and puts back what it changed with `replaceFile`.
- **A refusal is asserted by the message `build.sh` dies with**, read from
  the log dkms names, never by a failing `dkms build` alone: dkms fails the
  same way whatever stopped the build. It must be the last line `build.sh`
  printed (`expectRefusal`): a build that went on past it can fail on a
  command's error, which prints no `ERROR:` line of ours. A stand-in for
  AlmaLinux's source RPM keeps its spec's name, `kernel.spec`, so a build
  that goes on reads it.
- **The expectations come from AlmaLinux, dnf and the binary package**: the
  kernel's own module's `srcversion`, that of the run's binary package's
  module, what `baseos-source` carries, and dkms's certificate, never from
  `build.sh`.
- **The mutation runs on a copy of the checkout**, history included, which
  the specs build the package from, mounted into the container as
  [`docs/testing.md`](../../../docs/testing.md#running-it-locally) shows.
