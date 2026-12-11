# kmod-cachefiles documentation

kmod-cachefiles rebuilds AlmaLinux 9's own `cachefiles.ko` with one patch,
for every new AlmaLinux kernel, tests it in a VM with Secure Boot, and
publishes it as a signed dnf repository on GitHub Pages. The signing keys are
in Scaleway Key Manager, behind a function that signs only for this
repository's workflows on `main`.

To install the packages, see the [README](../README.md).

```mermaid
flowchart LR
  alma["AlmaLinux<br/>kernel sources"] --> build["GitHub Actions<br/>build, test"]
  build <-->|signatures| signing["Scaleway<br/>signer + Key Manager"]
  build --> repo["GitHub releases<br/>and Pages"]
  repo --> users["dnf on<br/>AlmaLinux 9"]
```

## Documents

| Document | Read it to learn |
|---|---|
| [Architecture](architecture.md) | The parts, how they connect, where state lives, and the rules behind the design |
| [The patch and the packages](patch-and-packages.md) | What the patch fixes, how AlmaLinux's module source is reconstructed and checked, how the packages take precedence, and why the dnf plugin holds back kernels |
| [Build pipeline](build-pipeline.md) | What `build.yml` does on each event, job by job, and how the site is made |
| [Signing](signing.md) | The keys, who may sign with which, how the signer checks a request, and how kmod-sign builds each signature format |
| [Function releases](function-releases.md) | The Scaleway functions, how they are released, and how the redeployer deploys and rolls back |
| [Telemetry](telemetry.md) | What goes to Sentry from where, the telemetry function's checks, Crons, turning it on |
| [Security model](security.md) | Who can get a signature, what each foothold gives an attacker, and the accepted risks |
| [Testing](testing.md) | Every check and what it gates, the Secure Boot VM test, running things locally |
| [Operations](operations.md) | Setting it up, changing it, and what to do when something fails |

## Where to start

- **Understanding the project:** Architecture, then the patch and the
  packages, then the build pipeline.
- **Reviewing its security:** the security model, then signing and function
  releases.
- **Running a copy:** Operations, from the top.
- **Changing code:** [AGENTS.md](../AGENTS.md), the working agreement, then
  Testing, then the document for the part you change.
  The Go module has its own overview in [signing/README.md](../signing/README.md).
