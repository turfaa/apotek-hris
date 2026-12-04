// Package telemetry sets up OpenTelemetry tracing and metrics, and structured
// logging correlated with traces.
//
// Traces and metrics are exported over OTLP/HTTP, configured by the standard
// OTEL_* environment variables (OTEL_EXPORTER_OTLP_ENDPOINT,
// OTEL_SERVICE_NAME, OTEL_RESOURCE_ATTRIBUTES, OTEL_TRACES_SAMPLER, ...).
// When no OTLP endpoint is set, or OTEL_SDK_DISABLED is true, nothing is
// exported and the global providers stay no-ops, so local runs need no
// collector.
//
// Logs are written to stderr as JSON (LOG_FORMAT=text for local runs) at
// LOG_LEVEL (debug, info, warn, error; default info). Records logged with a
// context carry the trace_id and span_id of its span.
package telemetry

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"os"
	"strings"

	"go.opentelemetry.io/contrib/instrumentation/runtime"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"
)

// ServiceName is the default service.name, used unless OTEL_SERVICE_NAME is set.
const ServiceName = "apotek-hris"

// ScopeName is the instrumentation scope of this service's own tracers and meters.
const ScopeName = "github.com/turfaa/apotek-hris"

// Tracer is the tracer of this service's own spans.
func Tracer() trace.Tracer { return otel.Tracer(ScopeName) }

// Setup configures logging and, when an OTLP endpoint is configured, the
// global tracer and meter providers. command names what this process runs,
// e.g. "serve" or "attendance increase-quota", and is recorded as the apotek.command
// resource attribute. longRunning says whether the process serves until
// stopped (a server, a consumer) or runs once (a cron job): see
// temporalityFor. The returned shutdown flushes pending telemetry; call it
// before the process exits, which matters most for short-lived cron jobs.
func Setup(ctx context.Context, command string, longRunning bool) (shutdown func(context.Context) error, err error) {
	setupLogging()

	// W3C trace context is always propagated, even when nothing is exported,
	// so traces stay whole across services.
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))

	if !exportEnabled() {
		slog.Debug("OpenTelemetry export disabled: no OTLP endpoint configured")
		return func(context.Context) error { return nil }, nil
	}

	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
		slog.Warn("OpenTelemetry error", "error", err)
	}))

	res, err := resource.Merge(
		resource.Default(),
		resource.NewSchemaless(
			semconv.ServiceName(ServiceName),
			attribute.String("apotek.command", command),
		),
	)
	if err != nil {
		return nil, fmt.Errorf("build resource: %w", err)
	}
	// Merged last so OTEL_SERVICE_NAME and OTEL_RESOURCE_ATTRIBUTES win.
	res, err = resource.Merge(res, resource.Environment())
	if err != nil {
		return nil, fmt.Errorf("merge resource from environment: %w", err)
	}

	traceExporter, err := otlptracehttp.New(ctx)
	if err != nil {
		return nil, fmt.Errorf("create trace exporter: %w", err)
	}
	tracerProvider := sdktrace.NewTracerProvider(
		sdktrace.WithResource(res),
		sdktrace.WithBatcher(traceExporter),
	)

	metricExporter, err := otlpmetrichttp.New(ctx,
		otlpmetrichttp.WithTemporalitySelector(temporalityFor(longRunning)),
	)
	if err != nil {
		return nil, fmt.Errorf("create metric exporter: %w", err)
	}
	meterProvider := sdkmetric.NewMeterProvider(
		sdkmetric.WithResource(res),
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metricExporter)),
	)

	otel.SetTracerProvider(tracerProvider)
	otel.SetMeterProvider(meterProvider)

	// A run of a few seconds has no runtime behavior worth a series.
	if longRunning {
		if err := runtime.Start(); err != nil {
			slog.Warn("Starting Go runtime metrics", "error", err)
		}
	}

	return func(ctx context.Context) error {
		return errors.Join(
			tracerProvider.Shutdown(ctx),
			meterProvider.Shutdown(ctx),
		)
	}, nil
}

func exportEnabled() bool {
	if strings.EqualFold(os.Getenv("OTEL_SDK_DISABLED"), "true") {
		return false
	}

	return os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" ||
		os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") != ""
}

func setupLogging() {
	var level slog.Level
	if err := level.UnmarshalText([]byte(os.Getenv("LOG_LEVEL"))); err != nil {
		level = slog.LevelInfo
	}

	opts := &slog.HandlerOptions{Level: level}

	var handler slog.Handler
	if strings.EqualFold(os.Getenv("LOG_FORMAT"), "text") {
		handler = slog.NewTextHandler(os.Stderr, opts)
	} else {
		handler = slog.NewJSONHandler(os.Stderr, opts)
	}

	// Also routes the standard library log package (log.Printf) through the
	// handler, at info level.
	slog.SetDefault(slog.New(traceHandler{handler}))
	log.SetFlags(0)
}

// traceHandler adds the trace and span IDs of the record's context or, when
// it has no span, of the CLI run (see SetRunSpan).
type traceHandler struct{ slog.Handler }

func (h traceHandler) Handle(ctx context.Context, r slog.Record) error {
	if sc := spanContextOf(ctx); sc.IsValid() {
		r.AddAttrs(
			slog.String("trace_id", sc.TraceID().String()),
			slog.String("span_id", sc.SpanID().String()),
		)
	}

	return h.Handler.Handle(ctx, r)
}

func (h traceHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return traceHandler{h.Handler.WithAttrs(attrs)}
}

func (h traceHandler) WithGroup(name string) slog.Handler {
	return traceHandler{h.Handler.WithGroup(name)}
}

// temporalityFor chooses how sums and histograms are exported.
//
// A long-running process exports cumulative totals, which Prometheus expects.
// A one-shot run exports only what it counted itself (delta), usually once,
// on exit: the collector adds the runs of each cron job into one cumulative
// series (deltatocumulative), so they read as one counter in Prometheus
// rather than one series of a single sample per run, which rate() cannot
// read, and which would grow Prometheus' memory with every run.
// Up-down counters stay cumulative: they are current values.
func temporalityFor(longRunning bool) sdkmetric.TemporalitySelector {
	if longRunning {
		return sdkmetric.DefaultTemporalitySelector
	}

	return func(kind sdkmetric.InstrumentKind) metricdata.Temporality {
		switch kind {
		case sdkmetric.InstrumentKindUpDownCounter, sdkmetric.InstrumentKindObservableUpDownCounter, sdkmetric.InstrumentKindGauge, sdkmetric.InstrumentKindObservableGauge:
			return metricdata.CumulativeTemporality
		default:
			return metricdata.DeltaTemporality
		}
	}
}
