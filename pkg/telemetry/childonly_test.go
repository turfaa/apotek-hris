package telemetry

import (
	"context"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestChildOnly(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	tracer := ChildOnly(tp).Tracer("test")

	_, orphan := tracer.Start(context.Background(), "redis.dial")
	orphan.End()

	parentCtx, parent := tp.Tracer("test").Start(context.Background(), "GET /api/v1/drugs")
	_, child := tracer.Start(parentCtx, "get")
	child.End()
	parent.End()

	spans := exporter.GetSpans()
	if len(spans) != 2 {
		t.Fatalf("got %d spans, want the parent and its child only: %v", len(spans), spans.Snapshots())
	}
	if spans[0].Name != "get" || spans[0].Parent.SpanID() != parent.SpanContext().SpanID() {
		t.Errorf("child span = %q with parent %s, want \"get\" under the request", spans[0].Name, spans[0].Parent.SpanID())
	}
}
