# Architecture

kmod-cachefiles rebuilds AlmaLinux 9's `cachefiles.ko` with one patch, for
every new AlmaLinux kernel, and publishes it as a signed dnf repository. It
runs unattended: GitHub Actions builds and tests, GitHub releases and Pages
store and serve, and a few Scaleway functions hold the signing keys. The only
regular human step is merging pull requests, most of them Renovate's
dependency updates; the few that cannot reach signing merge by themselves.

## The parts

```mermaid
flowchart LR
  subgraph alma["AlmaLinux"]
    vault["vault.almalinux.org<br/>kernel source RPMs"]
    almarepo["repo.almalinux.org<br/>kernel packages, cloud image"]
  end

  subgraph github["GitHub"]
    main["main branch<br/>(ruleset)"]
    build["build.yml"]
    release["function-release.yml"]
    runs["telemetry.yml"]
    releases[("Releases<br/>RPMs, function zips")]
    pages["Pages<br/>dnf repository"]
  end

  subgraph scaleway["Scaleway, fr-par"]
    signer["signer"]
    kms[("Key Manager<br/>rpm, module, function-release keys")]
    telemetry["telemetry"]
    redeployer["redeployer<br/>(private, cron)"]
  end

  sentry["Sentry"]
  machine["AlmaLinux 9 machine<br/>dnf + plugin"]

  vault & almarepo --> build
  main --> build & release
  build -- "digest + OIDC token" --> signer
  release -- "digest + OIDC token" --> signer
  signer --> kms
  build --> releases
  release --> releases
  releases --> pages --> machine
  releases -- "signed function zips" --> redeployer
  redeployer -- deploys --> signer & telemetry
  runs -. "traces" .-> telemetry
  telemetry -.-> sentry
  signer & redeployer -.-> sentry
```

| Part | Where | What it does | Details |
|---|---|---|---|
| The patch and the packaging | [patches/](../patches/), [rpm/](../rpm/), [dkms/](../dkms/) | The kernel patch and its backports, the spec of the per-kernel module package, the meta package and its dnf plugin, and the dkms package, which builds the module on the machine from AlmaLinux's source. | [Patch and packages](patch-and-packages.md) |
| Build workflow | [build.yml](../.github/workflows/build.yml), [scripts/](../scripts/) | On its schedule (`on.schedule` in build.yml): finds new kernels, rebuilds AlmaLinux's module source, builds, signs, tests in a Secure Boot VM, publishes. | [Build pipeline](build-pipeline.md) |
| Checks workflow | [checks.yml](../.github/workflows/checks.yml) | Tests and lint on every pull request; the ruleset requires them. | [Testing](testing.md) |
| GitHub releases | `cachefiles-kmod-*`, `kmod-cachefiles-*`, `cachefiles-dkms-*`, `function-v*` | The permanent store: one release per kernel build, per version of the meta and dkms packages, and per version of the functions. | |
| GitHub Pages | `https://kimsondrup.github.io/almalinux-patch/` | The dnf repository, regenerated from the releases on every run. | [Build pipeline](build-pipeline.md#the-site) |
| Key Manager | Scaleway project `almalinux-patch-signing` | RSA keys that cannot be exported: `rpm`, `module`, `function-release`. | [Signing](signing.md) |
| signer | Scaleway function, public | Signs one SHA-256 digest with the one key a job may use, after checking the job's GitHub OIDC token. | [Signing](signing.md) |
| kmod-sign | [signing/cmd/kmod-sign](../signing/cmd/kmod-sign/) | Runs in the jobs. Turns the signer's raw signatures into OpenPGP, PKCS#7 and release signatures. | [Signing](signing.md#kmod-sign) |
| redeployer | Scaleway function, private | Deploys new signed releases of the functions, rebuilds them, and reports when Scaleway offers a newer Go runtime, each on a schedule of its own. | [Function releases](function-releases.md) |
| telemetry | Scaleway function, public | Forwards OTLP traces and logs from this owner's jobs to Sentry. | [Telemetry](telemetry.md) |
| signing-admin | [signing/cmd/signing-admin](../signing/cmd/signing-admin/) | Runs on the maintainer's machine. Creates and corrects everything on Scaleway. | [Operations](operations.md) |

## The loops

Everything that happens regularly is one of these loops. None needs a
person.

**The kernel loop** keeps the repository in step with AlmaLinux:

```mermaid
flowchart LR
  new["AlmaLinux publishes<br/>a kernel"] --> plan["build.yml finds it<br/>(at its next scheduled run)"]
  plan --> make["rebuild AlmaLinux's<br/>module source, patch"]
  make --> rpm["build per architecture twice,<br/>sign the module if the same"]
  rpm --> vm["boot it with<br/>Secure Boot"]
  vm --> pub["sign the packages,<br/>release, regenerate Pages"]
  pub --> dnf["dnf on users' machines<br/>installs kernel + module"]
```

**The function loop** keeps the Scaleway functions current:

```mermaid
flowchart LR
  pr["Renovate or a person<br/>changes signing/"] --> merge["merged to main"]
  merge --> rel["function-release.yml builds the zip,<br/>signs its manifest"]
  rel --> gh["GitHub release<br/>function-vX.Y.Z"]
  gh --> redeploy["redeployer checks the signature,<br/>deploys (at its next update run)"]
  sched["the refresh<br/>schedule"] --> rebuild["redeployer rebuilds the functions<br/>on the newest Go runtime patch"]
```

## Where the state lives

Nothing has to be backed up except what Scaleway and GitHub already keep.

| What | Source of truth | Can be regenerated |
|---|---|---|
| Patch, specs, scripts, function code | git, `main` | |
| Public keys (`keys/`) | git, once exported from Key Manager | yes: `signing-admin export-keys` |
| Private keys | Key Manager, not exportable | no: losing them means new keys and re-enrolling the certificate on every machine |
| Built packages | GitHub releases `cachefiles-kmod-*` | yes, by building again (`PKGREL` stays the same) |
| The dnf repository | GitHub Pages | yes: every run rebuilds it from the releases |
| Function code that runs | GitHub releases `function-v*` | yes |
| Function settings, IAM, crons | Scaleway | yes: `signing-admin setup` corrects any drift |
| Function API keys | function secrets only | yes: `signing-admin setup --rotate-api-keys` |
| Sentry settings | function secrets only | yes: `signing-admin telemetry` |

## Design rules

These decisions shape the rest; the other documents refer back to them.

- **No signing key and no deploy credential in GitHub.** A leaked GitHub
  token, a fork or a malicious pull request cannot sign. Whoever can deploy
  the signer can make it sign anything, so deploy credentials stay on
  Scaleway and the maintainer's machine. See [Security](security.md).
- **Fail fast.** The signer and the telemetry function check the cheapest
  and safest things first, and nothing in a request is read before the token
  is verified. A token cannot make them fetch any URL.
- **Everything published is regenerable.** Releases are the store, the
  meta package's included; Pages and repodata are rebuilt from them each
  time.
- **Prove, then publish.** A kernel's packages go out only after its module
  source is proven to be AlmaLinux's, its signatures are checked with
  AlmaLinux's own tools, and it has booted with Secure Boot on.
- **Maintained libraries over own code.** Token checks use go-oidc,
  signatures go-crypto and pkcs7, telemetry OpenTelemetry; Renovate keeps
  them current.

## Repository layout

```
.agents/skills/      skills for coding agents, one directory each
.claude/skills/      a symlink to each of them, for Claude Code
.github/
  workflows/         build, checks, function release, telemetry
  rulesets/          the main branch ruleset
  renovate.json5
config.env           which AlmaLinux releases, kernels and architectures; service URLs
dkms/                dkms.conf and build.sh of the cachefiles-dkms package
docs/                this documentation
keys/                public keys, written by signing-admin export-keys and committed
patches/             the kernel patch(es), applied in name order;
  el9_7/             their backport for AlmaLinux 9.7
rpm/                 cachefiles-kmod.spec, kmod-cachefiles.spec, the dnf plugin, cachefiles-dkms.spec
scripts/             the build's steps, their shared helpers, local runs, GitHub settings
signing/             Go module: functions, kmod-sign, signing-admin
signing/test/el9/    Go module of its own: kmod-sign checked by AlmaLinux 9's tools
test/hygiene/        Go module of its own: checks of the repository itself
test/vm/             Go module of its own: the module and the patch checked in a Secure Boot VM
test/dkms/           Go module of its own: the cachefiles-dkms package checked in an AlmaLinux 9 container
AGENTS.md            how to work here, for coding agents; CLAUDE.md imports it
```
