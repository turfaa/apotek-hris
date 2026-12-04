package hris

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/turfaa/apotek-hris/cmd/attendance"
	"github.com/turfaa/apotek-hris/pkg/telemetry"

	"github.com/spf13/cobra"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

var (
	configFiles []string

	rootCmd = &cobra.Command{
		Use:   "apotek-hris",
		Short: "Apotek HRIS - Human Resource Information System",
		Long:  `A comprehensive HRIS system for managing pharmacy staff and operations.`,
	}
)

func init() {
	rootCmd.PersistentFlags().StringSliceVarP(&configFiles, "config", "c", []string{"config/config.yaml", "config/secret.yaml"}, "config file paths")
	rootCmd.AddCommand(attendance.Command())
}

func Execute() error {
	command := commandName(os.Args[1:])
	longRunning := command == "serve"

	shutdown, err := telemetry.Setup(context.Background(), command, longRunning)
	if err != nil {
		slog.Error("Setting up telemetry, continuing without it", "error", err)
		shutdown = func(context.Context) error { return nil }
	}

	// Every CLI run but the server is one trace, its logs included. The
	// server's requests are traces of their own.
	ctx := context.Background()
	var span trace.Span
	if !longRunning {
		ctx, span = telemetry.Tracer().Start(ctx, command)
		telemetry.SetRunSpan(span)
	}

	err = rootCmd.ExecuteContext(ctx)

	if span != nil {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := shutdown(shutdownCtx); err != nil {
		slog.Warn("Flushing telemetry", "error", err)
	}

	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return err
	}
	return nil
}

// commandName is the subcommand args run, e.g. "attendance increase-quota",
// without flags.
func commandName(args []string) string {
	cmd, _, err := rootCmd.Find(args)
	if err != nil || cmd == rootCmd {
		return "root"
	}

	return strings.TrimSpace(strings.TrimPrefix(cmd.CommandPath(), rootCmd.CommandPath()))
}
