# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project Overview

Apotek HRIS is a pharmacy Human Resource Information System built with Go. The system manages employees, work logs, attendance tracking, and salary calculations with support for static and additional salary components.

The application uses:
- **Go 1.27.1** with standard library patterns
- **PostgreSQL** database with pgx driver (v5)
- **Chi router** for HTTP routing
- **Cobra** for CLI commands
- **Viper** for configuration management
- **golang-migrate** for database migrations
- **shopspring/decimal** for precise decimal arithmetic (salary calculations)
- **Asia/Jakarta timezone** set globally in main.go

## Common Commands

### Running the Server
```bash
go run . serve                                    # Run with default config files
go run . serve -c config/custom.yaml              # Run with custom config
```

### Database Migrations
```bash
go run . migrate up                               # Apply all pending migrations
go run . migrate down                             # Rollback last migration
go run . migrate create <name>                    # Create new migration files
```

### API Documentation
```bash
# Interactive API docs (Redoc)
open http://localhost:8080/docs                   # View interactive API docs in browser

# OpenAPI spec is served at /docs/openapi.yaml
curl http://localhost:8080/docs/openapi.yaml      # View OpenAPI spec
```

The OpenAPI specification (v3.1.0) is defined in `docs/openapi.yaml`.

The spec and a Redoc page (`docs/index.html`, Redoc loaded from cdn.redoc.ly) are embedded into the binary by the `docs` package and served at `/docs`.

### Development
```bash
go build                                          # Build binary
go test ./...                                     # Run all tests
go mod tidy                                       # Clean up dependencies
```

### Docker
```bash
docker build -t apotek-hris .                     # Build image
docker run -p 8080:8080 apotek-hris               # Run container
```

## Version Control with Jujutsu

**IMPORTANT**: This project uses Jujutsu (jj) as the version control system, NOT git.

### Workflow Rules
1. **Always start from an empty change**: Use `jj new` before beginning work
2. **Always create an empty change after finishing**: Use `jj new` after committing to prepare for next work
3. **Never push unless explicitly requested**: Do not run `jj git push` unless the user asks
4. **Always add co-author in commit messages**: Every commit must end with `Co-Authored-By: Claude <model-name> <noreply@anthropic.com>` where `<model-name>` is the actual Claude model being used (e.g., "Claude Sonnet 4.5", "Claude Opus 4.5")
5. Use jj commands for all version control operations

### Common jj Commands
```bash
jj new                                            # Create new empty change to work in
jj status                                         # Show status of current change
jj diff                                           # Show diff of current change
jj describe -m "message"                          # Add description to current change
jj log                                            # View change history
jj squash                                         # Squash current change into parent
jj abandon                                        # Abandon current empty change
```

### Commit Message Format
Always include the co-author line at the end of commit messages with the actual model being used:

```bash
jj describe -m "$(cat <<'EOF'
feat: add new feature

Description of the changes made.

Co-Authored-By: Claude Sonnet 4.5 <noreply@anthropic.com>
EOF
)"
```

### Before Starting Any Work
Always create a new empty change first:
```bash
jj new
```

This ensures clean separation of changes and follows the project's workflow conventions.

## Architecture

### Project Structure

```
.
├── cmd/hris/           # CLI commands (serve, migrate)
├── internal/           # Domain modules (not importable by other projects)
│   ├── hris/          # Employee, WorkType, WorkLog management
│   ├── attendance/    # Attendance tracking and types
│   ├── salary/        # Salary calculation and components
│   └── config/        # Configuration loading
├── pkg/               # Reusable packages
│   ├── database/      # PostgreSQL connection setup
│   ├── server/        # HTTP server initialization and routing
│   ├── httpx/         # HTTP response helpers
│   ├── timex/         # Time utilities (Month type)
│   ├── validatorx/    # Validation helpers
│   └── slicex/        # Slice utilities
└── migrations/        # SQL migration files
```

### Domain Modules

Each domain module (hris, attendance, salary) follows a consistent layered architecture:

1. **router.go**: Defines HTTP routes using Chi router
2. **handler.go**: HTTP request/response handling, validation
3. **service.go**: Business logic layer
4. **db.go**: Database operations (queries, transactions)
5. **models.go**: Domain models and request/response types

**Dependency flow**: Handler → Service → DB

The `salary` module depends on both `hris` and `attendance` services for calculating total salary. It also posts salary snapshots to the Vmedis journal (`journal_*.go`) through vmedis-proxy-api (`pkg/vmedisproxy`), HRIS's only outbound HTTP client. Its DB tests run against Postgres when `HRIS_TEST_POSTGRES_URL` is set (e.g. `postgres://postgres:test@localhost:55432/hris?sslmode=disable`), and are skipped otherwise.

### Key Architectural Patterns

#### Configuration Management
- Configuration files: `config/config.yaml` and `config/secret.yaml`
- Multiple config files are merged via Viper's `MergeInConfig`
- `AutomaticEnv` is on, but there is no key replacer, so nested keys (e.g. `vmedis_proxy.base_url`) can't be set from env vars: put settings in `config.yaml`
- Defaults for keys the files don't set are in `defaults` in `internal/config/config.go`
- Config loading happens in commands, not in main.go

#### Database Layer
- Uses `sqlx.DB` for enhanced SQL operations
- Connection pool managed via pgx/v5 with custom configuration
- Decimal types registered via `pgx-shopspring-decimal` for precise calculations
- Statements are traced with OpenTelemetry (`otelpgx`, without arguments, only under a request's or job's span: `telemetry.ChildOnly`) and logged through `pgx-slog` at `database.log_level` (default `warn`: failed statements only); logged statements never include their arguments
- All queries use context for cancellation and timeouts

#### HTTP Server
- Server setup in `pkg/server/server.go`
- Middleware: CORS (allow all), RequestID, RealIP, `telemetry.Middleware` (span named by route, `X-Trace-Id` response header, JSON access log), Recoverer, Compress, Timeout (60s); the router is wrapped in `telemetry.HTTPHandler` (OpenTelemetry server span and metrics)
- All API routes under `/api/v1`
- Graceful shutdown with 15-second timeout
- Health check endpoint: `GET /health` (pings database)

#### Salary Calculation
The salary system has three types of components:

1. **Static Components**: Monthly recurring (e.g., base salary, allowances)
2. **Additional Components**: One-time per month (e.g., bonuses, deductions)
3. **Dynamic Components**: Calculated from work logs and attendance (e.g., shift fees, work outcomes)

Salary snapshots can be created to preserve historical salary data as JSON in the database.

#### Work Logs
- Work logs track employee work with multiple units (WorkLogUnit)
- Each unit has a WorkType with a multiplier for salary calculation
- Soft delete support: deleted_at and deleted_by fields
- Can generate patient-facing work log printouts
- `GET /work-logs` filters by period (`date` or `from`/`to`) and `employeeID`; `page`/`pageSize` (default 50, max 200) page it newest first, with the total in `X-Total-Count`, since the body stays a bare array. Without them it returns every match, as the dashboard expects

#### ED Sales (`internal/edsale`, `/api/v1/ed-sales`)
- Staff record near-expired (ED) drugs sold, usually at a discount (candidates are discounted lines unless `discounted=false`); the seller gets `ed_sales.bonus_rate` (default 0.1) of the base, `unit_price x amount - discount`, as a "Bonus penjualan ED" salary component
- Sale lines come from vmedis-proxy-api (`/v1/sales/units`, `/v1/sales/units/lookup`), which authorises the forwarded `X-Email` as admin or staff; every amount is copied server-side from the proxy, never from the request
- The recipient is the employee whose `vmedis_salesman_name` is the sale's salesman, or, without one, whose `vmedis_cashier_username` is its cashier (case-insensitive, unique per employee); otherwise the user picks one (`manual`)
- Each record has a `salary_month`: the sale's month, or the first later month the recipient's salary has no snapshot for. Records in a snapshotted month can't be deleted or reassigned
- The dashboard is the only guard of who may call it: `PUT /ed-sales/{id}/recipient` is admin-only there
- Returns (Retur Penjualan, Release 2): the bonus is paid on `base - returned_base` (never below 0); `base` stays as recorded. The returns of a month's records are checked with the proxy's line lookup (`returnedAmount`/`returnedTotal`, as `X-Email`, 100 lines a call) whenever the month list (`GET /ed-sales`), a salary (`GET /salary/{month}/{employeeID}`) or a snapshot is read or made. If the proxy can't be asked, the list sets `returnsUnchecked`, the salary adds an extra info "Bonus penjualan ED", and `POST /salary/snapshots` is refused (502, `returns_unchecked`). A record whose salary month has a snapshot keeps its returned values and only gets `returned_after_snapshot`: paid salary never changes. A fully returned line can't be recorded (`fully_returned`)

#### Leave conversions (`internal/salary/leave_conversion_*.go`, `/api/v1/salary/leave-conversions`)
- Admins convert remaining leave (attendance types with `has_quota` and `payable_type = benefit`) into a month's salary, 1 day = 1 shift fee, as a "Cuti diuangkan" salary component. The fee is read live and frozen by the snapshot
- Convertible days = the balance now less the monthly credits (`monthly_accrual` in the quota history) dated after the salary month (`attendance.ConvertibleDays`)
- Deducting the quota, its history and the `leave_conversions` row are one transaction; a request saves every item or none. Cancelling returns the days and keeps the row, with `deleted_at` and who did it
- Conversions, cancellations and `CreateSnapshot` take the same advisory lock per employee and month (`lockSalaryMonth`). `CreateSnapshot` calculates the salary before taking it, and starts over when the month's conversions changed meanwhile, so days are never deducted without being paid. A month with a snapshot refuses conversions and cancellations

#### Employee Debts (`internal/salary/employee_debt_*.go`, `/api/v1/salary/{month}/employee-debts`)
- Kasbon are journal entries on the employee receivable account (`journal.accounts.employee_receivable`), read live from vmedis-proxy-api (`/v1/vmedis/ledger-entries`) on every request, never stored or cached. HRIS stores only whose each No. Bukti is (`salary_employee_debt_journals`) and which additional components deduct a debt (`salary_employee_debt_deductions`)
- Tracked from `employee_debt.start_month` (default `2026-12`) with zero balances before it. Changing it changes every balance
- Debt as of month M = kasbon dated up to the end of M - payments up to today - deductions of any month. Only saved matches count; suggestions (the only active employee a part of whose name is a word of the keterangan) are for the dashboard
- Pelunasan entries HRIS posted from snapshots are left out by No. Bukti (by keterangan while their outcome is unknown), since the deduction already counts
- A save re-reads the ledger, and is refused (409 with `changes`) when a debt isn't the `expectedDebt` the user saw. Matches and components are saved in one transaction
- Saves wait for each other (`withEmployeeDebtLock`, since a debt spans months), and adding or deleting a deduction also takes `lockSalaryMonth`: never call another service while holding either. `CreateSnapshot` starts over when the month's deduction changed meanwhile
- A deduction can't be added to, or its component deleted from, a month with a live snapshot (409)

#### Attendance System
- Tracks daily attendance per employee
- Configurable attendance types (e.g., present, sick leave, annual leave)
- Used in salary calculation for shift fees

#### Telemetry
- `pkg/telemetry`: OpenTelemetry traces and metrics over OTLP/HTTP when `OTEL_EXPORTER_OTLP_ENDPOINT` is set (nothing is exported otherwise), and `log/slog` JSON logs on stderr (`LOG_LEVEL`, `LOG_FORMAT=text` locally) carrying `trace_id`/`span_id`: log with the request's context (`slog.InfoContext(ctx, ...)` or `telemetry.Printf(ctx, ...)`), not `log.Printf`
- `hris.Execute` sets it up, and wraps every command but `serve` in a root span that also stamps logs without a context; those one-shot runs export delta metrics and no runtime metrics, which the collector adds up per CronJob
- `telemetry.Recoverer` (in place of chi's) logs panics as JSON with the trace ID
- Calls to vmedis-proxy-api propagate the trace context, so the proxy's spans join HRIS's trace
- `hris.salary.journal.entries` counts journal posting outcomes
- Never record salary amounts, bank accounts or query arguments in spans, metrics or logs
- Cluster side and dashboards: `docs/observability.md` in turfaa/deployments

### Database Conventions

- All tables use `id` as primary key (BIGSERIAL)
- Timestamps: `created_at`, `updated_at` (automatically managed)
- Soft deletes: `deleted_at`, `deleted_by` (nullable)
- Foreign keys use `_id` suffix (e.g., `employee_id`)
- Month storage: Uses custom `timex.Month` type (YYYY-MM format)

### JSON Handling

- Uses the standard library `encoding/json/v2`
- Custom MarshalJSON methods for computed fields (e.g., salary totals)
- JSON field names use camelCase (via struct tags)

### Validation

- Request validation via `go-playground/validator/v10`
- Custom decimal validators via `sblackstone/shopspring-decimal-validators`
- Validation performed in handlers before passing to services

## Development Notes

### When Adding New Endpoints

1. Define models and request/response types in `models.go`
2. Add database queries in `db.go`
3. Implement business logic in `service.go`
4. Add HTTP handlers in `handler.go`
5. Register routes in `router.go` using Chi's route groups
6. **Update `docs/openapi.yaml`** with the new endpoint specifications and schemas. `go test ./pkg/server` fails until it matches the handler (see below)

### The spec check (`internal/apicontract`)

apotek-mcp and the dashboard are built against `docs/openapi.yaml`, so it must say what the handlers really do. Two tests in `pkg/server` check it, and CI runs both:

- `TestSpecMatchesHandlers` reads the handlers' code with type information. For every route of the real router it finds the path, query and header parameters read (`chi.URLParam`, `r.URL.Query().Get`, `r.Header.Get`, following helpers that are passed the request), the type the body is decoded into, the statuses and bodies written through `httpx`, and the response headers set. It compares them with the spec **in both directions**: a field, parameter, header or status the handler uses that the spec doesn't name fails, and so does one the spec names that the handler never reads or writes. Types, nullability and `validate:"required"` are compared too. JSON names follow `encoding/json/v2` (case-sensitive, embedded structs inlined, a type's own `MarshalJSON` read from its `json.Marshal(...)` call).
  - Statuses written by a shared error helper (`httpServiceError`, `journalError`, `writeError`) may be left out of the spec; a status written in the handler itself may not. A status taken from a struct field (`edsale.Error.Status`) can be any value that field is ever given.
  - Anything the analysis can't follow (a non-constant parameter name, an `any` body) fails with its file and line: make it a constant, or extend the analyzer.
  - `TestSpecCheckCatchesOldErrors` puts past spec errors back and expects the check to fail.
- `TestWritesFollowSpec` (needs `HRIS_TEST_POSTGRES_URL`) drives the write endpoints apotek-mcp uses through the real router with every field the spec names, and reads each record back, so a field the handler decodes but ignores fails. `apicontract.Checker` checks each request and response there (and in the ED sales and work log flow tests) against the spec, with no undeclared field.

### When Creating Migrations

```bash
go run . migrate create add_new_field_to_employees
```

This creates paired up/down migration files in the `migrations/` directory with timestamp prefixes.

### Decimal Handling

Always use `shopspring/decimal.Decimal` for monetary values and multipliers. Never use float64 for financial calculations.

```go
amount := decimal.NewFromFloat(1000.50)
result := amount.Mul(multiplier).RoundUp(0)  // Round to nearest integer
```

### Time and Locale

The application is hardcoded to use Asia/Jakarta timezone and Indonesian locale (id_ID). Time zone is set globally in `main.go` via `time.Local`.
