package salary

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/jmoiron/sqlx"

	"github.com/turfaa/apotek-hris/pkg/timex"
)

// leaveConversionSelect selects live conversions c, with the latest snapshot
// of their salary month.
const leaveConversionSelect = `
	SELECT
		c.id, c.employee_id, c.attendance_type_id, c.days, c.created_by_name, c.created_at,
		at.name AS attendance_type_name,
		(
			SELECT MAX(s.id) FROM salary_snapshots s
			WHERE s.employee_id = c.employee_id AND s.month = c.salary_month AND s.deleted_at IS NULL
		) AS snapshot_id
	FROM leave_conversions c
	JOIN attendance_types at ON at.id = c.attendance_type_id
	WHERE c.deleted_at IS NULL`

// lockSalaryMonth makes conversions, cancellations and snapshots of the
// employee's salary month wait for each other until tx ends.
func lockSalaryMonth(ctx context.Context, tx *sqlx.Tx, employeeID int64, month timex.Month) error {
	key := fmt.Sprintf("salary:%d:%s", employeeID, month)
	if _, err := tx.ExecContext(ctx, tx.Rebind(`SELECT pg_advisory_xact_lock(hashtextextended(?, 0))`), key); err != nil {
		return fmt.Errorf("lock salary month: %w", err)
	}
	return nil
}

// GetLeaveConversions returns the month's live conversions, newest first.
func (d *DB) GetLeaveConversions(ctx context.Context, month timex.Month) ([]LeaveConversion, error) {
	conversions := []LeaveConversion{}
	query := d.db.Rebind(leaveConversionSelect + ` AND c.salary_month = ? ORDER BY c.id DESC`)
	if err := d.db.SelectContext(ctx, &conversions, query, month); err != nil {
		return nil, fmt.Errorf("select leave conversions: %w", err)
	}
	return conversions, nil
}

// GetEmployeeLeaveConversions returns the employee's live conversions of the
// month, by attendance type.
func (d *DB) GetEmployeeLeaveConversions(ctx context.Context, employeeID int64, month timex.Month) ([]LeaveConversion, error) {
	return getEmployeeLeaveConversions(ctx, d.db, employeeID, month)
}

func getEmployeeLeaveConversions(ctx context.Context, q sqlx.QueryerContext, employeeID int64, month timex.Month) ([]LeaveConversion, error) {
	var conversions []LeaveConversion
	query := sqlx.Rebind(sqlx.DOLLAR, leaveConversionSelect+` AND c.employee_id = ? AND c.salary_month = ? ORDER BY c.attendance_type_id`)
	if err := sqlx.SelectContext(ctx, q, &conversions, query, employeeID, month); err != nil {
		return nil, fmt.Errorf("select employee leave conversions: %w", err)
	}
	return conversions, nil
}

// GetSnapshotIDs returns each employee's latest snapshot of the month.
func (d *DB) GetSnapshotIDs(ctx context.Context, month timex.Month) (map[int64]int64, error) {
	var rows []struct {
		EmployeeID int64 `db:"employee_id"`
		ID         int64 `db:"id"`
	}
	query := d.db.Rebind(`
		SELECT employee_id, MAX(id) AS id
		FROM salary_snapshots
		WHERE month = ? AND deleted_at IS NULL
		GROUP BY employee_id
	`)
	if err := d.db.SelectContext(ctx, &rows, query, month); err != nil {
		return nil, fmt.Errorf("select snapshot IDs: %w", err)
	}

	ids := make(map[int64]int64, len(rows))
	for _, row := range rows {
		ids[row.EmployeeID] = row.ID
	}
	return ids, nil
}

// hasSnapshot reports whether the employee's salary of the month has a
// snapshot.
func hasSnapshot(ctx context.Context, tx *sqlx.Tx, employeeID int64, month timex.Month) (bool, error) {
	query := tx.Rebind(`
		SELECT EXISTS (
			SELECT 1 FROM salary_snapshots
			WHERE employee_id = ? AND month = ? AND deleted_at IS NULL
		)
	`)

	var exists bool
	if err := tx.GetContext(ctx, &exists, query, employeeID, month); err != nil {
		return false, fmt.Errorf("check snapshot: %w", err)
	}
	return exists, nil
}

// CreateLeaveConversions saves all items or none, in one transaction. deduct
// takes an item's days from the quota in that transaction. Items must be
// sorted, so that two requests lock employees in the same order.
func (d *DB) CreateLeaveConversions(ctx context.Context, month timex.Month, items []LeaveConversionItem, actor JournalPoster, deduct func(tx *sqlx.Tx, item LeaveConversionItem) error) ([]LeaveConversion, error) {
	tx, err := d.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("d.db.BeginTxx: %w", err)
	}
	defer tx.Rollback()

	ids := make([]int64, len(items))
	for i, item := range items {
		if err := lockSalaryMonth(ctx, tx, item.EmployeeID, month); err != nil {
			return nil, err
		}

		snapshotted, err := hasSnapshot(ctx, tx, item.EmployeeID, month)
		if err != nil {
			return nil, err
		}
		if snapshotted {
			return nil, leaveConversionSnapshotExists(item.EmployeeID, month)
		}

		var converted bool
		if err := tx.GetContext(ctx, &converted, tx.Rebind(`
			SELECT EXISTS (
				SELECT 1 FROM leave_conversions
				WHERE employee_id = ? AND attendance_type_id = ? AND salary_month = ? AND deleted_at IS NULL
			)
		`), item.EmployeeID, item.AttendanceTypeID, month); err != nil {
			return nil, fmt.Errorf("check leave conversion: %w", err)
		}
		if converted {
			return nil, leaveConversionConflict("already_converted", fmt.Sprintf("cuti sudah diuangkan ke gaji %s", month), item.EmployeeID)
		}

		if err := deduct(tx, item); err != nil {
			return nil, err
		}

		if err := tx.GetContext(ctx, &ids[i], tx.Rebind(`
			INSERT INTO leave_conversions (employee_id, attendance_type_id, salary_month, days, created_by_email, created_by_name)
			VALUES (?, ?, ?, ?, ?, ?)
			RETURNING id
		`), item.EmployeeID, item.AttendanceTypeID, month, item.Days, actor.Email, actor.Name); err != nil {
			return nil, fmt.Errorf("insert leave conversion: %w", err)
		}
	}

	query, args, err := sqlx.In(leaveConversionSelect+` AND c.id IN (?) ORDER BY c.id`, ids)
	if err != nil {
		return nil, fmt.Errorf("sqlx.In: %w", err)
	}
	conversions := []LeaveConversion{}
	if err := tx.SelectContext(ctx, &conversions, tx.Rebind(query), args...); err != nil {
		return nil, fmt.Errorf("select created leave conversions: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("tx.Commit: %w", err)
	}
	return conversions, nil
}

// DeleteLeaveConversion cancels the conversion in one transaction, in which
// giveBack returns its days to the quota. The record stays, with who
// cancelled it.
func (d *DB) DeleteLeaveConversion(ctx context.Context, id int64, actor JournalPoster, giveBack func(tx *sqlx.Tx, conversion LeaveConversion) error) error {
	tx, err := d.db.BeginTxx(ctx, nil)
	if err != nil {
		return fmt.Errorf("d.db.BeginTxx: %w", err)
	}
	defer tx.Rollback()

	var key struct {
		EmployeeID  int64       `db:"employee_id"`
		SalaryMonth timex.Month `db:"salary_month"`
	}
	if err := tx.GetContext(ctx, &key, tx.Rebind(`SELECT employee_id, salary_month FROM leave_conversions WHERE id = ?`), id); err != nil {
		return fmt.Errorf("get leave conversion %d: %w", id, err)
	}

	if err := lockSalaryMonth(ctx, tx, key.EmployeeID, key.SalaryMonth); err != nil {
		return err
	}

	// Read under the lock: it may have been cancelled meanwhile.
	var conversion LeaveConversion
	if err := tx.GetContext(ctx, &conversion, tx.Rebind(leaveConversionSelect+` AND c.id = ?`), id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("leave conversion %d is cancelled: %w", id, err)
		}
		return fmt.Errorf("get leave conversion %d: %w", id, err)
	}
	if conversion.SnapshotID != nil {
		return leaveConversionSnapshotExists(key.EmployeeID, key.SalaryMonth)
	}

	if _, err := tx.ExecContext(ctx, tx.Rebind(`
		UPDATE leave_conversions
		SET deleted_at = CURRENT_TIMESTAMP, deleted_by_email = ?, deleted_by_name = ?
		WHERE id = ?
	`), actor.Email, actor.Name, id); err != nil {
		return fmt.Errorf("cancel leave conversion %d: %w", id, err)
	}

	if err := giveBack(tx, conversion); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("tx.Commit: %w", err)
	}
	return nil
}
