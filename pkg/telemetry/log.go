package telemetry

import (
	"context"
	"fmt"
	"log/slog"
	"runtime"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/trace"
)

// runSpan is the root span of a CLI run (a cron job): records logged without
// a span in their context, e.g. with log.Printf, still carry its trace ID.
var runSpan atomic.Pointer[trace.SpanContext]

// SetRunSpan makes span the fallback of records logged without one. Only for
// one-shot commands, whose whole run is one trace.
func SetRunSpan(span trace.Span) {
	sc := span.SpanContext()
	runSpan.Store(&sc)
}

func spanContextOf(ctx context.Context) trace.SpanContext {
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		return sc
	}

	if sc := runSpan.Load(); sc != nil {
		return *sc
	}

	return trace.SpanContext{}
}

// Printf logs like log.Printf, with the trace and span IDs of ctx. It logs at
// error level when one of args is an error, at info level otherwise.
func Printf(ctx context.Context, format string, args ...any) {
	logf(ctx, levelOf(args), fmt.Sprintf(format, args...))
}

// Println logs like log.Println, with the trace and span IDs of ctx. It logs
// at error level when one of args is an error, at info level otherwise.
func Println(ctx context.Context, args ...any) {
	msg := fmt.Sprintln(args...)
	logf(ctx, levelOf(args), msg[:len(msg)-1])
}

func levelOf(args []any) slog.Level {
	for _, arg := range args {
		if _, ok := arg.(error); ok {
			return slog.LevelError
		}
	}

	return slog.LevelInfo
}

func logf(ctx context.Context, level slog.Level, msg string) {
	logger := slog.Default()
	if !logger.Enabled(ctx, level) {
		return
	}

	// The caller of Printf/Println is the source, not this file.
	var pcs [1]uintptr
	runtime.Callers(3, pcs[:])
	r := slog.NewRecord(time.Now(), level, msg, pcs[0])
	_ = logger.Handler().Handle(ctx, r)
}
