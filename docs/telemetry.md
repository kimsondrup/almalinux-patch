# Telemetry

With telemetry on, the functions and the CI runs send traces and logs to
Sentry over OpenTelemetry (OTLP), and the redeployer's runs check in with
Sentry Crons. It is off until `signing-admin telemetry` is given a Sentry
DSN; everything still logs to stdout (Scaleway Cockpit) either way.

Nothing is set up in Sentry by hand, and no Sentry credential is in GitHub.

## What goes where

```mermaid
flowchart LR
  subgraph github["GitHub Actions"]
    runs["finished runs of build, checks,<br/>function release (telemetry.yml)"]
    jobs["other jobs of this owner"]
  end
  subgraph scaleway["Scaleway"]
    signer["signer"]
    tele["telemetry function"]
    rd["redeployer"]
    cockpit[("Cockpit<br/>stdout logs")]
  end
  subgraph sentry["Sentry project"]
    traces[("traces")]
    logs[("logs")]
    crons[("Crons monitors")]
  end
  runs -- "OTLP + OIDC token" --> tele
  jobs -. "OTLP + OIDC token" .-> tele
  tele -- "OTLP + Sentry key" --> traces
  signer -- "our jobs' requests" --> traces & logs
  rd -- "every run" --> traces & logs
  rd -- "check-ins" --> crons
  signer & tele & rd --> cockpit
```

| From | What is sent to Sentry |
|---|---|
| signer | A trace and the log lines of every request whose token is verified and comes from a job of this repository's owner (`repository_owner_id`), whether the policy then allows it or not: a refusal of one of our own jobs is most likely our mistake. Requests without such a token are only logged to stdout. |
| telemetry | Refusals and failures for our own jobs' requests. |
| redeployer | A trace of every run (fetching and checking releases, each deploy) and its logs. A check-in of each [cron](function-releases.md#deploying-the-redeployer) run, to the monitor `kmod-cachefiles-redeployer-<cron>`, linked to the run's trace. |
| CI runs | [telemetry.yml](../.github/workflows/telemetry.yml) exports each finished run of the other workflows as a trace: the run, its jobs and their steps, with results and job annotations. |

Everything the functions send names the function and its release
(`service.name`, `service.version`) and the Go it was built with
(`process.runtime.version`, e.g. `go1.26.3`). Scaleway's list of runtimes
names only the minor version
([Functions runtimes](https://www.scaleway.com/en/docs/serverless-functions/reference-content/functions-runtimes/));
this names the patch release, as of the function's last build.

The CI export uses [dash0hq/otel-cicd-action](https://github.com/dash0hq/otel-cicd-action),
pinned by commit. It sends the run's metadata as GitHub's API gives it,
commit message and author included. It runs from `main` on `workflow_run`
and checks out nothing but `config.env`.

The signer's traces are not part of a CI run's trace, whose IDs the action
makes after the run. To find what the signer did for a job, search the
traces for the job's ID in `cicd.pipeline.task.run.id`, which the job's
span in the CI trace carries too.

## The telemetry function

The jobs send to the telemetry function at `TELEMETRY_URL`
([config.env](../config.env)) with an OIDC token of audience
`kmod-cachefiles-telemetry` as bearer token, so they need
`id-token: write`. The function holds Sentry's key and checks, failing fast
like the signer:

1. Telemetry is configured, else 503.
2. A bearer token of at most 16 KiB that verifies, else 401: the front
   door the signer has too ([signing.md](signing.md#how-the-signer-handles-a-request)).
3. The token's `repository_owner_id` is this repository's owner: any of
   the owner's repositories, branches, workflows and events, else 403.
4. `POST /v1/traces` or `/v1/logs`, `Content-Type`
   `application/x-protobuf` or `application/json`, `Content-Encoding` gzip
   or none, else 404, 405 or 415.
5. A body of at most 4 MiB, else 413.

It then builds a new request to Sentry: a URL fixed by its configuration,
the content type and encoding, Sentry's `x-sentry-auth` header and its own
user agent. Nothing else from the job's request goes on, so a job cannot
choose where the data goes or add headers. Sentry's status and body come
back to the job.

The token is for this function only: the signer refuses it (another
audience), and this function refuses the signer's. The function has no API
key and no access to the signing keys.

To send from another job, request a token and point any OTLP/HTTP exporter
at the function:

```sh
token=$(curl -fsS -H "Authorization: Bearer $ACTIONS_ID_TOKEN_REQUEST_TOKEN" \
  "$ACTIONS_ID_TOKEN_REQUEST_URL&audience=kmod-cachefiles-telemetry" | jq -re .value)
export OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
export OTEL_EXPORTER_OTLP_ENDPOINT=$TELEMETRY_URL
export OTEL_EXPORTER_OTLP_HEADERS="Authorization=Bearer%20$token"
```

GitHub's tokens are short-lived, so request one shortly before exporting.

## Sentry Crons

The redeployer reports each cron run to Sentry's HTTP check-in endpoint
([internal/cronmon](../signing/internal/cronmon/)): `in_progress` when it
starts, `ok` or `error` when it ends. Every check-in carries the monitor's
schedule, so Sentry creates and updates the monitors itself. Sentry raises
an issue when a run:

- fails
- is still in progress after 15 minutes
- has not started 30 minutes after its time

The `go-runtime` run fails on purpose while Scaleway offers a newer Go
runtime than the functions run, so its issue stays open, with the runtime
in the error, until [the go directive is raised](operations.md#a-new-go-runtime).

## Turning it on and off

Create a Sentry project and give its DSN (Project Settings > Client Keys) to
`signing-admin` on standard input; on a terminal it is not shown. From the
repository root:

```sh
go -C signing run ./cmd/signing-admin telemetry          # paste the DSN
go -C signing run ./cmd/signing-admin telemetry --off    # remove it again
```

Only what is made from the DSN is stored, as function secrets, and each
function is redeployed for them to apply:

| Secret | Value | On |
|---|---|---|
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `https://<host>/api/<project>/integration/otlp` | every function |
| `OTEL_EXPORTER_OTLP_HEADERS` | `x-sentry-auth=sentry%20sentry_key=<public key>` | every function |
| `CRON_MONITOR_URL` | `https://<host>/api/<project>/cron/{slug}/<public key>/` | redeployer |

The functions use the standard OpenTelemetry variables, so another OTLP
backend works by setting other values. For a new Sentry key, run
`signing-admin telemetry` again with the new DSN.

## What Sentry does not do

- Sentry takes OTLP traces and logs, not metrics
  ([OTLP](https://docs.sentry.io/concepts/otlp/)).
- Sentry drops span events, such as exceptions recorded on a span
  ([known limitations](https://docs.sentry.io/concepts/otlp/direct/traces/)),
  so the functions also log their errors.
- Whether OTLP data raises Sentry issues is not documented: neither page
  says (read 2026-12-04). The Crons monitors do raise them
  ([Job Monitoring](https://docs.sentry.io/product/crons/job-monitoring/)).
