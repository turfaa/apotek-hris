package salary

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	bifast "github.com/turfaa/ocbc-bifast-generator"
)

// EmployeeEmail is an employee's e-mail address (employees.email), which OCBC
// notifies of their salary transfer. Like BankAccount it is personal data: it
// is only served under /v1/salary (ADMIN), never by /v1/employees, which STAFF
// can read, and never logged.
type EmployeeEmail struct {
	EmployeeID int64  `db:"id" json:"employeeID"`
	Email      string `db:"email" json:"email"`
}

// PutEmployeeEmailRequest sets an employee's e-mail address.
type PutEmployeeEmailRequest struct {
	Email string `json:"email"`
}

// ErrInvalidEmployeeEmail is returned for an address the transfer file cannot
// hold.
var ErrInvalidEmployeeEmail = fmt.Errorf("alamat email tidak valid, atau lebih dari %d karakter", bifast.MaxEmailLength)

// GetEmployeeEmails returns the e-mail addresses of the employees that have
// one.
func (d *DB) GetEmployeeEmails(ctx context.Context, ids []int64) ([]EmployeeEmail, error) {
	emails := []EmployeeEmail{}
	if len(ids) == 0 {
		return emails, nil
	}

	query := d.db.Rebind(`SELECT id, email FROM employees WHERE id = ANY(?) AND email IS NOT NULL ORDER BY id`)
	if err := d.db.SelectContext(ctx, &emails, query, ids); err != nil {
		return nil, fmt.Errorf("d.db.SelectContext: %w", err)
	}

	return emails, nil
}

// GetEmployeeEmail returns an employee's e-mail address, or sql.ErrNoRows.
func (d *DB) GetEmployeeEmail(ctx context.Context, employeeID int64) (EmployeeEmail, error) {
	query := d.db.Rebind(`SELECT id, email FROM employees WHERE id = ? AND email IS NOT NULL`)

	var email EmployeeEmail
	if err := d.db.GetContext(ctx, &email, query, employeeID); err != nil {
		return EmployeeEmail{}, fmt.Errorf("d.db.GetContext: %w", err)
	}

	return email, nil
}

// SetEmployeeEmail sets an employee's e-mail address. It returns
// sql.ErrNoRows when the employee does not exist.
func (d *DB) SetEmployeeEmail(ctx context.Context, employeeID int64, address string) (EmployeeEmail, error) {
	query := d.db.Rebind(`UPDATE employees SET email = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ? RETURNING id, email`)

	var email EmployeeEmail
	if err := d.db.GetContext(ctx, &email, query, address, employeeID); err != nil {
		return EmployeeEmail{}, fmt.Errorf("d.db.GetContext: %w", err)
	}

	return email, nil
}

// ClearEmployeeEmail removes an employee's e-mail address. It returns
// sql.ErrNoRows when there is none.
func (d *DB) ClearEmployeeEmail(ctx context.Context, employeeID int64) error {
	query := d.db.Rebind(`UPDATE employees SET email = NULL, updated_at = CURRENT_TIMESTAMP WHERE id = ? AND email IS NOT NULL`)

	res, err := d.db.ExecContext(ctx, query, employeeID)
	if err != nil {
		return fmt.Errorf("d.db.ExecContext: %w", err)
	}

	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("rows affected: %w", err)
	}
	if n == 0 {
		return sql.ErrNoRows
	}

	return nil
}

// GetEmployeeEmail returns an employee's e-mail address, or sql.ErrNoRows.
func (s *Service) GetEmployeeEmail(ctx context.Context, employeeID int64) (EmployeeEmail, error) {
	email, err := s.db.GetEmployeeEmail(ctx, employeeID)
	if err != nil {
		return EmployeeEmail{}, fmt.Errorf("get email of employee %d: %w", employeeID, err)
	}

	return email, nil
}

// PutEmployeeEmail sets an employee's e-mail address. It returns
// ErrInvalidEmployeeEmail when the address is invalid, and sql.ErrNoRows when
// the employee does not exist.
func (s *Service) PutEmployeeEmail(ctx context.Context, employeeID int64, r PutEmployeeEmailRequest) (EmployeeEmail, error) {
	address := strings.TrimSpace(r.Email)
	if !bifast.ValidEmail(address) {
		return EmployeeEmail{}, ErrInvalidEmployeeEmail
	}

	email, err := s.db.SetEmployeeEmail(ctx, employeeID, address)
	if err != nil {
		return EmployeeEmail{}, fmt.Errorf("set email of employee %d: %w", employeeID, err)
	}

	return email, nil
}

// DeleteEmployeeEmail removes an employee's e-mail address, or returns
// sql.ErrNoRows when there is none.
func (s *Service) DeleteEmployeeEmail(ctx context.Context, employeeID int64) error {
	if err := s.db.ClearEmployeeEmail(ctx, employeeID); err != nil {
		return fmt.Errorf("delete email of employee %d: %w", employeeID, err)
	}

	return nil
}
