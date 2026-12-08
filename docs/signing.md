# Signing

The packages, the repodata, the kernel modules and the releases of the
Scaleway functions are signed with keys that GitHub never holds. The keys
live in Scaleway Key Manager and cannot be exported. A Scaleway function,
the **signer**, signs a SHA-256 digest for a GitHub Actions job only after
checking the job's OIDC token: which repository, branch, workflow and
environment the job runs in.

So whoever wants a signature must get code onto `main`, which only changes
through pull requests, a diff read before it is merged (the
[ruleset](../.github/rulesets/main.json)), or into the Scaleway account. A
workflow's `GITHUB_TOKEN`, a fork or a pull request's own run is not enough.
[Security](security.md) goes through who can do what.

## The keys

| Key Manager key | Signs | Public half in `keys/` | Users get it from |
|---|---|---|---|
| `kmod-cachefiles-module` | `cachefiles.ko`, for Secure Boot | `kmod-cachefiles-mok.der`, an X.509 certificate named "kmod-cachefiles module signing key (kimsondrup)", organization "https://github.com/kimsondrup/almalinux-patch" | the site, for `mokutil --import` |
| `kmod-cachefiles-rpm` | packages and repodata | `RPM-GPG-KEY-kmod-cachefiles`, an OpenPGP v4 key named "kmod-cachefiles RPM signing key (kimsondrup)" | the site, `gpgkey=` in the `.repo` file |
| `kmod-cachefiles-function-release` | manifests of function releases | `function-release-signing-key.pem` | the redeployer's configuration |

`keys/` is written by `signing-admin export-keys` and committed;
[internal/pubkeys](../signing/internal/pubkeys/pubkeys.go) names its files.

Each key is RSA 4096 with PKCS#1 v1.5 and SHA-256
(`rsa_pkcs1_4096_sha256`), software-protected, protected against deletion,
in region fr-par, never rotated. Of the algorithms Key Manager offers
([Scaleway](https://www.scaleway.com/en/docs/key-manager/reference-content/cryptographic-details-key-manager/)),
RSA with PKCS#1 v1.5 is the only kind rpm 4.16 on EL9 can verify. rpm 4.16
verifies RSA, DSA and EdDSA signatures only
([rpmio/digest_openssl.c at 4.16.1.3](https://github.com/rpm-software-management/rpm/blob/rpm-4.16.1.3/rpmio/digest_openssl.c)),
OpenPGP's RSA signatures are PKCS#1 v1.5, and Key Manager offers no DSA or
EdDSA key (its ML-DSA is another algorithm). An ECDSA key does not import either: `rpmkeys --import` of a
P-256 key failed on AlmaLinux 9.9 (2026-12-04).

A key for each use, instead of one, means a job that may sign modules
cannot sign packages, and neither can sign a function release.

## Who may sign with which key

[signing/internal/policy](../signing/internal/policy/policy.go) is compiled
into the signer, so changing it takes a reviewed commit and a signed
release. A job's token must say all of this:

- repository `kimsondrup/almalinux-patch` and its owner, by numeric IDs (a
  deleted and recreated repository of the same name does not match)
- `ref` `refs/heads/main`, event `push`, `schedule` or `workflow_dispatch`
- a GitHub-hosted runner
- `workflow_ref` and `job_workflow_ref` the same workflow file on main, so
  no reusable workflow from elsewhere

and then:

| Key | Workflow | Environment | The job |
|---|---|---|---|
| `module` | `build.yml` | none | sign: it builds nothing, and signs only the modules that two token-less module jobs built byte for byte the same |
| `rpm` | `build.yml` | `publish` | publish |
| `function-release` | `function-release.yml` | none | release |

A job in any other environment, such as `github-pages` for the deploy job,
gets nothing. The `publish` environment only accepts deployments from
`main` ([apply-github-settings.sh](../scripts/apply-github-settings.sh)).

## How the signer handles a request

```
POST /sign/<key>   Authorization: Bearer <GitHub Actions OIDC token>
                   {"digest": "<base64 SHA-256>"}
               ->  {"key": "<key>", "signature": "<base64>"}
GET  /             same header -> {"version": "<deployed version>",
                                   "go": "<Go it was built with>"}
```

It fails fast: the cheaper and safer a check, the earlier it runs, and a
request that fails one never reaches the next.

```mermaid
flowchart TD
  req["request"] --> s1{"bearer token,<br/>at most 16 KiB?"}
  s1 -- no --> r401a["401"]
  s1 -- yes --> s2{"token verifies?<br/>RS256 by GitHub, issuer,<br/>audience kmod-cachefiles-signer, expiry"}
  s2 -- no --> r401b["401"]
  s2 -- yes --> s3{"policy gives this job a key?"}
  s3 -- no --> r403a["403"]
  s3 -- yes --> s4{"POST /sign/KEY<br/>for the job's own key?"}
  s4 -- no --> r404["404, 405 or 403"]
  s4 -- yes --> s5{"body: JSON, at most 1 KiB,<br/>one 32-byte digest?"}
  s5 -- no --> r400["400"]
  s5 -- yes --> s6{"Key Manager signs?"}
  s6 -- no --> r502["502"]
  s6 -- yes --> r200["200 + signature"]
```

The checks up to the policy read one header and nothing else: the path and
body of a request they refuse are never looked at, and the Key Manager client
does not exist until a request has passed the body check.

The first two checks are
[ghtoken.Serve](../signing/internal/ghtoken/serve.go), the front door the
signer shares with the telemetry function. Its token check uses
[go-oidc](https://github.com/coreos/go-oidc). GitHub's public keys come from
one fixed URL, `https://token.actions.githubusercontent.com/.well-known/jwks`,
and its HTTP client lets only that URL through. Nothing in a token chooses a
URL: there is no discovery, and `jku`/`x5u` headers and distributed claims
are ignored.

- **Forged tokens:** a token that does not verify with the keys at hand
  makes the signer fetch GitHub's keys again, at most once a minute, so a
  flood of forged tokens cannot make it call out more often than that,
  besides the fetch each time the keys are replaced.
- **Withdrawn keys:** keys verify tokens for at most five minutes after
  they are fetched ([keyAge](../signing/internal/ghtoken/keyset.go)), and
  the next token after that fetches them afresh. A key GitHub withdraws,
  one that leaked say, stops verifying within five minutes.
- **GitHub's keys out of reach:** if the fetch that replaces the keys
  fails, every token gets 401 "invalid token" until a fetch succeeds. A
  fetch is tried at most once a minute, so this lasts up to a minute after
  GitHub answers again, and a signing job asking then fails: the signer
  client retries only server errors.

What the signer logs to stdout (Cockpit), in
[handler.go](../signing/signer/handler.go) and, for the 401s,
[ghtoken.Serve](../signing/internal/ghtoken/serve.go):

- a 401 with its reason but no claims, since the token is not trusted
- once the token is verified, a refusal (403, 400) or a failure (500, 502)
  with the token's claims, the key once the policy has given the job one,
  and the digest once one has been read from the body
- a signature with the claims, the key and the digest

`GET /` and the 404 and 405 answers are not logged. With
[telemetry](telemetry.md) on, requests of this owner's jobs are also traced
and their logs sent to Sentry.

## kmod-sign

The signer only ever signs a digest. [kmod-sign](../signing/cmd/kmod-sign/)
runs in the jobs and builds the real signature formats around it, using
maintained libraries that sign through a Go `crypto.Signer` whose private
half is the signer function ([remotekey](../signing/internal/remotekey/)).
The signatures it makes:

| Command | Format | Library | Used by |
|---|---|---|---|
| `kmod-sign module FILE.ko` | PKCS#7 SignedData appended to the module, as the kernel's `sign-file` makes it | smallstep/pkcs7 | rpmbuild, through `%{kmod_sign_cmd}` in the spec |
| `kmod-sign openpgp` and as `gpg` | detached OpenPGP v4 signature | ProtonMail/go-crypto | `rpmsign` (as `__gpg`), `repomd.xml.asc` |
| `kmod-sign blob --key function-release` | raw RSA signature | Go standard library | function-release.yml, `manifest.json.sig` |

Every command, these and the others, is in the usage at the top of
[main.go](../signing/cmd/kmod-sign/main.go), with its arguments.

It gets the job's OIDC token for audience `kmod-cachefiles-signer` from the
Actions runtime (the job needs `id-token: write`), retries a failed call
with backoff, and checks every signature against the public key in `keys/`
before using it.

A module signature, end to end:

```mermaid
sequenceDiagram
  participant rpmbuild
  participant ks as kmod-sign
  participant gha as Actions runtime
  participant signer
  participant km as Key Manager
  rpmbuild->>ks: module cachefiles.ko
  ks->>ks: SHA-256 of the module
  ks->>gha: OIDC token, audience kmod-cachefiles-signer
  gha-->>ks: token (repository, ref, workflow, environment)
  ks->>signer: POST /sign/module, digest
  signer->>signer: token, policy, request checks
  signer->>km: sign digest with kmod-cachefiles-module
  km-->>signer: RSA signature
  signer-->>ks: signature
  ks->>ks: PKCS7 with the certificate from keys/,<br/>verify against it, append to the module
  ks-->>rpmbuild: signed cachefiles.ko
```

The spec signs in `__spec_install_post`, after rpm's own post-install steps,
as kernel.spec does: `brp-strip-lto` rewrites ELF objects such as modules
and would drop a signature added earlier. Afterwards
[build-rpm.sh](../scripts/build-rpm.sh) checks with `modinfo` that the
signature's key (`sig_key`) is the certificate's serial number and its
signer the certificate's issuer.

The RSA signature inside the PKCS#7 is the same bytes `sign-file` makes with
the same key. Unlike `sign-file`'s, the PKCS#7 also carries the certificate,
which the kernel accepts. The [el9 specs](testing.md#the-el9-specs) prove both against
AlmaLinux 9's own tools, and the [VM test](testing.md#the-secure-boot-vm-test)
boots it with Secure Boot.

For packages, `rpmsign --define "__gpg <kmod-sign>"` runs kmod-sign as if it
were gpg: kmod-sign reads the command line rpmsign gives gpg and writes the
signature it asks for. go-crypto computes the OpenPGP signature hash, and
only that hash goes to the signer.

## Pull requests and local runs

Pull requests get no token the signer accepts, so they sign with throwaway
keys the tools job makes with `kmod-sign init-local`, and `vm-test.sh`
enrolls that throwaway certificate. Signing works the same way, only the
`crypto.Signer` is a local key (`KMOD_SIGN_LOCAL_KEYS`). act runs do the same.
[Testing](testing.md#running-it-locally) shows how to sign by hand.

## Relevant code

| Path | What |
|---|---|
| [signing/signer](../signing/signer/) | The signer function |
| [signing/internal/policy](../signing/internal/policy/) | Who may sign with which key |
| [signing/internal/ghtoken](../signing/internal/ghtoken/) | Token verification, with GitHub's keys from one fixed URL; the front door of the signer and the telemetry function |
| [signing/internal/kms](../signing/internal/kms/) | Key Manager calls |
| [signing/internal/signerclient](../signing/internal/signerclient/), [remotekey](../signing/internal/remotekey/) | The job side: calling the signer, `crypto.Signer` |
| [signing/internal/modsign](../signing/internal/modsign/), [pgp](../signing/internal/pgp/) | Module signatures and the certificate; OpenPGP keys and signatures |
| [signing/internal/pubkeys](../signing/internal/pubkeys/) | Reading and exporting the public keys in `keys/` |
