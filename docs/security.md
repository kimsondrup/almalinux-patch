# Security model

What a user trusts when they install from this repository is that every
package, every repodata file and every module was signed by this
repository's own workflow on `main`, from code that reached `main` through a
pull request: a diff that is read before it is merged. That diff is the gate.
The private keys never leave Scaleway Key Manager, so the question is never
"who has the keys" but **who can get a signature**.

## Trust boundaries

```mermaid
flowchart LR
  subgraph untrusted["Anyone"]
    internet["internet"]
    fork["forks and pull requests"]
    other["other repositories,<br/>self-hosted runners"]
  end
  subgraph gh["GitHub: reviewed code on main"]
    main["main<br/>ruleset: PR + checks + signed commits"]
    env["publish environment<br/>main only"]
  end
  subgraph scw["Scaleway: deploy and key access"]
    signer["signer<br/>policy compiled in"]
    km[("Key Manager")]
    rd["redeployer<br/>deploys only signed releases"]
  end
  admin["maintainer's machine<br/>scw credentials, signing-admin"]

  internet -. "401" .-> signer
  fork -. "403 or no token" .-> signer
  other -. "403" .-> signer
  main -- "module, function-release key" --> signer
  env -- "rpm key" --> signer
  signer --> km
  rd -- "deploys" --> signer
  admin -- "full control" --> scw
```

Only these can make the signer sign:

1. **Code on `main`** of this repository, running in `build.yml` or
   `function-release.yml` on a GitHub-hosted runner, with the `publish`
   environment for the package key. `main` only changes through pull
   requests, with signed commits, no force push, no deletion and nobody
   exempt ([ruleset](../.github/rulesets/main.json)). The ruleset also
   requires the `go`, `el9` and `lint` checks and the VM test with the dkms
   specs (`vm`), but a pull request's checks run its own workflow files, so
   they catch mistakes, not a change made to pass them.
2. **The Scaleway account.** Whoever can deploy the signer can make it sign
   anything. That is why no deploy credential is in GitHub: the redeployer
   holds the only one, on Scaleway, and it only deploys releases signed with
   the function release key, which in turn only `function-release.yml` on
   `main` can use.
3. **GitHub's token signing keys.** A token is only as good as the key that
   signed it: whoever holds one of GitHub's can make a token for any job. A
   key GitHub withdraws stops verifying within five minutes.

## Who can do what

| Actor or foothold | Can they get a signature? | Why |
|---|---|---|
| Anyone on the internet | No | No valid token: 401 before the path or body is read. |
| Whoever holds a leaked GitHub token signing key | Yes, until GitHub withdraws it | Tokens are only as good as GitHub's keys. A key verifies tokens for at most five minutes after the signer fetched it, so a withdrawn one stops verifying within five minutes; if GitHub's keys cannot be fetched then, every token is refused. |
| A forged or replayed token | No | RS256 signature by GitHub's keys, issuer, audience `kmod-cachefiles-signer` and expiry are checked. A token from another audience (cloud providers, PyPI, the telemetry function) is refused. |
| A pull request, also from a fork | No | Its token, if any, has a `refs/pull/...` ref and a `pull_request` event: 403. Pull requests sign with throwaway keys. |
| A branch other than `main` | No | `ref` must be `refs/heads/main`. |
| Another repository, also of the same owner, or a recreated one with the same name | No | Repository and owner are matched by numeric ID. |
| A self-hosted runner | No | `runner_environment` must be `github-hosted`. |
| A reusable workflow from elsewhere | No | `job_workflow_ref` must equal `workflow_ref`. |
| Another job of `build.yml` on `main` | `module` key only | The `rpm` key needs the `publish` environment. Only the sign job, the publish job and the Pages deploy job get `id-token: write`. |
| Another job of `function-release.yml` on `main` | No | Only its sign job gets `id-token: write`. |
| Code running inside a job that signs: an action, the runner, a package or script it runs | Yes, with that job's key | The signer sees only a digest, so it cannot tell what it signs. For modules and function releases, the jobs that build get no token, and the sign jobs run only GitHub's runner, the checkout and artifact actions and kmod-sign, and sign only what two builds made the same. For modules, both builds compile one source RPM, built once, and build.yml's kmod-sign is built once, by its tools job, which gets no token. The publish job, which signs packages and repodata, still runs AlmaLinux and EPEL packages, `createrepo_c` and `rpmsign` while it can get a token. |
| The GitHub Pages deploy job | No | Its environment, `github-pages`, is in no rule. |
| A leaked `GITHUB_TOKEN` | No signature | It cannot mint OIDC tokens, nor open a pull request: no job gets `pull-requests: write`. The publish jobs' token could upload release assets, but not sign them: publish.sh and dnf check package and repodata signatures, the redeployer the manifest signature. |
| Someone who can merge to `main`, or has their GitHub login or a token of theirs with write access | Yes, `module` and `rpm` and `function-release` | This is the design: merged code is trusted, and its diff is the gate. With no required approvals, anyone with write access can merge, whatever the checks are made to say. |
| A malicious dependency or action update | Yes, once merged | Renovate proposes a release only once it is 3 days old, once a week in one pull request; a tag moved to another commit has no date to wait for, so it comes at once, alone. Updates that reach the functions, kmod-sign or a workflow that gets OIDC tokens wait for a human to merge them. Only the updates that the `automerge` rule in [renovate.json5](../.github/renovate.json5) names merge by themselves: they run only in the checks workflow, which gets no OIDC token and no secret. Actions are pinned by commit, `govulncheck` runs daily. |
| Renovate's GitHub app | Yes, if it merged a pull request it should not | It has write access, and the ruleset requires no approval, so it is trusted like someone who can merge. Its configuration only lets it merge the updates above. |
| The Scaleway account, or the maintainer's `scw` credentials | Yes, anything | They can deploy any code to the signer. They stay on Scaleway and the maintainer's machine. |
| A Sentry DSN | No | Telemetry only. It never reaches GitHub. |

## How the functions protect themselves

- **Fail fast.** The token is checked before anything else in the request
  is read, by the front door both public functions share
  ([ghtoken.Serve](../signing/internal/ghtoken/serve.go)), and each later
  check reads only what it needs. The Key Manager client is not even
  created before a request has passed every check.
- **No outbound calls chosen by a request.** GitHub's keys come from one
  fixed URL, which tokens cannot make the functions fetch more than once a
  minute, besides one fetch each time the keys are replaced; there is no
  OIDC discovery, and `jku`/`x5u` headers and distributed claims are
  ignored. The telemetry function's upstream URL and
  headers come from its configuration only.
- **Least privilege.** The signer's API key may only sign with this
  project's keys; the redeployer's may only manage this project's functions;
  the telemetry function has none.
- **No secrets in output.** `signing-admin` writes API keys straight into
  function secrets and never prints the Sentry DSN; errors never repeat
  secret values.

## Checks before anything is published

| Check | Stops |
|---|---|
| The kernel source RPM's AlmaLinux signature | A tampered source from the mirror |
| `srcversion` equals AlmaLinux's module | Building something other than AlmaLinux's source |
| The patches only touch `fs/cachefiles`, without fuzz | A patch that drifted or reaches further |
| Every signature is verified against `keys/` before use | A signer answering with a wrong key |
| Every released package carries a valid signature of ours before the site is built from it | A package someone with write access added to a release |
| The VM boots the module with Secure Boot | A module the kernel would refuse |
| dnf's `gpgcheck` and `repo_gpgcheck` | Changed packages or repodata on Pages |

## The dkms package

A machine with [cachefiles-dkms](patch-and-packages.md#the-dkms-package) runs
no module of ours. It trusts:

- **The package**, signed like every package here: the patches, and the
  scripts that dkms runs as root for each new kernel. To trust no package of
  ours, read them and build the package from a clone
  ([scripts/build-dkms.sh](../scripts/build-dkms.sh)).
- **AlmaLinux**, whose signature on each kernel source RPM
  [build.sh](../dkms/build.sh) checks against AlmaLinux's keys alone, and
  that it is the kernel's, before it reads anything of it. The
  `srcversion` comparison after it checks the reconstruction, not the source:
  `srcversion` is an MD4 sum, so it catches a mistake, not a forgery. The
  source it keeps for later builds, in `/var/cache/cachefiles-dkms`, is
  made root's and writable by root alone, who can change the module anyway.
  It applies the package's patches alone, from `/usr/src`, not those dkms
  copies from `/etc/dkms/cachefiles/patches`.
- **dkms and its key**, from EPEL. dkms signs the module with
  `/var/lib/dkms/mok.key`, which it creates unencrypted and readable by root,
  and the MOK the user enrolls trusts it. Whoever is root on the machine can
  then sign any module the kernel loads, which Secure Boot's lockdown
  otherwise denies root; with the binary packages, the module key never
  leaves Key Manager.

## Accepted risks

- **Anyone who can merge to `main` can sign.** The ruleset requires a pull
  request but no approving review, which suits a single maintainer who reads
  the diff before merging. With more maintainers, require reviews.
- **The maintainer's machine holds admin credentials** for Scaleway while
  running `signing-admin`.
- **The CI trace exporter is a third-party action** that receives a
  telemetry token. The token is only good for the telemetry function, and
  the action is pinned by commit.
- **Telemetry includes run metadata**, such as commit messages and author
  emails, in the owner's Sentry project.
- **The redeployer uses GitHub's API without a token**, so rate limits can
  delay an update to a later update run.
- **The signing keys are not rotated.** Replacing the module key means every
  user enrolls a new certificate.
- **The functions' API keys do not expire and are not rotated.** Rotation
  limits what an unnoticed leak is worth, and these keys have no way out:
  `signing-admin setup` writes them straight into the functions' secret
  variables, which Scaleway's API returns only as hashes, and nothing prints
  or stores them anywhere else. To get one, someone would have to run code in
  a function, and whoever can deploy a function can already make the signer
  sign anything. The redeployer's key, which may manage the functions, is
  worth as much as the signer's and is kept the same way. GitHub holds no
  secret at all: its jobs prove who they are with GitHub's short-lived OIDC
  tokens.

  Nothing wears a key out, so no key is ever due. One is replaced
  (`signing-admin setup --rotate-api-keys`) only if something specific
  happens:

  - Its value turns up outside the function: in a log line, a Sentry event,
    a file or a commit.
  - Someone other than the maintainer could have deployed a function, for
    example because the `scw` credentials on the maintainer's machine were
    exposed. The keys are then the smaller part: replace those credentials,
    deploy the signed release again (`signing-admin deploy --release`) and
    check what was signed meanwhile.
  - Someone who could deploy the functions loses that right.
  - Scaleway reports an incident that touches function secrets.

  Nothing on GitHub's side is such an event, since GitHub holds no secret.
  The Sentry DSN is kept the same way and only lets its holder send events
  into the Sentry project; it is replaced (`signing-admin telemetry`) only if
  it turns up outside the functions.

## Settings it relies on

Applied by [scripts/apply-github-settings.sh](../scripts/apply-github-settings.sh),
after the first push. Its header comment lists each setting and why
signing relies on it; the `main` ruleset described above and the `publish`
environment, deployable from `main` only, are among them.
