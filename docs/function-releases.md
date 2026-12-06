# Releases and deployment of the functions

Scaleway functions run the signing service. They are released from
`main` like the packages are: built in GitHub Actions, signed with a key that
never leaves Key Manager, and deployed only after the signature checks. No
deploy credential exists in GitHub.

## The functions

All of them are in the namespace `kmod-cachefiles-signing` of the project
`almalinux-patch-signing`, region fr-par, and run the same zip with
different handlers.

| Function | Handler | Access | Memory, timeout, max instances | Secrets | Code |
|---|---|---|---|---|---|
| signer | `signer/Handle` | public | 128 MB, 30 s, 2 | API key of IAM application `almalinux-patch-signer` (may only sign with this project's keys); telemetry | [signing/signer](../signing/signer/) |
| telemetry | `otlpproxy/Handle` | public | 128 MB, 30 s, 2 | telemetry only, no API key | [signing/otlpproxy](../signing/otlpproxy/) |
| redeployer | `redeployer/Handle` | private, cron only | 256 MB, 15 min, 1 | API key of `almalinux-patch-redeployer` (may only manage this project's functions); telemetry; Crons URL | [signing/redeployer](../signing/redeployer/) |

Each function's `CODE_VERSION` variable holds the release it runs.
`signing-admin setup` creates all of this and puts the API keys straight into
the functions' secrets; they are never printed or written anywhere else.

## Making a release

[function-release.yml](../.github/workflows/function-release.yml) runs on a
push to `main` that changes one of the paths its `on:` section names,
`signing/` among them, or by hand with a version.

```mermaid
sequenceDiagram
  participant build as build jobs a, b
  participant sign as sign job
  participant signer
  participant pub as publish job
  participant gh as GitHub releases
  participant rd as redeployer
  Note over build: no OIDC token,<br/>no write access
  build->>build: go vet, go test (build a)
  build->>build: build the function zip (reproducible),<br/>manifest: version, commit, runtime, zip SHA-256,<br/>and kmod-sign
  build->>sign: both builds
  sign->>sign: compare them byte for byte
  alt same zip as the last release
    sign->>sign: stop, no release
  else changed
    sign->>signer: function-release key: manifest digest
    signer-->>sign: signature
    sign->>sign: verify with keys/function-release-signing-key.pem
    sign->>pub: zip, manifest.json, manifest.json.sig
    pub->>gh: function-vX.Y.Z
  end
  Note over rd: at the next update run
  rd->>gh: list releases, download the newest
  rd->>rd: verify the signature, version, zip hash
  rd->>rd: deploy signer, then telemetry, then itself
```

- **The zip** ([internal/bundle](../signing/internal/bundle/bundle.go))
  holds the module's packages the handlers import, their vendored
  dependencies, and `go.mod` and `go.sum` trimmed by `go mod tidy` to those
  dependencies; nothing else, not `signing-admin` nor `kmod-sign`. The
  bundle checks that tidy only left things out: the same `go` directive,
  and only requirements and checksums the module has, at the same versions,
  so the functions build with the versions the tests ran with. It is
  reproducible: the same source always gives the same bytes, so an
  unchanged zip is not released again, and an update to a module only the
  tools use (such as `golang.org/x/crypto` or go-crypto) leaves it as it was.
- **Only the sign job can get a signature.** A function release decides
  what the signer runs, and so every key it signs with. The build jobs,
  which run Go, get no OIDC token and no write access. The sign job builds
  nothing: it runs the kmod-sign both builds made, and signs only if the two
  builds are byte for byte the same. The publish job gets no OIDC token.
- **The version** is the last `function-v` tag with the patch number raised,
  or `1.0.0` for the first release. Run
  `gh workflow run function-release.yml -f version=X.Y.Z` for anything else.
- **The manifest** (`manifest.json`) names the version, the commit, the
  Scaleway runtime and the zip's name, size and SHA-256. Only the manifest is
  signed; the zip is bound to it by the hash.

## Deploying: the redeployer

Scaleway cron triggers call the redeployer, in UTC. `Crons` in
[signing/redeployer](../signing/redeployer/handler.go) defines them, and
`signing-admin setup` creates each:

| Cron | Schedule | Does |
|---|---|---|
| `update` | `17 */6 * * *`, every 6 hours | Deploys the newest release that checks out, if newer than what runs |
| `refresh` | `43 4 * * *`, daily | Rebuilds every function on the same code, picking up the Go patch release Scaleway's runtime has now |
| `go-runtime` | `13 5 * * *`, daily | Fails while Scaleway offers a newer Go runtime than the functions run, or no longer calls theirs available, so its Sentry Crons monitor keeps an issue open until [the go directive is raised](operations.md#a-new-go-runtime) |

An update:

```mermaid
flowchart TD
  start["update"] --> list["List function-v releases,<br/>newest first"]
  list --> newer{"newer than what some<br/>function runs?"}
  newer -- no --> done["up to date"]
  newer -- yes --> check{"manifest signed by the function release key,<br/>version = tag, zip hash matches?"}
  check -- no --> skip["report it, try the next older"] --> newer
  check -- yes --> targets["for signer, then telemetry:<br/>deploy if older, wait for the build"]
  targets --> built{"build ready?"}
  built -- no --> back["put that function back on its<br/>previous release, stop, report"]
  built -- yes --> self["deploy to itself last,<br/>without waiting"]
  self --> ok["deployed"]
```

- **No downgrades.** The crons only go forward. Going back is a manual
  `signing-admin deploy --release X.Y.Z`.
- **A broken release does not block updates.** A release that fails a check
  is skipped for the next older one, and still reported as an error.
- **A failed build is rolled back** to the function's previous release, and
  the update stops there; the next run tries again. Code from a checkout
  (`0.0.0-local`, see below) cannot be rolled back to.
- **Functions catch up independently.** A function created later, or left
  behind by a failed build, gets the release on the next run while the others
  are skipped.
- **The redeployer deploys itself last** and does not wait: the build
  replaces the instance running the update.

Each run is a trace in Sentry and checks in with Sentry Crons, which raises
an issue when a run fails, runs too long, or does not happen
([Telemetry](telemetry.md)).

The redeployer reads GitHub's API without a token, which GitHub
rate-limits per originating IP address
([GitHub Docs](https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api));
whether Scaleway shares that address between functions was not verified
here. A failed check is retried at the next update run.

## The first deployment and manual ones

`signing-admin setup` deploys the code of the checkout it runs in to newly
created functions, as version `0.0.0-local`. Every release is newer, so the
first release replaces it. Afterwards, from the repository root:

| Command | Does |
|---|---|
| `go -C signing run ./cmd/signing-admin deploy --release X.Y.Z` | Checks release X.Y.Z like the redeployer does, then deploys it to every function, waiting for each. Works backwards too. |
| `go -C signing run ./cmd/signing-admin deploy --local` | Deploys this checkout as `0.0.0-local` to every function. The next release replaces it. |

## Go versions and Scaleway runtimes

The `go` directive in [signing/go.mod](../signing/go.mod) picks the Scaleway
runtime: `go 1.26.0` gives `go126`. Scaleway builds with the runtime's own Go
release, which may lag behind on patch releases
([Scaleway's troubleshooting](https://www.scaleway.com/en/docs/serverless-functions/troubleshooting/go-function-version-error/)).
The tests accept only a directive of exactly `1.N.0`
([internal/bundle](../signing/internal/bundle/bundle.go) says why) and fail
for:

- a patch release other than `.0`, or none (`1.N`)
- a `toolchain` line
- a runtime not in `SupportedRuntimes` in
  [internal/bundle](../signing/internal/bundle/bundle.go)

Renovate leaves the directive alone. [Operations](operations.md#a-new-go-runtime)
describes the upgrade.

Scaleway's runtime list names only the minor version (`go126`, "1.26"),
not the patch release it builds with
([Functions runtimes](https://www.scaleway.com/en/docs/serverless-functions/reference-content/functions-runtimes/)).
The refresh run rebuilds the functions with whatever patch that is, and
each function reports the Go it was built with: `process.runtime.version`
in its [telemetry](telemetry.md), and `"go"` in the signer's `GET /` answer.

The directive also picks the Go of everything else. Every workflow sets up
the newest release of the directive's minor version
([.github/actions/go](../.github/actions/go/action.yml)), so the tests,
kmod-sign, signing-admin and the zip are built and run with the minor
version the functions run on. Go supports a minor version until two newer
ones are out ([Go release policy](https://go.dev/doc/devel/release#policy)),
and the `go-runtime` run reports a newer Scaleway runtime as soon as there
is one. A new minor version comes only with a change to the directive; a
new patch release reaches the workflows when Go publishes it, without a
pull request. Only the functions themselves are compiled by Scaleway, with
the runtime's Go, at a patch release of Scaleway's choosing.
