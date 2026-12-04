package database

import (
	"context"
	"fmt"
	"log/slog"
	"maps"

	pgxdecimal "github.com/jackc/pgx-shopspring-decimal"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/jackc/pgx/v5/tracelog"
	"github.com/jmoiron/sqlx"
	pgxslog "github.com/mcosta74/pgx-slog"

	"github.com/exaring/otelpgx"

	"github.com/turfaa/apotek-hris/pkg/telemetry"
)

func NewPostgresConnection(ctx context.Context, config Config) (*sqlx.DB, error) {
	dsn := fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=%s",
		config.User, config.Password, config.Host, config.Port, config.DBName, config.SSLMode)

	poolConfig, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse database config: %w", err)
	}

	poolConfig.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		pgxdecimal.Register(conn.TypeMap())
		return nil
	}

	logLevel := tracelog.LogLevelWarn
	if config.LogLevel != "" {
		logLevel, err = tracelog.LogLevelFromString(config.LogLevel)
		if err != nil {
			return nil, fmt.Errorf("parse database log level: %w", err)
		}
	}

	poolConfig.ConnConfig.Tracer = multitracer.New(
		// Statements are recorded without their arguments, which hold
		// salary and bank account data. Only under a request's or job's span:
		// health-check pings and the pool's own connections would each be a
		// trace of their own.
		otelpgx.NewTracer(
			otelpgx.WithTrimSQLInSpanName(),
			otelpgx.WithTracerProvider(telemetry.ChildOnly(nil)),
		),
		&tracelog.TraceLog{
			Logger:   withoutArgs{pgxslog.NewLogger(slog.Default())},
			LogLevel: logLevel,
			Config:   tracelog.DefaultTraceLogConfig(),
		},
	)

	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		return nil, fmt.Errorf("create database pool: %w", err)
	}

	if err := otelpgx.RecordStats(pool); err != nil {
		return nil, fmt.Errorf("record database pool stats: %w", err)
	}

	stdDB := stdlib.OpenDBFromPool(pool)

	db := sqlx.NewDb(stdDB, "pgx")
	if err := db.PingContext(ctx); err != nil {
		return nil, fmt.Errorf("ping database: %w", err)
	}

	return db, nil
}

// withoutArgs drops the arguments of logged statements, which hold salary and
// bank account data.
type withoutArgs struct{ tracelog.Logger }

func (l withoutArgs) Log(ctx context.Context, level tracelog.LogLevel, msg string, data map[string]any) {
	if _, ok := data["args"]; ok {
		data = maps.Clone(data)
		delete(data, "args")
	}

	l.Logger.Log(ctx, level, msg, data)
}
