package salary

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/turfaa/apotek-hris/pkg/timex"
)

// employeeDebtLockKey is the Postgres advisory lock of debt deductions.
const employeeDebtLockKey = 2026_12_171001

// withEmployeeDebtLock runs fn in a transaction holding a lock that makes
// changes to debt deductions wait for each other, whatever their employee and
// month: a debt spans months, so it must not be deducted from two at once.
// Changes also take the lock of their salary month (lockSalaryMonth), after
// this one, to keep out snapshots. Keep fn short, without calls to other
// services.
func (d *DB) withEmployeeDebtLock(ctx context.Context, fn func(tx *sqlx.Tx) error) error {
	tx, err := d.db.BeginTxx(ctx, nil)
	if err != nil {
		return fmt.Errorf("d.db.BeginTxx: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(employeeDebtLockKey)); err != nil {
		return fmt.Errorf("lock employee debts: %w", err)
	}

	if err := fn(tx); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("tx.Commit: %w", err)
	}
	return nil
}

// getPostedRepayments returns the debt entries posted from snapshots, and the
// ones whose outcome is unknown.
func (d *DB) getPostedRepayments(ctx context.Context, q sqlx.QueryerContext) (postedRepayments, error) {
	var rows []struct {
		VoucherNo   *string `db:"vmedis_voucher_no"`
		Description string  `db:"description"`
	}
	if err := sqlx.SelectContext(ctx, q, &rows, `
		SELECT vmedis_voucher_no, description
		FROM salary_snapshot_journal_entries
		WHERE kind = 'debt' AND status IN ('posted', 'pending')
	`); err != nil {
		return postedRepayments{}, fmt.Errorf("select posted debt repayments: %w", err)
	}

	res := postedRepayments{voucherNos: map[string]bool{}, unknownDescriptions: map[string]bool{}}
	for _, row := range rows {
		if row.VoucherNo != nil && *row.VoucherNo != "" {
			res.voucherNos[*row.VoucherNo] = true
		} else {
			res.unknownDescriptions[strings.TrimSpace(row.Description)] = true
		}
	}
	return res, nil
}

func (d *DB) getDebtAssignments(ctx context.Context, q sqlx.QueryerContext) (map[string]debtAssignment, error) {
	var rows []debtAssignment
	if err := sqlx.SelectContext(ctx, q, &rows, `SELECT voucher_no, employee_id, ignored FROM salary_employee_debt_journals`); err != nil {
		return nil, fmt.Errorf("select employee debt journals: %w", err)
	}

	assignments := make(map[string]debtAssignment, len(rows))
	for _, row := range rows {
		assignments[row.VoucherNo] = row
	}
	return assignments, nil
}

func (d *DB) saveDebtAssignment(ctx context.Context, tx *sqlx.Tx, assignment EmployeeDebtAssignment, email string) error {
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO salary_employee_debt_journals (voucher_no, employee_id, ignored, assigned_by)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (voucher_no) DO UPDATE
		SET employee_id = EXCLUDED.employee_id, ignored = EXCLUDED.ignored, assigned_by = EXCLUDED.assigned_by, updated_at = NOW()
	`, assignment.VoucherNo, assignment.EmployeeID, assignment.Ignored, email); err != nil {
		return fmt.Errorf("save employee debt journal %s: %w", assignment.VoucherNo, err)
	}
	return nil
}

// getDebtDeductions returns the deductions of every month.
func (d *DB) getDebtDeductions(ctx context.Context, q sqlx.QueryerContext, today time.Time) ([]debtDeduction, error) {
	var deductions []debtDeduction
	if err := sqlx.SelectContext(ctx, q, &deductions, `
		SELECT d.id, d.employee_id, d.month, d.component_id, -c.amount * c.multiplier AS amount,
			EXISTS (
				SELECT 1 FROM salary_snapshot_journal_entries j
				WHERE j.employee_id = d.employee_id AND j.month = d.month
					AND j.kind = 'salary' AND j.status = 'posted' AND j.journal_date <= $1::date
			) AS posted
		FROM salary_employee_debt_deductions d
		JOIN salary_additional_components c ON c.id = d.component_id
		ORDER BY d.id
	`, today.Format(time.DateOnly)); err != nil {
		return nil, fmt.Errorf("select employee debt deductions: %w", err)
	}
	return deductions, nil
}

// createDebtDeduction adds the component and records that it deducts a debt.
func (d *DB) createDebtDeduction(ctx context.Context, tx *sqlx.Tx, month timex.Month, deduction EmployeeDebtDeductionRequest, email string) error {
	if _, err := tx.ExecContext(ctx, `
		WITH component AS (
			INSERT INTO salary_additional_components (employee_id, month, description, amount, multiplier, created_at)
			VALUES ($1, $2, $3, $4, 1, NOW())
			RETURNING id
		)
		INSERT INTO salary_employee_debt_deductions (employee_id, month, component_id, created_by)
		SELECT $1, $2, id, $5 FROM component
	`, deduction.EmployeeID, month, employeeDebtDescription, deduction.Amount.Neg(), email); err != nil {
		return fmt.Errorf("create debt deduction of employee %d: %w", deduction.EmployeeID, err)
	}
	return nil
}

// getDebtBlocks returns the latest snapshot of the month per employee, and
// the employees with a kasbon component of the month that isn't a recorded
// deduction.
func (d *DB) getDebtBlocks(ctx context.Context, q sqlx.QueryerContext, month timex.Month) (snapshotIDs map[int64]int64, manual map[int64]bool, err error) {
	var snapshots []struct {
		EmployeeID int64 `db:"employee_id"`
		ID         int64 `db:"id"`
	}
	if err := sqlx.SelectContext(ctx, q, &snapshots, `
		SELECT employee_id, MAX(id) AS id FROM salary_snapshots WHERE month = $1 AND deleted_at IS NULL GROUP BY employee_id
	`, month); err != nil {
		return nil, nil, fmt.Errorf("select snapshots of %s: %w", month, err)
	}
	snapshotIDs = make(map[int64]int64, len(snapshots))
	for _, s := range snapshots {
		snapshotIDs[s.EmployeeID] = s.ID
	}

	var employeeIDs []int64
	if err := sqlx.SelectContext(ctx, q, &employeeIDs, `
		SELECT DISTINCT c.employee_id
		FROM salary_additional_components c
		WHERE c.month = $1 AND c.description ILIKE '%kasbon%'
			AND NOT EXISTS (SELECT 1 FROM salary_employee_debt_deductions d WHERE d.component_id = c.id)
	`, month); err != nil {
		return nil, nil, fmt.Errorf("select manual debt components of %s: %w", month, err)
	}
	manual = make(map[int64]bool, len(employeeIDs))
	for _, id := range employeeIDs {
		manual[id] = true
	}
	return snapshotIDs, manual, nil
}

// getDebtDeductionID returns the ID of the employee's deduction of the month,
// or 0.
func (d *DB) getDebtDeductionID(ctx context.Context, q sqlx.QueryerContext, employeeID int64, month timex.Month) (int64, error) {
	var id int64
	err := sqlx.GetContext(ctx, q, &id, `SELECT id FROM salary_employee_debt_deductions WHERE employee_id = $1 AND month = $2`, employeeID, month)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("select debt deduction: %w", err)
	}
	return id, nil
}
