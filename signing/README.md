# signing: the Go module

This module holds everything that signs, or deploys what signs, without the
private keys ever leaving Scaleway Key Manager: the Scaleway functions and
the command-line tools. How it works and why is in the documentation:

- [Signing](../docs/signing.md): the keys, the policy, the signer, kmod-sign
- [Function releases](../docs/function-releases.md): releasing and deploying the functions
- [Telemetry](../docs/telemetry.md): OpenTelemetry to Sentry, the telemetry function, Crons
- [Security model](../docs/security.md): who can get a signature
- [Operations](../docs/operations.md): setting it up with `signing-admin`

## What runs where

| Entry point | Runs | Built by |
|---|---|---|
| [signer/](signer/) | Scaleway function `signer`, handler `signer/Handle` | function-release.yml, as part of the function zip |
| [otlpproxy/](otlpproxy/) | Scaleway function `telemetry`, handler `otlpproxy/Handle` | the same zip |
| [redeployer/](redeployer/) | Scaleway function `redeployer`, handler `redeployer/Handle` | the same zip |
| [cmd/kmod-sign](cmd/kmod-sign/) | GitHub Actions jobs: signs modules, packages, repodata, release manifests | build.yml's tools job, function-release.yml, checks.yml |
| [cmd/signing-admin](cmd/signing-admin/) | The maintainer's machine: `setup`, `export-keys`, `deploy`, `telemetry`; and `bundle` in function-release.yml | `go run` |

The main dependencies between the module's packages:

```mermaid
flowchart TD
  subgraph zip["function zip"]
    signer["signer"]
    otlpproxy["otlpproxy"]
    redeployer["redeployer"]
  end
  subgraph clis["command-line tools"]
    kmodsign["cmd/kmod-sign"]
    admin["cmd/signing-admin"]
  end
  signer --> ghtoken & policy & kms & telemetry
  otlpproxy --> ghtoken & policy & telemetry
  redeployer --> deploy & ghrelease & release & cronmon & telemetry
  kmodsign --> signerclient --> ghtoken
  kmodsign --> remotekey & modsign & pgp & release & pubkeys
  admin --> setup & bundle & sentrydsn & redeployer
  setup --> deploy
```

## Packages

| Package | What |
|---|---|
| `internal/ghtoken` | Verifies GitHub Actions OIDC tokens (go-oidc, with GitHub's keys from one fixed URL); the front door of the signer and the telemetry function |
| `internal/policy` | Which job may sign with which key; compiled into the signer |
| `internal/kms` | Key Manager: sign a digest, read a public key |
| `internal/signerclient` | Calls the signer from a job, with retries |
| `internal/remotekey` | A `crypto.Signer` whose private key is the signer |
| `internal/modsign` | Kernel module signatures (PKCS#7, like `sign-file`) and the module certificate |
| `internal/pgp` | OpenPGP public key and detached signatures for rpm |
| `internal/pubkeys` | The public keys in `../keys/`: read, export from Key Manager |
| `internal/release` | Function release manifests: sign, verify, compare versions |
| `internal/ghrelease` | Reads function releases from GitHub |
| `internal/bundle` | Builds the reproducible function zip; maps `go.mod` to a Scaleway runtime |
| `internal/deploy` | Deploys code and secrets to a function with the Scaleway SDK |
| `internal/setup` | Creates and corrects the Scaleway resources (`signing-admin setup`) |
| `internal/telemetry` | OpenTelemetry traces and logs over OTLP/HTTP, configured by `OTEL_*` |
| `internal/jsonreply` | The functions' JSON answers |
| `internal/cronmon` | Sentry Crons check-ins |
| `internal/sentrydsn` | Turns a Sentry DSN into the functions' telemetry secrets |
| `internal/testkeys` | Fixed keys for tests |

## Working on it

The commands of the `checks` workflow's `go` job, the unit tests among them,
are in [AGENTS.md](../AGENTS.md#checks). The workflow also runs the Ginkgo
specs in [test/el9](test/el9/el9_test.go), which check kmod-sign's
signatures with AlmaLinux 9's own tools. They are a module of their own, kept out of this
go.mod and so out of the function zip, and run only on AlmaLinux 9 as root;
see [Testing](../docs/testing.md#the-el9-specs).

The `go` directive picks the Scaleway runtime and must stay at exactly
`1.N.0`, without a `toolchain` line; see
[Go versions and Scaleway runtimes](../docs/function-releases.md#go-versions-and-scaleway-runtimes).
