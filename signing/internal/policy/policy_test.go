package policy

import (
	"strings"
	"testing"
)

func job(workflow, env string) Claims {
	ref := "kimsondrup/almalinux-patch/.github/workflows/" + workflow + "@refs/heads/main"
	return Claims{
		Repository:        "kimsondrup/almalinux-patch",
		RepositoryID:      "1482236917",
		RepositoryOwnerID: "8328984",
		Ref:               "refs/heads/main",
		RefType:           "branch",
		WorkflowRef:       ref,
		JobWorkflowRef:    ref,
		Environment:       env,
		EventName:         "schedule",
		RunnerEnvironment: "github-hosted",
	}
}

// TestKeyForClaims changes one claim of a job at a time. Whether a job may
// use the key a request names is the signer's check (signer: TestFailFast).
func TestKeyForClaims(t *testing.T) {
	build, publish, release, pages := job("build.yml", ""), job("build.yml", "publish"), job("release.yml", ""), job("build.yml", "github-pages")
	renamed := build
	renamed.Repository = "kimsondrup/renamed"
	renamed.WorkflowRef = "kimsondrup/renamed/.github/workflows/build.yml@refs/heads/main"
	renamed.JobWorkflowRef = renamed.WorkflowRef

	tests := []struct {
		name    string
		claims  func(c *Claims)
		base    Claims
		key     string
		wantErr string
	}{
		{name: "module in build job", base: build, key: "module"},
		{name: "rpm in publish job", base: publish, key: "rpm"},
		{name: "release in release workflow", base: release, key: "release"},
		{name: "renamed repository keeps working", base: renamed, key: "module"},
		{name: "push", base: build, key: "module", claims: func(c *Claims) { c.EventName = "push" }},
		{name: "manual run", base: build, key: "module", claims: func(c *Claims) { c.EventName = "workflow_dispatch" }},

		{name: "pages deploy job", base: pages, wantErr: `no key for workflow kimsondrup/almalinux-patch/.github/workflows/build.yml@refs/heads/main (job kimsondrup/almalinux-patch/.github/workflows/build.yml@refs/heads/main) in environment "github-pages"`},
		{name: "other repository", base: build, claims: func(c *Claims) { c.RepositoryID = "1" }, wantErr: "repository kimsondrup/almalinux-patch (id 1, owner id 8328984) is not allowed"},
		{name: "other owner", base: build, claims: func(c *Claims) { c.RepositoryOwnerID = "1" }, wantErr: "repository kimsondrup/almalinux-patch (id 1482236917, owner id 1) is not allowed"},
		{name: "fork pull request", base: build, claims: func(c *Claims) {
			c.Ref, c.EventName = "refs/pull/1/merge", "pull_request"
		}, wantErr: "ref refs/pull/1/merge (branch) is not refs/heads/main"},
		{name: "other branch", base: build, claims: func(c *Claims) {
			c.Ref = "refs/heads/renovate/x"
			c.WorkflowRef = strings.Replace(c.WorkflowRef, "refs/heads/main", c.Ref, 1)
			c.JobWorkflowRef = c.WorkflowRef
		}, wantErr: "ref refs/heads/renovate/x (branch) is not refs/heads/main"},
		{name: "tag named main", base: build, claims: func(c *Claims) { c.RefType = "tag" }, wantErr: "ref refs/heads/main (tag) is not refs/heads/main"},
		{name: "pull_request_target on main", base: build, claims: func(c *Claims) { c.EventName = "pull_request_target" }, wantErr: `event "pull_request_target" is not allowed`},
		{name: "workflow_run", base: build, claims: func(c *Claims) { c.EventName = "workflow_run" }, wantErr: `event "workflow_run" is not allowed`},
		{name: "self-hosted runner", base: build, claims: func(c *Claims) { c.RunnerEnvironment = "self-hosted" }, wantErr: `runner environment "self-hosted" is not github-hosted`},
		{name: "reusable workflow from elsewhere", base: build, claims: func(c *Claims) {
			c.JobWorkflowRef = "evil/repo/.github/workflows/build.yml@refs/heads/main"
		}, wantErr: `no key for workflow kimsondrup/almalinux-patch/.github/workflows/build.yml@refs/heads/main (job evil/repo/.github/workflows/build.yml@refs/heads/main) in environment ""`},
		{name: "workflow from other branch", base: build, claims: func(c *Claims) {
			c.WorkflowRef = "kimsondrup/almalinux-patch/.github/workflows/build.yml@refs/heads/dev"
		}, wantErr: `no key for workflow kimsondrup/almalinux-patch/.github/workflows/build.yml@refs/heads/dev (job kimsondrup/almalinux-patch/.github/workflows/build.yml@refs/heads/main) in environment ""`},
		{name: "other workflow file", base: build, claims: func(c *Claims) {
			c.WorkflowRef = "kimsondrup/almalinux-patch/.github/workflows/test.yml@refs/heads/main"
			c.JobWorkflowRef = c.WorkflowRef
		}, wantErr: `no key for workflow kimsondrup/almalinux-patch/.github/workflows/test.yml@refs/heads/main (job kimsondrup/almalinux-patch/.github/workflows/test.yml@refs/heads/main) in environment ""`},
		{name: "empty repository name", base: build, claims: func(c *Claims) {
			c.Repository = ""
			c.WorkflowRef = "/.github/workflows/build.yml@refs/heads/main"
			c.JobWorkflowRef = c.WorkflowRef
		}, wantErr: `token has no repository claim`},
		{name: "empty claims", base: Claims{}, wantErr: "repository  (id , owner id ) is not allowed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := tt.base
			if tt.claims != nil {
				tt.claims(&c)
			}
			key, err := Default.KeyFor(c)
			switch {
			case tt.wantErr == "" && (err != nil || key != tt.key):
				t.Fatalf("got key %q, %v; want %q", key, err, tt.key)
			case tt.wantErr != "" && (err == nil || err.Error() != tt.wantErr):
				t.Fatalf("got key %q, %v; want the error %q", key, err, tt.wantErr)
			}
		})
	}
}

func TestKeyFor(t *testing.T) {
	for _, tt := range []struct {
		claims Claims
		want   string
	}{
		{job("build.yml", ""), "module"},
		{job("build.yml", "publish"), "rpm"},
		{job("release.yml", ""), "release"},
		{job("release.yml", "publish"), ""},
		{job("function-release.yml", ""), "release"},
		{job("function-release.yml", "publish"), ""},
		{job("build.yml", "github-pages"), ""},
		{job("ci.yml", ""), ""},
	} {
		got, err := Default.KeyFor(tt.claims)
		if got != tt.want || (tt.want == "") != (err != nil) {
			t.Errorf("KeyFor(%s, %q) = %q, %v; want %q", tt.claims.WorkflowRef, tt.claims.Environment, got, err, tt.want)
		}
	}
}
