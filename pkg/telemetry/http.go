package telemetry

import (
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"
)

// TraceIDHeader is the response header carrying the request's trace ID, so a
// failed request seen in the dashboard can be looked up in Grafana.
const TraceIDHeader = "X-Trace-Id"

// HTTPHandler wraps the server handler with OpenTelemetry: a server span per
// request, continuing the caller's trace, and the http.server.* metrics.
// Use Middleware inside it to name spans and metrics by route.
func HTTPHandler(h http.Handler) http.Handler {
	return otelhttp.NewHandler(h, "http.server",
		otelhttp.WithFilter(func(r *http.Request) bool {
			return r.URL.Path != "/health" && !strings.HasPrefix(r.URL.Path, "/docs")
		}),
	)
}

// HTTPTransport wraps an outgoing transport (nil means
// http.DefaultTransport) with a client span per request, trace context
// propagation and the http.client.* metrics.
func HTTPTransport(base http.RoundTripper, opts ...otelhttp.Option) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}

	return otelhttp.NewTransport(base, opts...)
}

// Recoverer answers 500 to a request whose handler panicked, and logs the
// panic and its stack as JSON with the request's trace ID, where chi's
// middleware.Recoverer prints plain text.
func Recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			recovered := recover()
			if recovered == nil {
				return
			}
			if recovered == http.ErrAbortHandler {
				// Aborts the response on purpose: let net/http handle it.
				panic(recovered)
			}

			ctx := r.Context()
			err := fmt.Errorf("panic: %v", recovered)

			span := trace.SpanFromContext(ctx)
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())

			slog.ErrorContext(ctx, "Handler panicked", "error", err, "stack", string(debug.Stack()))
			if r.Header.Get("Connection") != "Upgrade" {
				w.WriteHeader(http.StatusInternalServerError)
			}
		}()

		next.ServeHTTP(w, r)
	})
}

// Middleware names the request's span and metrics after its chi route
// pattern (e.g. "GET /api/v1/employees/{id}"), returns the trace ID in
// X-Trace-Id and logs the request. It replaces chi's middleware.Logger.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ctx := r.Context()
		span := trace.SpanFromContext(ctx)

		if sc := span.SpanContext(); sc.IsValid() {
			w.Header().Set(TraceIDHeader, sc.TraceID().String())
		}

		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		next.ServeHTTP(ww, r)

		route := "unmatched"
		if rctx := chi.RouteContext(ctx); rctx != nil && rctx.RoutePattern() != "" {
			route = rctx.RoutePattern()
		}

		status := ww.Status()
		if status == 0 {
			status = http.StatusOK
		}

		span.SetName(r.Method + " " + route)
		span.SetAttributes(semconv.HTTPRoute(route))
		if labeler, ok := otelhttp.LabelerFromContext(ctx); ok {
			labeler.Add(semconv.HTTPRoute(route))
		}

		level := slog.LevelInfo
		switch {
		case r.URL.Path == "/health":
			level = slog.LevelDebug
		case status >= http.StatusInternalServerError:
			level = slog.LevelError
		case status >= http.StatusBadRequest:
			level = slog.LevelWarn
		}

		slog.LogAttrs(ctx, level, "HTTP request",
			slog.String("http.method", r.Method),
			slog.String("http.route", route),
			slog.String("url.path", r.URL.Path),
			slog.Int("http.status_code", status),
			slog.Float64("duration_ms", float64(time.Since(start).Microseconds())/1000),
			slog.Int("http.response_size", ww.BytesWritten()),
			slog.String("client.address", r.RemoteAddr),
			slog.String("request_id", middleware.GetReqID(ctx)),
		)
	})
}
