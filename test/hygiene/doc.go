// Package hygiene checks the repository itself rather than code in it: that
// the files agents read are where each agent looks for them. Its checks are
// tests, run with go test in the checks workflow's lint job.
//
// It is a Go module of its own so that what it needs stays out of
// signing/go.mod. There, version selection could raise a module the
// signing functions also use, which changes their zip (signing's
// internal/bundle) and so makes a function release.
package hygiene
