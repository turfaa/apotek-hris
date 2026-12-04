package telemetry

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestTraceHandler_AddsTraceAndSpanIDs(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(traceHandler{slog.NewJSONHandler(&buf, nil)})

	tp := sdktrace.NewTracerProvider()
	ctx, span := tp.Tracer("test").Start(context.Background(), "op")
	defer span.End()

	logger.InfoContext(ctx, "hello")

	var record map[string]any
	if err := json.Unmarshal(buf.Bytes(), &record); err != nil {
		t.Fatalf("unmarshal log record: %s", err)
	}

	if got, want := record["trace_id"], span.SpanContext().TraceID().String(); got != want {
		t.Errorf("trace_id = %v, want %s", got, want)
	}
	if got, want := record["span_id"], span.SpanContext().SpanID().String(); got != want {
		t.Errorf("span_id = %v, want %s", got, want)
	}
}

func TestTraceHandler_NoSpan(t *testing.T) {
	var buf bytes.Buffer
	slog.New(traceHandler{slog.NewJSONHandler(&buf, nil)}).Info("hello")

	if bytes.Contains(buf.Bytes(), []byte("trace_id")) {
		t.Errorf("log without a span has a trace_id: %s", buf.String())
	}
}

func TestMiddleware_NamesSpanByRoute(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	r := chi.NewRouter()
	r.Use(Middleware)
	r.Get("/api/v1/employees/{id}", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })

	rec := httptest.NewRecorder()
	HTTPHandler(r).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/employees/42", nil))

	if rec.Header().Get(TraceIDHeader) == "" {
		t.Errorf("response has no %s header", TraceIDHeader)
	}

	spans := exporter.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("got %d spans, want 1", len(spans))
	}
	if got, want := spans[0].Name, "GET /api/v1/employees/{id}"; got != want {
		t.Errorf("span name = %q, want %q", got, want)
	}

	var route string
	for _, a := range spans[0].Attributes {
		if a.Key == attribute.Key("http.route") {
			route = a.Value.AsString()
		}
	}
	if route != "/api/v1/employees/{id}" {
		t.Errorf("http.route = %q, want /api/v1/employees/{id}", route)
	}
}
func TestPrintf_UsesRunSpanWithoutContextSpan(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(traceHandler{slog.NewJSONHandler(&buf, nil)}))
	t.Cleanup(func() {
		slog.SetDefault(prev)
		runSpan.Store(nil)
	})

	_, span := sdktrace.NewTracerProvider().Tracer("test").Start(context.Background(), "sales dump")
	SetRunSpan(span)

	Printf(context.Background(), "dumped %d sales", 3)
	Printf(context.Background(), "failed: %s", errors.New("boom"))

	lines := bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n"))
	if len(lines) != 2 {
		t.Fatalf("got %d log lines, want 2: %s", len(lines), buf.String())
	}

	for i, want := range []struct{ level, msg string }{{"INFO", "dumped 3 sales"}, {"ERROR", "failed: boom"}} {
		var record map[string]any
		if err := json.Unmarshal(lines[i], &record); err != nil {
			t.Fatal(err)
		}
		if record["level"] != want.level || record["msg"] != want.msg {
			t.Errorf("line %d = %v, want level %s msg %q", i, record, want.level, want.msg)
		}
		if record["trace_id"] != span.SpanContext().TraceID().String() {
			t.Errorf("line %d trace_id = %v, want the run's", i, record["trace_id"])
		}
	}
}

func TestRecoverer_Answers500(t *testing.T) {
	h := Recoverer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/boom", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", rec.Code)
	}
}

func TestTemporalityFor(t *testing.T) {
	for _, tc := range []struct {
		longRunning bool
		kind        sdkmetric.InstrumentKind
		want        metricdata.Temporality
	}{
		{true, sdkmetric.InstrumentKindCounter, metricdata.CumulativeTemporality},
		{true, sdkmetric.InstrumentKindHistogram, metricdata.CumulativeTemporality},
		{false, sdkmetric.InstrumentKindCounter, metricdata.DeltaTemporality},
		{false, sdkmetric.InstrumentKindHistogram, metricdata.DeltaTemporality},
		{false, sdkmetric.InstrumentKindObservableCounter, metricdata.DeltaTemporality},
		{false, sdkmetric.InstrumentKindUpDownCounter, metricdata.CumulativeTemporality},
		{false, sdkmetric.InstrumentKindObservableGauge, metricdata.CumulativeTemporality},
	} {
		if got := temporalityFor(tc.longRunning)(tc.kind); got != tc.want {
			t.Errorf("temporalityFor(%v)(%v) = %v, want %v", tc.longRunning, tc.kind, got, tc.want)
		}
	}
}
