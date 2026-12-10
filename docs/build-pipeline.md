# The build pipeline

[.github/workflows/build.yml](../.github/workflows/build.yml) turns new
AlmaLinux kernels into published packages. The jobs call the scripts in
[scripts/](../scripts/), which also run on their own in an `almalinux:9`
container (see [Testing](testing.md#running-it-locally)).

## When it runs

| Event | Builds | Signs with | Publishes |
|---|---|---|---|
| Schedule (`on.schedule` in build.yml) | Kernels in [config.env](../config.env) that have no release with every architecture yet | Key Manager, through the signer | New builds, and always the site |
| Push to `main` changing `patches/`, `rpm/`, `scripts/`, `dkms/`, `keys/`, `config.env`, `LICENSE` or the workflow | The same | Key Manager | New builds, and always the site |
| Manual (`gh workflow run build.yml -f kernels=... -f arches=...`) | The given kernels and architectures, or as scheduled | Key Manager | As for a push |
| Every pull request, without a path filter | The newest kernel of each AlmaLinux release, so each set of patches is built, x86_64, even if already released, and their VM tests and dkms specs, which the ruleset requires for merging (the `vm` job) | Throwaway keys made in the run | Nothing |

Runs that publish share one concurrency group, so two never publish at
once. A pull request's run is cancelled by a newer push to it.

In a public repository, GitHub disables schedules after 60 days without
activity
([GitHub Docs](https://docs.github.com/en/actions/managing-workflow-runs-and-deployments/managing-workflow-runs/disabling-and-enabling-a-workflow)).
The plan job re-enables the workflow through the API on every scheduled
run, which counts as activity.

## The jobs

```mermaid
flowchart LR
  plan["plan"] --> srpm["srpm<br/>per kernel"]
  srpm --> module["module, twice<br/>per kernel and arch"]
  module --> sign["sign<br/>the only module signing"]
  tools["tools<br/>kmod-sign, test keys"] --> sign
  sign --> rpm["rpm<br/>per kernel and arch"]
  srpm --> rpm
  tools --> rpm
  rpm --> vmtest["vmtest<br/>per kernel, x86_64"]
  tools --> vmtest
  rpm --> dkms["dkms<br/>per kernel, x86_64"]
  tools --> dkms
  vmtest --> publish["publish<br/>environment: publish"]
  rpm --> publish
  tools --> publish
  publish --> deploy["deploy<br/>GitHub Pages"]
```

| Job | Runs on | Does | Script |
|---|---|---|---|
| plan | `almalinux:9` | Lists the newest kernels per AlmaLinux release from the vault's source repositories, drops those already released for every architecture at their build number. Outputs the matrices. | [plan.sh](../scripts/plan.sh) |
| tools | Ubuntu | Builds `kmod-sign` for x86_64 and aarch64, and compiles the [VM specs](testing.md#the-vm-specs) and the [dkms specs](testing.md#the-dkms-specs). For pull requests and act, also makes throwaway keys. | |
| srpm | `almalinux:9` | Reconstructs AlmaLinux's module source, proves it, adds the patch, builds the source RPM. | [make-srpm.sh](../scripts/make-srpm.sh) |
| module | `almalinux:9` on `ubuntu-24.04` or `ubuntu-24.04-arm` | Builds the module, unsigned, without an OIDC token; two jobs per kernel and architecture. | [build-rpm.sh](../scripts/build-rpm.sh) (`MODULE_OUT`) |
| sign | Ubuntu, no container | Signs each module whose two builds are byte for byte the same through `kmod-sign module`, and no other. Builds nothing. | [sign-modules.sh](../scripts/sign-modules.sh), [ci-signing.sh](../scripts/ci-signing.sh) |
| rpm | `almalinux:9` on `ubuntu-24.04` or `ubuntu-24.04-arm` | Builds the module once more, without an OIDC token; `kmod-sign apply` puts the signed module in its place only if it is this build's module; checks vermagic and signature, installs the package next to the real kernel packages and checks which module modprobe resolves. | [build-rpm.sh](../scripts/build-rpm.sh) (`KMOD_SIGNED_MODULE`) |
| vmtest | Ubuntu with KVM | For each kernel whose x86_64 package this run built: boots the kernel with it in an AlmaLinux VM with Secure Boot on, and runs the VM specs there, the patch's among them. Records a pass marker. | [vm-test.sh](../scripts/vm-test.sh), [vm-guest.sh](../scripts/vm-guest.sh) |
| dkms | `almalinux:9` | For each kernel the VM test boots: builds `cachefiles-dkms` from the commit, installs it and the kernel, and runs the dkms specs. Publish does not wait for it. | [build-dkms.sh](../scripts/build-dkms.sh) |
| vm | Ubuntu | The one result of the VM test and the dkms specs, for the ruleset to require: passes if every kernel planned for the VM test passed both, or none was planned. | |
| publish | `almalinux:9`, environment `publish` | Drops kernels without a VM pass, signs packages, uploads releases, regenerates the repository and signs its repodata. | [publish.sh](../scripts/publish.sh) |
| deploy | Ubuntu | Deploys the site to GitHub Pages, if it changed. | |

Jobs pass their results as artifacts:

| Artifact | From | To |
|---|---|---|
| `tools` | tools | sign, rpm, vmtest, dkms, publish |
| `srpm-<kernel>` | srpm | module, rpm |
| `module-<kernel>-<arch>-<build>` | module | sign |
| `signed` | sign | rpm |
| `rpm-<kernel>-<arch>` | rpm | vmtest and dkms (x86_64), publish |
| `vmtest-<kernel>` | vmtest | publish |
| Pages artifact | publish | deploy |

## What happens when something fails

The workflow publishes what it can prove and holds back the rest:

- A failed source RPM only stops that kernel; the jobs for other kernels
  still run (`fail-fast: false`, `!cancelled()` conditions).
- A module whose two builds differ, or that only one build made, is not
  signed: the sign job fails, and that kernel and architecture is not
  packaged.
- A kernel this run VM-tested without a pass is held back. The publish job
  removes its packages with a warning and publishes the others.
- A kernel whose x86_64 package was released in an earlier run is not booted
  again: it passed then, so its other packages are published without it.
- If AlmaLinux's own module stops showing the bug the patch fixes, the VM
  test warns and the package is published all the same
  ([The VM specs](testing.md#the-vm-specs)).
- The site is rebuilt from all releases, so a failed run leaves the
  published repository as it was, and the next run that publishes makes it
  whole again: a scheduled run publishes even with nothing to build.

## Signing in the pipeline

No job holds a private key. The sign job asks the signer for the `module`
key's signature, the publish job for the `rpm` key's, each with its own
GitHub OIDC token. The signer signs a digest without seeing what it is, so
whatever runs in a job that can get a token can have anything signed with
that job's key. The sign job therefore builds nothing: only GitHub's runner,
the artifact actions and kmod-sign run in it, and it signs only modules that
two token-less jobs built the same. The signer only accepts the publish job's token for the
`rpm` key because that job runs in the `publish` environment, which only
`main` may use. See [Signing](signing.md#who-may-sign-with-which-key).

```mermaid
sequenceDiagram
  participant mod as two module jobs
  participant sign as sign job
  participant rpm as rpm job
  participant pub as publish job
  participant signer as signer
  mod->>sign: cachefiles.ko, built twice
  Note over sign: both builds the same, byte for byte
  sign->>signer: module key: cachefiles.ko digest
  signer-->>sign: signature
  Note over sign: PKCS7 appended to the module,<br/>checked against the keys/ certificate
  sign->>rpm: the signed module
  Note over rpm: built once more: the same module,<br/>so the signed one goes in the package
  pub->>signer: rpm key: each package header digest
  signer-->>pub: signature
  pub->>signer: rpm key: repomd.xml digest
  signer-->>pub: signature
  Note over pub: rpmsign and repomd.xml.asc,<br/>checked against keys/ public key
```

## The site

[publish.sh](../scripts/publish.sh) builds the whole site on every run:

1. Signs the packages this run built, never one taken from a release.
2. Uploads them to one GitHub release per build, `cachefiles-kmod-<nvr>`.
3. Downloads every package from every release, and stops unless each
   carries a valid signature by the `rpm` key; adds the `kmod-cachefiles`
   meta package for the full list of kernels, runs `createrepo_c`, and
   signs each `repomd.xml`. The meta package is built, signed and released
   as `kmod-cachefiles-<nvr>` only when its
   [release](patch-and-packages.md#versions-and-names) is new; otherwise it
   comes from that release, checked like the others. The
   [dkms package](patch-and-packages.md#the-dkms-package) is handled the
   same way, as `cachefiles-dkms-<version>-1` with its source RPM, and goes
   to each architecture's directory, the source RPM to `source/`.

```
kmod-cachefiles.repo           the dnf repository definition
RPM-GPG-KEY-kmod-cachefiles    OpenPGP public key (packages and repodata)
kmod-cachefiles-mok.der        module certificate, for mokutil
index.html                     install commands, and every package in a table with a filter
el9/
  x86_64/   aarch64/           packages, repodata/, repomd.xml.asc
  source/                      source RPMs
```

The `.repo` file turns on `gpgcheck` and `repo_gpgcheck`, so dnf checks both
the packages and the repodata against the key, and sets `metadata_expire`
(its value is in publish.sh) so the
[kernel hold](patch-and-packages.md#holding-back-kernels) ends soon after a
build is published.

Releases are the permanent store. The site can be thrown away and
redeployed at any time. No binary is committed to git: the releases hold
them, and Git LFS cannot be used with Pages sites anyway
([GitHub Docs](https://docs.github.com/en/repositories/working-with-files/managing-large-files/about-git-large-file-storage)).
