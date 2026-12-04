package telemetry

import (
	"log/slog"
	"strconv"

	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"

	"github.com/kimsondrup/almalinux-patch/signing/internal/policy"
)

// JobAttributes describe the GitHub Actions job of a verified token. The
// IDs are integers, as on the CI traces' spans (telemetry.yml), so that one
// search finds both.
func JobAttributes(c policy.Claims) []attribute.KeyValue {
	run := "https://github.com/" + c.Repository + "/actions/runs/" + c.RunID
	kvs := []attribute.KeyValue{
		semconv.CICDPipelineNameKey.String(c.Workflow),
		number(semconv.CICDPipelineRunIDKey, c.RunID),
		semconv.CICDPipelineRunURLFullKey.String(run),
		attribute.String("github.repository", c.Repository),
		attribute.String("github.repository_id", c.RepositoryID),
		attribute.String("github.workflow_ref", c.WorkflowRef),
		attribute.String("github.job_workflow_ref", c.JobWorkflowRef),
		attribute.String("github.environment", c.Environment),
		attribute.String("github.event_name", c.EventName),
		attribute.String("github.ref", c.Ref),
		attribute.String("github.sha", c.SHA),
		number("github.run_id", c.RunID),
		number("github.run_attempt", c.RunAttempt),
		attribute.String("github.actor", c.Actor),
		attribute.String("github.runner_environment", c.RunnerEnvironment),
	}
	if job := c.CheckRunID.String(); job != "" {
		kvs = append(kvs,
			number(semconv.CICDPipelineTaskRunIDKey, job),
			semconv.CICDPipelineTaskRunURLFullKey.String(run+"/job/"+job))
	}
	return kvs
}

// number is a numeric claim as an integer attribute, or else a string.
func number(key attribute.Key, claim string) attribute.KeyValue {
	if n, err := strconv.ParseInt(claim, 10, 64); err == nil {
		return key.Int64(n)
	}
	return key.String(claim)
}

// LogArgs are attributes as slog arguments.
func LogArgs(kvs []attribute.KeyValue) []any {
	args := make([]any, len(kvs))
	for i, kv := range kvs {
		args[i] = slog.Any(string(kv.Key), kv.Value.AsInterface())
	}
	return args
}
