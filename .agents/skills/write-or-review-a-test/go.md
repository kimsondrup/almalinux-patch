# Go unit tests

Part of [`write-or-review-a-test`](SKILL.md): read its core questions first.
This file is what is particular to a Go unit test in `signing/` or
`test/hygiene/`.

## The mutation

```sh
$EDITOR signing/internal/<pkg>/<file>.go               # break the one behaviour
(cd signing && go test ./internal/<pkg>/ -run <TestName>)  # must fail, naming your reason
$EDITOR signing/internal/<pkg>/<file>.go               # put it back, by an inverse edit
```

A check of the repository itself (`test/hygiene`) is proven twice: its own
tests break a fixture in each way it must refuse, and breaking the
repository (a skill copied instead of linked) fails the check of the real
tree.

## The shape

- **Table-driven, with literal `want` values.** An expectation the code under
  test computed passes whatever that code does.
- **A fake records what it was asked, and the test compares the whole
  record**, as the redeployer's tests do with every deploy, wait and
  redeploy they ask of Scaleway: one call checked out of several passes
  when the others are wrong.
- **No network, no real credentials.** A server is `httptest`; a key that
  stands in for one in Key Manager is `internal/testkeys`. The token tests
  (`internal/ghtoken`) sign tokens with keys they generate and include
  forged ones; the handlers' tests replace `Verify` with a map from token
  strings to claims.
- **A test writes only under `t.TempDir()`.**
- **A refusal is asserted by its reason**, not by the status code or a
  non-nil error alone: the signer answers 401 and 403 for many different
  reasons.
