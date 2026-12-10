# Working agreement — kmod-cachefiles

This repository rebuilds AlmaLinux 9's `cachefiles.ko` with one patch and
publishes it as a signed dnf repository. The keys are in Scaleway Key
Manager, behind a function that signs only for this repository's workflows on
`main`. [docs/README.md](docs/README.md) is the map: read
[docs/architecture.md](docs/architecture.md) before changing anything, and
the document for the part you change. This file is only how to work here.

## Checks

| asked for | run | why |
|---|---|---|
| "the Go tests", "the unit tests" | the `go` job's commands, below | the unit tests plus the checks that cost nothing beside them |
| "run the tests", "is this done" | the `go` job's commands, the hygiene checks, `shellcheck scripts/*.sh dkms/*.sh` and `actionlint`; the el9 specs too when `kmod-sign` or `internal/modsign`/`internal/pgp` changed; the dkms specs too when `dkms/`, `patches/`, `scripts/cachefiles-source.sh`, `scripts/build-dkms.sh`, `rpm/cachefiles-dkms.spec` or `test/dkms` changed | what the `checks` workflow requires for merging; the dkms specs run in `build.yml` |
| a build, "does the pipeline work" | `scripts/act.sh` | **only when asked for by name**: it downloads and builds kernels |
| the Secure Boot VM test | `scripts/vm-test.sh` | **only when asked for by name**: it boots a VM (slowly without KVM) and needs a built package and the compiled VM specs |

The `go` job, from `signing/`:

```sh
test -z "$(gofmt -l .)"           # also covers the nested el9 module
go mod tidy -diff
go vet ./...
go test ./...
(cd test/el9 && go mod tidy -diff && go vet -tags el9 ./...)
(cd ../test/vm && test -z "$(gofmt -l .)" && go mod tidy -diff && go vet -tags vm ./...)
(cd ../test/dkms && test -z "$(gofmt -l .)" && go mod tidy -diff && go vet -tags dkms ./...)
```

The hygiene checks, from `test/hygiene/`: the same four commands as the
first four above.

The el9 specs install packages and import keys, so they run only on
AlmaLinux 9 as root: compiled outside, run in a container, as
[docs/testing.md](docs/testing.md#running-it-locally) shows. So do the
dkms specs, which also install a kernel and download its source RPM.

Whatever you ran, **name the checks that did NOT run**: "tests pass" is not a
true sentence when the el9 specs, the dkms specs, the hygiene checks,
shellcheck or actionlint were skipped. If a command named here is missing,
say so rather than substituting one, and never report a check as run when
it was not.

## Ask first

These act on real infrastructure. Ask before each, every time:

- `signing-admin setup`, `deploy`, `telemetry` and `export-keys` (Scaleway
  projects, keys, IAM, functions). `setup --dry-run` and read-only `scw`
  listings are free.
- `scripts/apply-github-settings.sh` (rulesets, environments, repository
  settings).
- Committing and pushing. A push to `main` can release and deploy the
  functions and publish packages.

## Rules of the signing path

Breaking one of these fails silently or opens a way to a signature.

- **Everything merged to `main` can sign.** The signer's policy
  ([internal/policy](signing/internal/policy/policy.go)) gives keys by
  workflow file and environment, so renaming a workflow or moving a job to
  another environment changes who can sign. Any job of `build.yml` or
  `function-release.yml` with `id-token: write` can get that workflow's key
  (Pages' deploy job is refused only by its `github-pages` environment), so
  no other job there gets the permission.
- **No Scaleway credential in GitHub.** Whoever can deploy the function can
  make it sign anything. API keys go from Scaleway straight into function
  secrets: never printed, never written to a file. The Sentry DSN reaches the
  functions only through `signing-admin telemetry` on standard input, and is
  never written to a file, a log or output.
- **The functions fail fast.** A request's token is verified before its path
  or body is read ([ghtoken.Serve](signing/internal/ghtoken/serve.go), the
  front door of every function a job calls), and a new route goes after
  that check. Nothing a request carries chooses a URL the function calls.
- **`signing/go.mod`'s `go` directive is `1.N.0`, with no `toolchain` line.**
  It picks the Scaleway runtime ([internal/bundle](signing/internal/bundle/bundle.go))
  and the Go every workflow sets up ([.github/actions/go](.github/actions/go/action.yml));
  [docs/function-releases.md](docs/function-releases.md#go-versions-and-scaleway-runtimes)
  says why. Renovate leaves it alone.
- **A change to the function zip is a release.** The zip carries only what
  the handlers need; a dependency only the tools use stays out of it, and
  test-only dependencies live in their own module (`signing/test/el9`).
- **Renovate merges by itself only what cannot reach signing.**
  [.github/renovate.json5](.github/renovate.json5) says which updates; widen it
  only with the same argument.

## Conventions

- **Commit messages carry no attribution trailer**: no co-author, no
  "generated with". End a message with its last substantive paragraph.
- **Prefer a maintained, Renovate-updated library or tool to code of our
  own**, and pin actions by commit and images by digest.
- **A skill is `.agents/skills/<name>/SKILL.md`**, the one copy, and Claude
  Code finds it through a symlink:
  `ln -s ../../.agents/skills/<name> .claude/skills/<name>`. The hygiene
  checks fail a skill without its link, or with a copy in its place.
- **A test that needs a system is Go**, a Ginkgo suite behind a build tag,
  compiled with `go test -c` and run where Go is absent; not a shell script.
  `go vet` with its tag compiles it, so it cannot rot unnoticed. One check is
  shell, as a step of the script that holds it: `build-rpm.sh`'s install test
  (modprobe against the installed package). It is the exception, not a
  pattern: the VM specs (`test/vm`) and the dkms specs (`test/dkms`) are Go,
  and `scripts/vm-guest.sh` only sets the VM up and runs them.
- **A test that cannot fail is not evidence.** Break the code, watch the test
  fail for the stated reason, restore with an inverse edit (never
  `git checkout -- <file>`), and never commit the mutation. Never weaken a
  test to make it pass; if the test is wrong, say why in the diff.
- **Measured evidence over assumption.** A claim carries the command and its
  result, or is written as unmeasured.
- **A figure goes stale without anything failing**, so docs, comments and
  output do not carry one: no sizes or durations of our own commands, no
  counts of a list beside them, no copy of a pin's value (name the pin). A
  value the code defines or a test asserts stays, and so does a finding about
  something not ours, with its date or its source.
- **A comment says what the code does, not what it did.** Write the reason as
  what breaks without the code; how it changed goes in the commit message.
- **A comment explains its own side of a call**: a function's comment what it
  does and returns, a call site why it calls. A fact is written once, beside
  the code that makes it true, and other places point there.
- **Text is written as it reads, not in escapes**: in escapes, what the
  reader sees is not what prints. Text that would need a `\"`, or a `\n`
  between two typed lines, is a raw string in Go, the `Sprintf` format when
  values go in, and a heredoc in shell. One line is never a heredoc: a shell
  line that would need a `\"` goes in single quotes, and keeps the `\"` only
  where a value or an apostrophe is in it. A `\n` at an end or before a
  value filling the next line (`"refused:\n%s"`) is no such escape, and a
  `printf` a line reads as it prints. One text, a `+` chain included, takes
  one form. Escapes stay where the plain form cannot show the text (a tab,
  another control character, a missing final newline, a backquote in Go)
  and inside a jq or awk program. Lines that could be typed are typed, not
  printed by a loop or assembled by a helper: a helper may hold a text
  several callers need or build what differs with each call, lines a
  condition or a loop chooses are a statement each, and computed output is
  not typed out. Where this leaves a choice, the form already there stays.
- **A heredoc is quoted, `<<'EOF'`, unless a value is named in it**: in an
  unquoted body a `$`, a backquote or a backslash can change what prints.
  With a value it is `<<EOF`, with `$name` where the value lands and the
  text's own `$`, backquote and backslash written `\$`, `` \` `` and `\\`.
  The value is read into a variable first: a failing `$(…)` in the body
  prints nothing, and `set -e` does not stop. The body starts at column 0,
  because `<<-` strips tabs only. A script that code writes out has nothing
  substituted into it, which would quote a value once for each shell, and
  reads its values as it runs, unless one must be in its bytes. A message
  that must print without coreutils stays `printf`, a builtin.
- **A value goes into JSON or YAML through a serialiser** (`jq --arg`,
  `encoding/json`), never spliced in with `printf`, `sed`, string
  concatenation, an unquoted heredoc or `fmt.Sprintf`, where a quote in the
  value breaks the document; and it is read out by a parser (`jq`), not
  `grep` or `sed`.
- **shellcheck:** a `# shellcheck disable=` in front of a single `case`
  branch makes the whole `case` unparseable, so nothing inside it is checked;
  and a comment line whose first word is the tool's own name is read as a
  directive.
- **Mermaid on GitHub:** in a sequence diagram `#` and `;` end a message's
  text, and HTML entities are not rendered; check that a diagram renders.
