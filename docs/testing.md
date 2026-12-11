# Testing

Every step that could put a wrong bit in front of users is checked before
the next step runs. Some checks are tests in the usual sense; most are built
into the scripts, so they run on every real build too.

## What checks what, and what it gates

```mermaid
flowchart LR
  subgraph pr["every pull request and push: checks.yml"]
    go["go: gofmt, go mod tidy,<br/>vet, go test"]
    el9["el9: kmod-sign against<br/>AlmaLinux 9's own tools"]
    lint["lint: shellcheck,<br/>actionlint, hygiene"]
    vuln["govulncheck<br/>(also daily)"]
  end
  subgraph build["every build: build.yml"]
    srpm["make-srpm.sh:<br/>source signature, srcversion,<br/>patch scope"]
    rpm["build-rpm.sh:<br/>vermagic, signature,<br/>modprobe resolution"]
    vm["vm-test.sh:<br/>Secure Boot boot"]
    dkms["dkms specs:<br/>the module built on the machine"]
  end
  go & el9 & lint --> merge["merge to main<br/>(required by the ruleset)"]
  go --> rel["function release"]
  srpm --> rpm --> vm --> publish["publish"]
  rpm --> dkms
```

## The checks workflow

[checks.yml](../.github/workflows/checks.yml) runs on every pull request and
push, without path filters, so the ruleset can require it.

| Job | Runs | Required for merging |
|---|---|---|
| `go` | `gofmt`, `go mod tidy -diff`, `go vet`, `go test` in `signing/`; builds kmod-sign and compiles the [el9 specs](#the-el9-specs) into a test binary; vets the [VM specs](#the-vm-specs) and the [dkms specs](#the-dkms-specs) | yes |
| `el9` | That binary in `almalinux:9`, which has no Go | yes |
| `lint` | shellcheck on `scripts/` and `dkms/`, actionlint on the workflows, and the [hygiene checks](#the-hygiene-checks) | yes |
| `govulncheck` | known vulnerabilities in the signing module's dependencies (`signing/` only); daily as well, so a new one fails the scheduled run | no |

### Go tests

`go test ./...` in [signing/](../signing/):

| Package | Proves |
|---|---|
| `signer` | Every refusal happens before the body is read or Key Manager is touched; each job gets exactly its key; bad bodies; only our own jobs' requests are traced and exported; a 401 logs the signer's outcome and counts as the cold start; the verify span lasts as long as the token check; the job has the answer before the telemetry is sent. |
| `otlpproxy` | Strangers and invalid tokens never reach Sentry or the export; only the content type and encoding, Sentry's header and the user agent go upstream; Sentry's answer is filtered; configuration errors never repeat secrets. |
| `internal/ghtoken` | Forged keys, wrong issuer, audience, expiry and algorithm are refused; no claim or header in a token makes it fetch any URL; between replacements of the key set, forged tokens make it fetch at most once a minute; a key stops verifying once its key set is `keyAge` old, also when the key set cannot be fetched then; a request still on a replaced key set cannot use up the new one's first fetch; the front door answers 401 to a request without a bearer token of at most 16 KiB or with one that does not verify, without reading its body or calling the function behind it; the job's ID is read whether it is a string or a number. |
| `internal/policy` | The claim rules and the key table. |
| `internal/modsign`, `internal/pgp` | Module signatures (PKCS#7 layout, parameters, no signed attributes) and their verification, the certificate, OpenPGP keys and signatures. |
| `cmd/kmod-sign` | `apply` puts a signed module in place only if it is the module built here, signed with the module certificate; a module signed by another key or for another build is left alone. |
| `internal/release`, `internal/ghrelease` | Manifest signatures, tampering, size limits, version order; release downloads and asset names. |
| `redeployer` | Update, skip, rollback, catch-up, refresh and manual deploy decisions; the Go runtime check (versions compared as versions, beta runtimes ignored); check-ins and traces of a run. |
| `internal/bundle` | The function zip is reproducible and holds only what the handlers need; the `go` directive maps to a supported Scaleway runtime. |
| `internal/telemetry` | The telemetry resource names the function, its release and the Go it was built with; the semconv imports are the SDK's version. |
| `internal/jsonreply` | An answer reaches the client while the handler is still busy. |
| `internal/cronmon`, `internal/sentrydsn` | Check-in bodies; the DSN conversion; errors never repeat the key. |

The change that makes a new test fail, shown by breaking the code on
purpose, goes in the commit message that adds the test
([write-or-review-a-test](../.agents/skills/write-or-review-a-test/SKILL.md)).

### The el9 specs

[signing/test/el9](../signing/test/el9/el9_test.go) is a
[Ginkgo](https://onsi.github.io/ginkgo/) suite that takes kmod-sign's output,
made with throwaway keys, to AlmaLinux 9's own tools:

- `rpmsign`, running kmod-sign as gpg, signs a package that `rpm -K`
  accepts, with our key ID, and fails for any other key name
- gpg accepts a detached signature, and rejects it for a changed file
- the module signature names our signer and sha256, and the module itself
  is unchanged; kmod-sign refuses a module that is already signed
- `openssl cms -verify` accepts the module's PKCS#7
- the kernel's `sign-file`, with the same key, makes the same `sig_key` and
  signature bytes, and its PKCS#7 differs from ours only by the certificate
  ours carries

It is a Go module of its own, so Ginkgo and its updates stay out of
`signing/go.mod` and so out of the function zip. Its specs install packages
and import a key into rpm's database, so they refuse to run anywhere but
AlmaLinux 9, as root; they are behind the build tag `el9`, and a plain
`go test` there finds nothing.

### The hygiene checks

[test/hygiene](../test/hygiene/agents.go) checks the repository rather than
code in it: that each agent finds the instructions and skills where it looks
for them. Its checks say why each rule exists; in short:

- each skill is a directory `.agents/skills/<name>/`, which GitHub Copilot
  reads ([GitHub Docs](https://docs.github.com/en/copilot/concepts/agents/about-agent-skills)),
  and Claude Code, which reads only `.claude/skills/`
  ([its documentation](https://code.claude.com/docs/en/skills)), finds it
  through `.claude/skills/<name>`: a relative symlink to
  `../../.agents/skills/<name>`. Both are as documented (read 2026-12-04),
  not measured here. A copied directory, a link flattened into a
  text file by a checkout without symlinks, an absolute or wrong target, a
  link left behind by a rename, and a link that git has staged as a file all
  fail.
- each `SKILL.md` starts with front matter that the
  [Agent Skills specification](https://agentskills.io/specification)
  allows, with a `name` equal to its directory and a `description`.
- `CLAUDE.md` imports `AGENTS.md` with a line `@AGENTS.md`, so every agent
  reads the same instructions.

It is a Go module of its own, with plain `go test`, so what it needs stays
out of `signing/go.mod`. `TestRepository` runs the checks on this
repository; the other tests run them on a repository made under a temporary
directory and broken in one way each. The `lint` job runs it with the
commands in [AGENTS.md](../AGENTS.md#checks).

## Checks inside the build

| Script | Checks |
|---|---|
| [make-srpm.sh](../scripts/make-srpm.sh) | The kernel source RPM's AlmaLinux signature, and that it is the kernel's. The reconstructed `fs/cachefiles` compiles to AlmaLinux's `srcversion`. Our patches only change `fs/cachefiles` and apply without fuzz. |
| [build-rpm.sh](../scripts/build-rpm.sh) | The module's vermagic matches the kernel. Its signature is by the certificate in `keys/` (`sig_key` is its serial, the signer its issuer). Installed next to the real `kernel-core` and `kernel-modules-core`, `modprobe` resolves `cachefiles` to ours, and to AlmaLinux's again without our package. |
| [publish.sh](../scripts/publish.sh) | Every signature kmod-sign makes is verified against `keys/` before use. Every package in the releases carries a valid signature by our key before the site is built from it. |

## The Secure Boot VM test

[vm-test.sh](../scripts/vm-test.sh) boots each kernel whose x86_64 package
the run built, with that package, the way a user would get it, and runs the
[VM specs](#the-vm-specs) there. It runs on GitHub's Ubuntu runners with
KVM, and the publish job holds back every kernel it tested without a pass. A
kernel whose x86_64 package is already released is not booted again: it
passed when it was released.

Every pull request, Renovate's included, builds the module of the newest
kernel of each AlmaLinux release and boots it here, and the ruleset requires
the result (`build.yml`'s `vm` job, which holds the
[dkms specs'](#the-dkms-specs) as well) for merging.

```mermaid
sequenceDiagram
  participant host as Runner
  participant vm as AlmaLinux 9 VM
  host->>host: cloud image (cached by checksum),<br/>kernel-core + kernel-modules-core
  host->>host: OVMF variables with Microsoft's keys<br/>and our certificate in the MOK list
  host->>host: seed disc: packages, keys, the VM specs
  host->>vm: boot, Secure Boot on (q35, SMM)
  vm->>vm: vm-guest.sh install: the kernel packages,<br/>their signatures checked, then ours
  vm->>vm: dnf install nfs-utils, cachefilesd,<br/>container-selinux
  vm->>vm: make the new kernel the default, reboot
  vm->>vm: vm-guest.sh check: the VM specs
  vm-->>host: serial console: KMODTEST: PASS
```

[vm-guest.sh](../scripts/vm-guest.sh) only installs and sequences, inside
the VM; the checks are the specs. Pull requests run it with the throwaway
certificate. Without `/dev/kvm` it emulates the VM (TCG), which takes much
longer.

### The VM specs

[test/vm](../test/vm/vm_test.go) is a Ginkgo suite, with Gomega's matchers,
in a module of its own. The tools job compiles it, and it runs in the VM,
which has no Go. It checks that:

- the kernel the package is for is running, with Secure Boot on and the
  kernel locked down
- the kernel loaded our certificate from the MOK list: that very
  certificate, named by its subject key ID
- a copy of our module without its signature is refused
- modprobe loads ours from `extra/`, and the kernel is not tainted as having
  loaded an unsigned module
- the patch is needed, and works. A task confined as `container_t` (`dd`
  under `runcon`) reads a file on an NFS mount of the VM itself, with
  `fsc` and cachefilesd, twice, with the page cache dropped in between. With
  AlmaLinux's module, the second read's reads from the cache fail, each with
  an SELinux denial, and the file comes from the server again. With ours it
  comes from the cache, with no denial.

If AlmaLinux's module ever reads from the cache with no denial, that spec
warns, which shows as an annotation on the run, and the package is still
published: holding it back would also
[hold the kernel back](patch-and-packages.md#holding-back-kernels) for
users. With AlmaLinux's module of 5.14.0-741.29.1.el9_9, every read from the
cache in the second read failed, with as many denials (measured 2026-12-04).

The specs change the system, so they run only in that VM. The checks
workflow vets them; only `vm-test.sh` runs them.

## The dkms specs

[test/dkms](../test/dkms/dkms_test.go) is a Ginkgo suite in a module of its
own, like the VM specs. build.yml's `dkms` job runs it in an `almalinux:9`
container for each kernel the VM test boots, with `cachefiles-dkms` built
from the commit at two versions and the run's x86_64 binary package of that
kernel. The specs install the package as a user would, then the kernel, and
check that:

- the package brings what `build.sh` needs: the job removes the tools it
  built the package with before the specs run
- dkms builds the module when the kernel is installed, from AlmaLinux's
  source RPM with its signature checked, taken from `baseos-source` when
  dnf says it carries the kernel and else from the vault, and after the
  `srcversion` comparison; modprobe then resolves `cachefiles` to it, and
  `build.sh` keeps the source, root's and writable by root alone, where the
  package's removal takes it
- the module has the binary package's `srcversion`, which AlmaLinux's own
  does not have: the same source, patched
- dkms signed it with its own key, `/var/lib/dkms/mok.pub`
- a rebuild takes the source kept, with dnf reaching no repository, and the
  sources kept for a kernel no longer installed or in another format go, and
  a link in the cache goes, not what it points to
- `build.sh` applies the package's patches alone, not those dkms adds to its
  build directory from `/etc/dkms/cachefiles/patches`, and says so
- dkms builds nothing for a kernel of another flavour (`+debug`)
- a build that fails for another reason than the comparison (AlmaLinux's
  module unreadable) leaves the source kept
- `build.sh` builds nothing when AlmaLinux's module is not the source's, and
  then keeps no source; and nothing for a kernel with the binary package
  installed
- the package does not install beside `kmod-cachefiles`
- the package's source RPM builds the same package again, with a change in
  its tarball and a patch named in its spec, which installs over the
  package with its `Release` raised, as the README shows
- the signature check takes AlmaLinux's signature alone: EPEL's, which the
  machine trusts, is refused, and so is an unsigned package; and `build.sh`
  refuses an unsigned source RPM of the kernel's name served as
  `baseos-source`, and another of AlmaLinux's signed source RPMs that
  `baseos-source`'s metadata names the kernel's; the name check refuses the
  kernel's binary package too; and the signature check reads rpm's answer in
  German, with rpm's translations installed
- a refusal is the last line `build.sh` printed: a build that went on would
  print more
- with the kernels excluded in `dnf.conf`, the source comes from
  `baseos-source` when it carries the kernel, and from the vault otherwise;
  and from the vault without `baseos-source`
- an upgrade of the package, with dnf reaching no repository, builds the
  module again from the source kept; and removing the package gives the
  kernel AlmaLinux's module back and leaves no source behind

The `vm` job requires the specs' pass for merging; publish does not wait
for them. A failure says that users of `cachefiles-dkms` get AlmaLinux's
module for that kernel, which needs a fix. No spec shows:

- that `git apply` ignores a repository above the tree: no AlmaLinux patch
  of these kernels changes `fs/cachefiles`;
- that `build.sh` makes the kept source root's: AlmaLinux's tarball records
  root as its owner already, and the specs check that it is root's;
- `NO_WEAK_MODULES`, which matters with two kernels installed, and the
  specs install one;
- that the module loads, or that the initramfs is rebuilt: the container
  runs the host's kernel, and dracut cannot write its `/boot`. The VM test
  loads the binary package's module.

## Running it locally

### The whole workflow, with act

With [act](https://github.com/nektos/act) and Docker or Podman (point
`DOCKER_HOST` at Podman's socket), [scripts/act.sh](../scripts/act.sh) runs
`build.yml`. Both arguments are optional; by default it builds the kernels
config.env asks for, for x86_64:

```sh
scripts/act.sh 5.14.0-741.29.1.el9_9 x86_64
```

Under act everything is signed with throwaway keys, the VM test is skipped,
and the publish job builds the repository from the packages it has just
built and leaves releases and Pages alone. The site is saved as the `site`
artifact under `/tmp/act-artifacts`. The script runs a copy of the workflow
with other artifact actions; its header comment says why.

### One script at a time

The build scripts run in an `almalinux:9` container:

```sh
podman run --rm -it -v "$PWD:/src:Z" -w /src almalinux:9 bash
dnf -y install rpm-build cpio git-core gcc make elfutils-libelf-devel kmod patch xz openssl
PKGREL=1 scripts/make-srpm.sh 5.14.0-741.29.1.el9_9 out
scripts/build-rpm.sh out/cachefiles-kmod-*.src.rpm out
```

To sign with throwaway keys, build kmod-sign and make keys:

```sh
(cd signing && CGO_ENABLED=0 go build ./cmd/kmod-sign)
signing/kmod-sign init-local keys-test private-test
KMOD_SIGN=$PWD/signing/kmod-sign KMOD_SIGN_KEYS=keys-test KMOD_SIGN_LOCAL_KEYS=private-test \
  scripts/build-rpm.sh out/cachefiles-kmod-*.src.rpm out
```

`vm-test.sh` runs in an `ubuntu:24.04` container as well, given the package,
the module certificate and the VM specs compiled for x86_64. Its header lists
the variables that set where the cloud image and the VM's disk go, and how
long to wait for an emulated VM:

```sh
(cd test/vm && CGO_ENABLED=0 GOARCH=amd64 go test -c -tags vm -o ../../vm.test .)
podman run --rm -v "$PWD:/src:Z" -w /src ubuntu:24.04 bash -c '
  apt-get update -q &&
  apt-get install -y -q qemu-system-x86 qemu-utils ovmf python3-virt-firmware genisoimage openssl jq curl &&
  scripts/vm-test.sh out/kmod-cachefiles-*.x86_64.rpm keys-test/kmod-cachefiles-mok.der vm.test'
```

The dkms specs need a kernel that is not installed yet, the binary package
for it, and the dkms package at two versions, built in the container with
tools the package must bring itself, so they go again before the specs run:

```sh
(cd test/dkms && CGO_ENABLED=0 GOARCH=amd64 go test -c -tags dkms -o ../../out/dkms.test .)
podman run --rm -v "$PWD:/src:ro,Z" -v "$PWD/out:/out:Z" almalinux:9 bash -c '
  dnf -y -q install epel-release && dnf -y -q install rpm-build git-core &&
  cp -r /src /tmp/src && cd /tmp/src &&
  rpm=$(scripts/build-dkms.sh /tmp/pkg) && next=$(DKMS_VERSION=999 scripts/build-dkms.sh /tmp/pkg) &&
  dnf -y -q remove git-core rpm-build dnf-plugins-core python3-dnf-plugins-core &&
  DKMS_RPM=$rpm DKMS_SRPM=${rpm%.noarch.rpm}.src.rpm DKMS_RPM_NEXT=$next KMOD_KERNEL=5.14.0-741.33.1.el9_9.x86_64 \
    KMOD_RPM="$(echo /out/kmod-cachefiles-5.14.0-741.33.1.el9_9.x86_64-*.rpm)" /out/dkms.test -ginkgo.v'
```

### The Go module

```sh
(cd signing && go test ./...)
```

The el9 specs take kmod-sign and any RPM with `cachefiles.ko` or
`cachefiles.ko.xz`. As the `el9` job does it, compiled outside and run in a
container with AlmaLinux's own `kernel-modules-core`:

```sh
(cd signing && CGO_ENABLED=0 go build -o ../out/kmod-sign ./cmd/kmod-sign)
(cd signing/test/el9 && CGO_ENABLED=0 go test -c -tags el9 -o ../../../out/el9.test .)
podman run --rm -v "$PWD/out:/out:Z" almalinux:9 bash -c '
  dnf -y -q install dnf-plugins-core && (cd /tmp && dnf -q download kernel-modules-core) &&
  KMOD_SIGN=/out/kmod-sign MODULE_RPM="$(echo /tmp/kernel-modules-core-*.rpm)" /out/el9.test -ginkgo.v'
```

To run part of it, add `-ginkgo.focus` with a spec's or a container's
words, such as `'sign-file'`. The OpenPGP specs use what earlier ones made
(the imported key, a signature), so focus on that container whole:
`-ginkgo.focus 'OpenPGP'`. The specs change the container, so use a new one
for each run.
