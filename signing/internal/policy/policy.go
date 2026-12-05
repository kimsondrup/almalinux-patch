// Package policy decides which GitHub Actions jobs may sign with which key.
//
// The signer function sees only a digest, never what it signs, so the
// only protection is who may ask. Each key belongs to exactly one kind of
// job on main, told apart by the workflow file and the GitHub environment
// of the job:
//
//	rpm      build.yml, environment "publish"  (the publish job)
//	module   build.yml, no environment         (the sign job)
//	release  release.yml, no environment       (signer releases)
//
// A job in any other environment (such as the github-pages deploy job) gets
// nothing. The rules are compiled in: changing them takes a reviewed commit
// and a signed release.
package policy

import (
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"
)

// Claims are the GitHub Actions OIDC token claims the policy reads, plus a
// few that are only logged. See
// https://docs.github.com/en/actions/reference/security/oidc#oidc-token-claims
type Claims struct {
	Subject           string `json:"sub"`
	Repository        string `json:"repository"`
	RepositoryID      string `json:"repository_id"`
	RepositoryOwnerID string `json:"repository_owner_id"`
	Ref               string `json:"ref"`
	RefType           string `json:"ref_type"`
	WorkflowRef       string `json:"workflow_ref"`
	JobWorkflowRef    string `json:"job_workflow_ref"`
	Environment       string `json:"environment"`
	EventName         string `json:"event_name"`
	RunnerEnvironment string `json:"runner_environment"`

	// logged only
	SHA        string `json:"sha"`
	RunID      string `json:"run_id"`
	RunAttempt string `json:"run_attempt"`
	Actor      string `json:"actor"`
	Workflow   string `json:"workflow"` // the workflow's name
	// The job's ID, as a string or a number: a claim that does not decode
	// fails the whole token.
	CheckRunID json.Number `json:"check_run_id"`
}

// WorkflowFile is the file name of the workflow the job belongs to, such as
// build.yml, from workflow_ref; "" without one.
func (c Claims) WorkflowFile() string {
	file, _, _ := strings.Cut(c.WorkflowRef, "@")
	if file == "" {
		return ""
	}
	return path.Base(file)
}

// Rule gives one key to one workflow file in one environment ("" for none).
type Rule struct {
	Key         string
	Workflow    string // path in the repository, e.g. .github/workflows/build.yml
	Environment string
}

// Policy holds what every signing job must match, and the key rules.
type Policy struct {
	RepositoryID      string
	RepositoryOwnerID string
	Ref               string
	Events            []string
	Rules             []Rule
}

// Default is the policy of the kimsondrup/almalinux-patch repository. The
// repository is matched by its numeric IDs, which survive a rename and
// cannot be taken over by a new repository of the same name.
var Default = Policy{
	RepositoryID:      "1482236917",
	RepositoryOwnerID: "8328984",
	Ref:               "refs/heads/main",
	Events:            []string{"push", "schedule", "workflow_dispatch"},
	Rules: []Rule{
		{Key: "rpm", Workflow: ".github/workflows/build.yml", Environment: "publish"},
		{Key: "module", Workflow: ".github/workflows/build.yml"},
		{Key: "release", Workflow: ".github/workflows/release.yml"},
		// release.yml's next name. Without it, the release that renames the
		// workflow cannot be signed: the signer that signs it is the one
		// deployed before it.
		{Key: "release", Workflow: ".github/workflows/function-release.yml"},
	},
}

// KeyFor returns the one key the job described by c may sign with, or an
// error that says which check failed. It needs nothing but the verified
// token's claims.
func (p Policy) KeyFor(c Claims) (string, error) {
	switch {
	case c.RepositoryID != p.RepositoryID || c.RepositoryOwnerID != p.RepositoryOwnerID:
		return "", fmt.Errorf("repository %s (id %s, owner id %s) is not allowed", c.Repository, c.RepositoryID, c.RepositoryOwnerID)
	case c.Ref != p.Ref || c.RefType != "branch":
		return "", fmt.Errorf("ref %s (%s) is not %s", c.Ref, c.RefType, p.Ref)
	case !slices.Contains(p.Events, c.EventName):
		return "", fmt.Errorf("event %q is not allowed", c.EventName)
	case c.RunnerEnvironment != "github-hosted":
		return "", fmt.Errorf("runner environment %q is not github-hosted", c.RunnerEnvironment)
	case c.Repository == "":
		return "", fmt.Errorf("token has no repository claim")
	}
	// workflow_ref is the workflow that was started; job_workflow_ref is the
	// file that defines the job, which differs for reusable workflows. Both
	// must be the rule's workflow on the allowed ref.
	for _, r := range p.Rules {
		want := c.Repository + "/" + r.Workflow + "@" + p.Ref
		if c.WorkflowRef == want && c.JobWorkflowRef == want && c.Environment == r.Environment {
			return r.Key, nil
		}
	}
	return "", fmt.Errorf("no key for workflow %s (job %s) in environment %q", c.WorkflowRef, c.JobWorkflowRef, c.Environment)
}
