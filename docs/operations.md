# Operations

Day to day there is nothing to do: the [loops](architecture.md#the-loops)
build new kernels and deploy new function releases by themselves. The
maintainer reviews and merges pull requests, most of them Renovate's, and
reacts when something fails.

## Setting it up

Done once, for this repository or for a copy of it. It needs a Scaleway
account with the [scw CLI](https://github.com/scaleway/scaleway-cli)
configured (`scw init`), with an API key that may create projects, keys, IAM
applications and policies, and functions; `gh` logged in as a repository
admin; and Go. `signing-admin` uses the scw profile (or `SCW_*` variables)
and runs in `signing/`; the commands below start it there from the
repository root, with `go -C signing run`.

```mermaid
flowchart TD
  ids["1. For a copy: set repository and owner IDs<br/>in internal/policy, Repository in internal/ghrelease"] --> setup["2. signing-admin setup<br/>project, keys, IAM, functions, crons"]
  setup --> export["3. signing-admin export-keys<br/>then setup again"]
  export --> config["4. SIGNER_URL and TELEMETRY_URL<br/>in config.env, commit keys/ and config.env"]
  config --> push["5. push to main"]
  push --> settings["6. apply-github-settings.sh<br/>repository settings"]
  push --> pages["7. turn on Pages<br/>(GitHub Actions as source)"]
  settings & pages --> run["8. gh workflow run build.yml"]
  push -.-> first["function-release.yml makes the first<br/>function release, deployed at the<br/>redeployer's next update run"]
  setup -.-> tele["optional: signing-admin telemetry<br/>(Sentry DSN on stdin)"]
```

1. **For a copy of the repository**, change the repository, owner and their
   numeric IDs in [signing/internal/policy](../signing/internal/policy/policy.go)
   (`gh api repos/OWNER/REPO --jq '.id, .owner.id'`), and `Repository` in
   [signing/internal/ghrelease](../signing/internal/ghrelease/ghrelease.go).
2. **Create the Scaleway side.** See first what it would do:

   ```sh
   go -C signing run ./cmd/signing-admin setup --dry-run
   go -C signing run ./cmd/signing-admin setup
   ```

   This creates:
   - the project `almalinux-patch-signing` with the signing keys
   - the IAM applications `almalinux-patch-signer` (may only sign with keys
     of this project) and `almalinux-patch-redeployer` (may only manage
     functions of this project), with API keys that go straight into the
     functions' secrets
   - the namespace `kmod-cachefiles-signing` with the signer, telemetry and
     redeployer functions and the redeployer's cron triggers, which
     [Function releases](function-releases.md#deploying-the-redeployer)
     lists. The first code deployed is this checkout, as version
     `0.0.0-local`.

   It prints the URLs of the signer and the telemetry function.
3. **Export the public keys** into `keys/`, then run setup again: it gives
   the redeployer the function release key.

   ```sh
   go -C signing run ./cmd/signing-admin export-keys
   go -C signing run ./cmd/signing-admin setup
   ```

4. **Put the URLs** in [config.env](../config.env) as `SIGNER_URL` and
   `TELEMETRY_URL`. Commit `keys/` and `config.env`.
5. **Push** to `main`. The push changes `signing/`, so
   `function-release.yml` makes the first function release, and the
   redeployer replaces `0.0.0-local` with it at its next update run. To
   deploy it at once:
   `go -C signing run ./cmd/signing-admin deploy --release 1.0.0`.
6. **Protect `main`** and apply the other repository settings signing
   relies on: `scripts/apply-github-settings.sh`. Its header comment lists
   them.
7. **Turn on Pages** with GitHub Actions as the source: Settings → Pages,
   or `gh api -X POST repos/OWNER/REPO/pages -f build_type=workflow`.
8. **Build:** `gh workflow run build.yml`.
9. **Optionally, telemetry:** `go -C signing run ./cmd/signing-admin telemetry`
   with the Sentry DSN on standard input
   ([Telemetry](telemetry.md#turning-it-on-and-off)).

`setup` is safe to run again at any time. It corrects whatever has drifted
(settings, variables, policies, crons) and leaves the keys alone.

## Changing things

### A new version of the patch

Replace the file in `patches/` (they are applied in name order), and the
backport in each `patches/<dist tag>/`, open a pull request, merge it. The
build number rises with the commit, so the next run rebuilds the newest
kernels with a newer release, and users get it with `dnf upgrade`. The
`cachefiles-dkms` version rises with it too, and its upgrade has dkms build
the module again for each installed kernel.

### More AlmaLinux releases, kernels or architectures

Edit [config.env](../config.env):

- `ALMA_RELEASES`: add e.g. `9.6` to keep building the last kernels of an
  older minor release next to `9`, which follows the newest. If the srpm job
  says the patch does not apply to it, add a backport for it in
  `patches/<dist tag>/`, such as `patches/el9_7/`.
- `KERNELS_PER_RELEASE`: how many of the newest kernels per release.
- `ARCHES`: `x86_64 aarch64`.

To build particular kernels once: `gh workflow run build.yml -f kernels="5.14.0-... 5.14.0-..."`.

### A new Go runtime

Scaleway names its Go runtimes by minor version (`go126`). The
redeployer's `go-runtime` run fails while Scaleway offers a newer one,
or no longer calls the functions' runtime available; its Sentry Crons issue
(or its log in Cockpit) names the runtime. Then:

1. add it to `SupportedRuntimes` in
   [signing/internal/bundle](../signing/internal/bundle/bundle.go)
2. raise the `go` directive in [signing/go.mod](../signing/go.mod) to
   exactly `1.N.0`, not `1.N` nor a later patch release, and without a
   `toolchain` line
3. optionally the same in [signing/test/el9/go.mod](../signing/test/el9/go.mod)
   and [test/hygiene/go.mod](../test/hygiene/go.mod), which are not deployed
   and only follow along

Merging makes a release on the new runtime and moves every workflow to the
new Go ([.github/actions/go](../.github/actions/go/action.yml)), and the
next `go-runtime` run closes the issue. Renovate does not touch the
directive; when a dependency needs a newer Go, its update fails the checks.
Patch releases need nothing: the refresh run rebuilds on whatever patch
Scaleway's runtime has, and the workflows set up the newest one.

### Function credentials and Sentry

Nothing here expires or wears out, so nothing is ever due for renewal. An
API key or the DSN is replaced only after one of the events [Accepted
risks](security.md#accepted-risks) lists.

| Task | Command, from the repository root |
|---|---|
| New API keys for the signer and redeployer | `go -C signing run ./cmd/signing-admin setup --rotate-api-keys` |
| New Sentry DSN | `go -C signing run ./cmd/signing-admin telemetry` |
| Telemetry off | `go -C signing run ./cmd/signing-admin telemetry --off` |

### Going back to an earlier function release

```sh
go -C signing run ./cmd/signing-admin deploy --release X.Y.Z
```

The redeployer never goes back by itself, but it will move forward again at
its next run if a newer release exists. To stay back, fix forward with a
new release.

### Retiring the repository

When AlmaLinux ships the fix, the patch stops applying and the srpm job
fails for new kernels. The dnf plugin then holds those kernels back on every
machine that uses the repository. A last `kmod-cachefiles` without the
plugin lifts the hold: the `dnf upgrade` that installs it still runs the
old plugin, and the next one installs the new kernels.

1. In [rpm/kmod-cachefiles.spec](../rpm/kmod-cachefiles.spec), drop the
   plugin: `Source0`, `Source1`, their `install` lines and their lines in
   `%files`. The package still pulls in the modules already built, which do
   no harm, and its release grows with the commit, so dnf upgrades to it.
2. Say in the README that the repository is retired, and that
   `sudo dnf remove 'kmod-cachefiles*'` takes away what is left
   (`sudo dnf remove cachefiles-dkms` for dkms users, whose builds for the
   new kernels fail, so those kernels already use AlmaLinux's module).
3. Merge. The push run publishes the new `kmod-cachefiles` although the new
   kernels fail to build.
4. Disable the build workflow (`gh workflow disable build.yml`). Leave the
   site up, so machines that have not upgraded yet still get the last
   package.

## When something fails

| Symptom | Likely cause | What to do |
|---|---|---|
| srpm: the patch does not apply | AlmaLinux changed `fs/cachefiles`, maybe with the fix | Check the kernel's changelog. With the fix: [retire](#retiring-the-repository). Otherwise refresh the patch. |
| srpm: `srcversion` differs from AlmaLinux's | The reconstruction misses an AlmaLinux patch or applies one wrongly | Compare make-srpm.sh's patch handling with that kernel's `kernel.spec`. |
| srpm: signature check of the source RPM fails | A broken or changed download | Rerun; if it persists, do not work around it. |
| sign: 401 from the signer | No token: the job lacks `id-token: write`, or `SIGNER_URL` is wrong | Check the job's permissions and config.env. |
| sign or publish: 403 from the signer | The policy refused the job: not `main`, wrong workflow or environment, or another event | The answer says which claim; the signer's log (Cockpit, and Sentry with telemetry) shows all claims. |
| 502 from the signer | Key Manager refused or failed | The signer's log; check the API key (`setup` reports it) and the key's state. |
| sign: "the two builds made different modules" | The module build is not reproducible: something in it depends on the job, such as a path, a time or a package installed between the two builds; or one build job was tampered with | Download both `module-*` artifacts and compare them (`cmp -l`); the bytes that differ, mapped to ELF sections, show what. |
| vmtest fails | The module does not load under Secure Boot, the patch spec found our module's cache reads denied, or the VM did not boot in time | The job prints the VM's serial console: each spec, the failing one's reason, and the end of the kernel log. The kernel is held back until it passes. |
| vmtest warns "the patch may no longer be needed" | AlmaLinux's own module of that kernel read from the cache with no denials | AlmaLinux may have taken the fix: look for it in the kernel's changelog (`rpm -q --changelog kernel-core-<version>`). The package was published regardless. |
| publish warns "did not pass the VM test" | That kernel's vmtest failed or did not run | Fix and rerun; the other kernels were published. |
| publish: "release kmod-cachefiles-… lists other kernels than the repository has" | Every release of a kernel was deleted, and another kernel joined, so the meta package's release came back to one already out | Commit a change to `rpm/kmod-cachefiles.spec`; its release then grows past every earlier one. |
| Sentry Crons issue for the redeployer | An update or refresh failed, ran too long, or did not run | Open the linked trace. Common: GitHub's rate limit (retried at the next update run), a release that fails its checks, a failed build (rolled back). |
| Sentry Crons issue `kmod-cachefiles-redeployer-go-runtime` | Scaleway offers a newer Go runtime, or its key may not list runtimes | The error names the runtime: [raise the go directive](#a-new-go-runtime). A 403 means the redeployer's API key lacks the permission. |
| A function release is not deployed | Its check failed, or it is not newer | The redeployer's trace or log says which release it skipped and why. |
| Scheduled builds stopped | GitHub disabled the schedule: in a public repository it does so after 60 days without activity ([GitHub Docs](https://docs.github.com/en/actions/managing-workflow-runs-and-deployments/managing-workflow-runs/disabling-and-enabling-a-workflow)) | `gh workflow enable build.yml`; the plan job normally prevents this. |
| Users see a kernel held back for long | Its build failed | Look at the latest build runs. |

## Where to look

| What | Where |
|---|---|
| Builds, releases, checks | GitHub Actions; the run summary lists warnings |
| Published packages | GitHub releases `cachefiles-kmod-*` and `kmod-cachefiles-*` (the meta package), and the [site](https://kimsondrup.github.io/almalinux-patch/) |
| Function logs | Scaleway Cockpit, namespace `kmod-cachefiles-signing` |
| Traces, exported logs, cron monitors | Sentry, with telemetry on |
| What a function runs | `CODE_VERSION` in its settings, or `GET /` on the signer with a token, which also gives the Go it was built with |
| Which Go patch Scaleway builds with | `process.runtime.version` on any trace or log in Sentry |
