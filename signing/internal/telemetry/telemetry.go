// Package telemetry sends the functions' traces and logs over OTLP/HTTP. It
// is configured only by the standard OTEL_* variables
// (OTEL_EXPORTER_OTLP_ENDPOINT, OTEL_EXPORTER_OTLP_HEADERS, ...), which
// "signing-admin telemetry" sets as secrets. Without
// OTEL_EXPORTER_OTLP_ENDPOINT it is off: both loggers write to stdout only
// and the tracer records nothing.
//
// Callers choose what leaves the function: Local logs to stdout only,
// Exported to stdout and OTLP. Which of the signer's requests are exported
// is decided in its ServeHTTP.
package telemetry

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"time"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// Scope is the instrumentation scope of everything the functions record.
const Scope = "github.com/kimsondrup/almalinux-patch/signing"

// Telemetry holds the loggers and the tracer of one function.
type Telemetry struct {
	Local    *slog.Logger // stdout
	Exported *slog.Logger // stdout and, when configured, OTLP
	Tracer   trace.Tracer
	flush    func(context.Context) error
}

// Off is telemetry that only logs to stdout.
func Off() *Telemetry {
	local := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	return &Telemetry{Local: local, Exported: local, Tracer: noop.NewTracerProvider().Tracer(Scope)}
}

// newResource describes the function: its name and release, and the Go it
// was built with (process.runtime.version), which shows the patch release
// of Scaleway's runtime.
func newResource(ctx context.Context, service, version string) (*resource.Resource, error) {
	return resource.New(ctx,
		resource.WithFromEnv(),
		resource.WithTelemetrySDK(),
		resource.WithProcessRuntimeName(),
		resource.WithProcessRuntimeVersion(),
		resource.WithAttributes(
			semconv.ServiceName(service),
			semconv.ServiceVersion(version),
			semconv.DeploymentEnvironmentNameProduction,
		),
	)
}

// New sets up telemetry for service (e.g. "kmod-cachefiles-signer") at
// version from the OTEL_* variables. A configuration that does not work is
// logged and leaves telemetry off; it never stops the function.
func New(ctx context.Context, service, version string) *Telemetry {
	t := Off()
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" {
		return t
	}
	res, err := newResource(ctx, service, version)
	if err != nil {
		t.Local.Error("telemetry off", "error", err.Error())
		return t
	}
	traces, err := otlptracehttp.New(ctx)
	if err != nil {
		t.Local.Error("telemetry off", "error", err.Error())
		return t
	}
	logs, err := otlploghttp.New(ctx)
	if err != nil {
		t.Local.Error("telemetry off", "error", err.Error())
		return t
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(traces), sdktrace.WithResource(res))
	lp := sdklog.NewLoggerProvider(sdklog.WithProcessor(sdklog.NewBatchProcessor(logs)), sdklog.WithResource(res))
	t.Tracer = tp.Tracer(Scope)
	t.Exported = slog.New(slog.NewMultiHandler(t.Local.Handler(), otelslog.NewHandler(Scope, otelslog.WithLoggerProvider(lp))))
	t.flush = func(ctx context.Context) error {
		return errors.Join(tp.ForceFlush(ctx), lp.ForceFlush(ctx))
	}
	return t
}

// Flush sends what is buffered, waiting at most 3 seconds: a function can be
// frozen as soon as it has answered.
func (t *Telemetry) Flush(ctx context.Context) {
	if t.flush == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err := t.flush(ctx); err != nil {
		t.Local.Warn("sending telemetry failed", "error", err.Error())
	}
}
