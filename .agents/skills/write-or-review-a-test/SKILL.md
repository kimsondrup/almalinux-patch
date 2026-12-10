---
name: write-or-review-a-test
description: Write or review a test in this repository — a Go unit test in signing/ or test/hygiene/, or a Ginkgo spec in signing/test/el9/, test/vm/ or test/dkms/ — and decide whether it is evidence. Name the change that would fail it, prove that with a mutation, check that a failure names its cause, and write the finding. Use when adding or changing any *_test.go, and when reviewing a pull request that does.
---

# Write or review a test

A test is evidence only if it can fail, and fail for the reason it states.
Writing a test is reviewing it before it exists: ask your own test the
questions below, and put the answers in the commit message.

This file is the part that holds for every kind. Then read the one file for
the kind in front of you:

- a Go unit test, in `signing/` or `test/hygiene/`: [`go.md`](go.md)
- a Ginkgo spec in `signing/test/el9/`, `test/vm/` or `test/dkms/`: [`ginkgo.md`](ginkgo.md)

## The core, for every kind

1. **Name the production change that would make it fail.** If you cannot
   name one, the test asserts nothing the code decides: redesign it around a
   behaviour. If only an intentional decision fails it (a constant, a
   wording), it is a change detector, and that is a finding. A regression
   test's comment names that change, in the present (`without this check a
   function is downgraded`), and the bug's story goes in the commit
   message.
2. **Can it pass while the behaviour is broken? Prove that it cannot.** Break
   the behaviour, run the one test, watch it fail for the stated reason, and
   restore. The shape for each kind is in its file. A test that has only been
   seen green is unproven, whoever wrote it.
   - **Restore with an inverse edit, never `git checkout -- <file>`.** That
     restores the whole file from HEAD, so it also throws away every unstaged
     change in it, which is usually the work the mutation was testing.
   - **Never commit the mutation, and never leave it staged.**
   - The usual way to pass while broken is to check part of the answer. Compare
     a list whole, and content against the input: the el9 spec that compares
     kmod-sign's PKCS#7 with `sign-file`'s holds the whole difference to the
     certificate alone, so a change to any other field fails it.
3. **Is a failure attributed to its stated cause?** A check that any failure
   satisfies says nothing about this one. A bare non-zero exit is green on
   `command not found`, and `err != nil` alone is green on any error. Assert
   the text that names the cause: the refusal's message, the status code and
   the reason.
4. **Is the expected value derived without the code under test?** Literal
   `want` values, fixtures written by hand, keys from `internal/testkeys`. An
   expectation that the code under test or its helpers computed passes
   whatever that code does. The el9 specs take theirs from AlmaLinux's own
   tools, never from kmod-sign's Go code.
5. **Does a failure tell a reader what went wrong?** See "The reader at
   failure time" below.
6. **Does a comment claim more than the code enforces?** Read every comment
   beside an assertion as a claim, and check it against the code. A comment
   that promises a property the code does not deliver hides the defect from
   the next reviewer. This is **Blocking**, always.
7. **Never weaken a test to make it pass.** If the test is wrong, the diff
   says why.

Items 1 and 4 are from obra/superpowers
(`skills/test-driven-development/writing-good-tests.md`: "Name the Break",
"Derive expectations independently"). Its rule that the test comes first is
not adopted: a test written after the code is accepted once a mutation has
been seen to fail it.

## Where it runs, and what that asks of the test

Which job runs what is [`.github/workflows/checks.yml`](../../../.github/workflows/checks.yml)'s
header, and [`AGENTS.md`](../../../AGENTS.md) says which checks a request means.

- **The directory, the module and the build tag decide whether it runs.**
  An untagged `_test.go` in `signing/` runs in the `go` job, one in
  `test/hygiene/` in the `lint` job. A file tagged `el9` runs only in the
  `el9` job, from the binary `go test -c` compiles; `go vet -tags el9` in the
  `go` job compiles it, so it cannot stop compiling unnoticed. A file tagged
  `vm` runs only in `build.yml`'s vmtest job, inside the VM
  `scripts/vm-test.sh` boots, and one tagged `dkms` only in its dkms job, in
  an `almalinux:9` container; the checks workflow only vets them.
- **The el9 and dkms specs run locally only in a container**, and the VM
  specs only in that VM, as [`docs/testing.md`](../../../docs/testing.md#running-it-locally)
  shows; the VM needs a built package, and AGENTS.md says to run it only
  when asked. A spec you write may run first in CI. Say so, and never report
  it as run.
- **Some tests skip**: `internal/bundle`'s `TestZip` under `-short`, and any
  test that calls `t.Skip`. Name what skipped.

## Writing a finding

Per finding: severity, `file:line`, what breaks, and the fix. **Blocking**:
the test can pass while the behaviour is broken, which is a wrong answer to
core question 1, 2, 3, 4 or 6, or an item in a kind file's Blocking list.
**Major**: it can fail, or pass, for a reason that is not the behaviour.
**Minor**: only the reader at failure time pays. Blocking first, then Major;
batch the Minor ones into one comment. Read each test the diff touches whole,
with the code it claims to test: a hunk that looks right can sit under a
comment that no longer holds.

```text
Blocking, signing/signer/handler_test.go:<line>. The refusal is asserted as
a 403 alone, so a request refused for another reason (a pull request's
ref rather than the key it asked for) passes. Assert the reason in the body
as well.
```

End the review with which checks ran and which did not, the el9 specs named
as not run unless they ran.

## The reader at failure time

From the Kubernetes sig-testing guide (kubernetes/community,
`contributors/devel/sig-testing/writing-good-e2e-tests.md`), the rules that
hold for every kind here:

- A failure message names what went wrong, with enough to start on.
  "Timeout" is not a message.
- Compare the values, not a boolean computed from them, so the failure prints
  both: `t.Errorf("got %q, want %q", ...)` in Go, a matcher in Gomega.
- Dump state only on failure. Output on a passing run is noise a reader has
  to scroll past to find the failing one.

These are **Minor**, and **Major** when a failure cannot be placed at all.
