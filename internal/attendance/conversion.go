package attendance

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jmoiron/sqlx"
)

// MonthlyCredit is how many days the monthly credit gave an employee.
type MonthlyCredit struct {
	EmployeeID       int64 `db:"employee_id"`
	AttendanceTypeID int64 `db:"attendance_type_id"`
	Days             int   `db:"days"`
}

// ConvertibleDays returns how many of the remaining days can be converted
// into a month's salary: all but those credited after the month.
func ConvertibleDays(remaining int, creditedAfterMonth int) int {
	return max(remaining-creditedAfterMonth, 0)
}

// GetConvertibleAttendanceTypes returns the attendance types whose remaining
// days can be converted into salary: leave with a quota that is paid.
func (s *Service) GetConvertibleAttendanceTypes(ctx context.Context) ([]Type, error) {
	types, err := s.GetQuotaEnabledAttendanceTypes(ctx)
	if err != nil {
		return nil, err
	}

	return slices.DeleteFunc(types, func(t Type) bool { return t.PayableType != PayableTypeBenefit }), nil
}

// GetMonthlyCreditsSince returns the days the monthly credit gave each
// employee from since on.
func (s *Service) GetMonthlyCreditsSince(ctx context.Context, since time.Time) ([]MonthlyCredit, error) {
	credits, err := s.db.GetMonthlyCreditsSince(ctx, since)
	if err != nil {
		return nil, fmt.Errorf("get monthly credits from db: %w", err)
	}

	return credits, nil
}

// DeductConvertedQuota takes days from the employee's quota in tx, because
// they are converted into the salary of the month that ends at monthEnd
// (exclusive). It returns ErrQuotaExhausted when fewer days are convertible.
func (s *Service) DeductConvertedQuota(ctx context.Context, tx *sqlx.Tx, employeeID int64, typeID int64, days int, monthEnd time.Time) error {
	return s.db.deductConvertedQuota(ctx, tx, employeeID, typeID, days, monthEnd)
}

// ReturnConvertedQuota gives back days taken by DeductConvertedQuota, in tx.
func (s *Service) ReturnConvertedQuota(ctx context.Context, tx *sqlx.Tx, employeeID int64, typeID int64, days int) error {
	return s.db.returnConvertedQuota(ctx, tx, employeeID, typeID, days)
}

func (d *DB) GetMonthlyCreditsSince(ctx context.Context, since time.Time) ([]MonthlyCredit, error) {
	query := d.db.Rebind(`
		SELECT employee_id, attendance_type_id, SUM(new_quota - previous_quota) AS days
		FROM attendance_quota_audit_logs
		WHERE reason = ? AND created_at >= ?
		GROUP BY employee_id, attendance_type_id
	`)

	var credits []MonthlyCredit
	if err := d.db.SelectContext(ctx, &credits, query, QuotaAuditReasonMonthlyAccrual, since); err != nil {
		return nil, fmt.Errorf("d.db.SelectContext: %w", err)
	}

	return credits, nil
}

func (d *DB) deductConvertedQuota(ctx context.Context, tx *sqlx.Tx, employeeID int64, typeID int64, days int, monthEnd time.Time) error {
	remaining, err := d.lockQuota(ctx, tx, employeeID, typeID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrQuotaExhausted
	}
	if err != nil {
		return err
	}

	// Read after locking the quota, so a credit made meanwhile is counted.
	query := tx.Rebind(`
		SELECT COALESCE(SUM(new_quota - previous_quota), 0)
		FROM attendance_quota_audit_logs
		WHERE employee_id = ? AND attendance_type_id = ? AND reason = ? AND created_at >= ?
	`)

	var credited int
	if err := tx.GetContext(ctx, &credited, query, employeeID, typeID, QuotaAuditReasonMonthlyAccrual, monthEnd); err != nil {
		return fmt.Errorf("sum monthly credits: %w", err)
	}
	if days > ConvertibleDays(remaining, credited) {
		return ErrQuotaExhausted
	}

	return d.setLockedQuota(ctx, tx, employeeID, typeID, remaining, remaining-days, QuotaAuditReasonLeaveConversion)
}

func (d *DB) returnConvertedQuota(ctx context.Context, tx *sqlx.Tx, employeeID int64, typeID int64, days int) error {
	remaining, err := d.lockQuota(ctx, tx, employeeID, typeID)
	if err != nil {
		return err
	}

	return d.setLockedQuota(ctx, tx, employeeID, typeID, remaining, remaining+days, QuotaAuditReasonLeaveConversionReversal)
}

// lockQuota locks the employee's quota until tx ends and returns it. It wraps
// sql.ErrNoRows when there is none.
func (d *DB) lockQuota(ctx context.Context, tx *sqlx.Tx, employeeID int64, typeID int64) (int, error) {
	query := tx.Rebind(`
		SELECT remaining_quota FROM employee_attendance_quotas
		WHERE employee_id = ? AND attendance_type_id = ?
		FOR UPDATE
	`)

	var remaining int
	if err := tx.GetContext(ctx, &remaining, query, employeeID, typeID); err != nil {
		return 0, fmt.Errorf("lock quota: %w", err)
	}

	return remaining, nil
}

// setLockedQuota changes a quota locked by lockQuota and records the change.
func (d *DB) setLockedQuota(ctx context.Context, tx *sqlx.Tx, employeeID int64, typeID int64, previousQuota int, newQuota int, reason QuotaAuditReason) error {
	query := tx.Rebind(`
		UPDATE employee_attendance_quotas
		SET remaining_quota = ?, updated_at = NOW()
		WHERE employee_id = ? AND attendance_type_id = ?
	`)
	if _, err := tx.ExecContext(ctx, query, newQuota, employeeID, typeID); err != nil {
		return fmt.Errorf("update quota: %w", err)
	}

	if err := d.insertQuotaAuditLog(ctx, tx, employeeID, typeID, previousQuota, newQuota, reason); err != nil {
		return fmt.Errorf("insert audit log: %w", err)
	}

	return nil
}
