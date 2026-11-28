package salary

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/turfaa/apotek-hris/internal/salary/bifast"
)

// BankAccount is the account an employee's salary is transferred to. It is
// personal data: it is only served under /v1/salary (ADMIN), and never
// logged.
type BankAccount struct {
	EmployeeID    int64     `db:"employee_id" json:"employeeID"`
	BankBIC       string    `db:"bank_bic" json:"bankBIC"`
	AccountNumber string    `db:"account_number" json:"accountNumber"`
	AccountName   string    `db:"account_name" json:"accountName"`
	CreatedAt     time.Time `db:"created_at" json:"createdAt"`
	UpdatedAt     time.Time `db:"updated_at" json:"updatedAt"`
}

// BankAccountView is a bank account with its bank's name, which is empty
// when the BIC is no longer on OCBC's BI-FAST participant list.
type BankAccountView struct {
	BankAccount
	BankName string `json:"bankName"`
}

func newBankAccountView(account BankAccount) BankAccountView {
	name, _ := bifast.BankName(account.BankBIC)
	return BankAccountView{BankAccount: account, BankName: name}
}

// PutBankAccountRequest sets an employee's bank account. All three fields are
// required.
type PutBankAccountRequest struct {
	BankBIC       string `json:"bankBIC"`
	AccountNumber string `json:"accountNumber"`
	AccountName   string `json:"accountName"`
}

var (
	accountNumberRe = regexp.MustCompile(`^[0-9]{1,19}$`)
	accountNameRe   = regexp.MustCompile(`^[A-Za-z0-9 .,/'-]+$`)
)

// BankAccountError is a bank account that cannot be saved.
type BankAccountError struct {
	Message string
}

func (e *BankAccountError) Error() string { return e.Message }

// normalize trims the request and checks it.
func (r PutBankAccountRequest) normalize() (PutBankAccountRequest, error) {
	r.BankBIC = strings.ToUpper(strings.TrimSpace(r.BankBIC))
	r.AccountNumber = strings.TrimSpace(r.AccountNumber)
	r.AccountName = strings.Join(strings.Fields(r.AccountName), " ")

	var problems []string
	if _, ok := bifast.BankName(r.BankBIC); !ok {
		problems = append(problems, "bank tidak ada di daftar BI-FAST OCBC")
	}
	if !accountNumberRe.MatchString(r.AccountNumber) {
		problems = append(problems, "nomor rekening harus 1 sampai 19 angka")
	}
	if len(r.AccountName) > 100 || !accountNameRe.MatchString(r.AccountName) {
		problems = append(problems, "nama pemilik rekening harus 1 sampai 100 karakter: huruf, angka, spasi dan . , / - '")
	}

	if len(problems) > 0 {
		return r, &BankAccountError{Message: strings.Join(problems, "; ")}
	}

	return r, nil
}

// GetBankAccounts returns the bank accounts of the employees, or of every
// employee when ids is nil.
func (d *DB) GetBankAccounts(ctx context.Context, ids []int64) ([]BankAccount, error) {
	query := `SELECT employee_id, bank_bic, account_number, account_name, created_at, updated_at FROM salary_bank_accounts`
	args := []any{}
	if ids != nil {
		if len(ids) == 0 {
			return []BankAccount{}, nil
		}
		query += ` WHERE employee_id = ANY(?)`
		args = append(args, ids)
	}
	query += ` ORDER BY employee_id`

	accounts := []BankAccount{}
	if err := d.db.SelectContext(ctx, &accounts, d.db.Rebind(query), args...); err != nil {
		return nil, fmt.Errorf("d.db.SelectContext: %w", err)
	}

	return accounts, nil
}

// GetBankAccount returns an employee's bank account, or sql.ErrNoRows.
func (d *DB) GetBankAccount(ctx context.Context, employeeID int64) (BankAccount, error) {
	query := d.db.Rebind(`SELECT employee_id, bank_bic, account_number, account_name, created_at, updated_at FROM salary_bank_accounts WHERE employee_id = ?`)

	var account BankAccount
	if err := d.db.GetContext(ctx, &account, query, employeeID); err != nil {
		return BankAccount{}, fmt.Errorf("d.db.GetContext: %w", err)
	}

	return account, nil
}

// UpsertBankAccount sets an employee's bank account. It returns
// sql.ErrNoRows when the employee does not exist.
func (d *DB) UpsertBankAccount(ctx context.Context, employeeID int64, r PutBankAccountRequest) (BankAccount, error) {
	query := d.db.Rebind(`
		INSERT INTO salary_bank_accounts (employee_id, bank_bic, account_number, account_name)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (employee_id) DO UPDATE SET
			bank_bic = EXCLUDED.bank_bic,
			account_number = EXCLUDED.account_number,
			account_name = EXCLUDED.account_name,
			updated_at = CURRENT_TIMESTAMP
		RETURNING employee_id, bank_bic, account_number, account_name, created_at, updated_at
	`)

	var account BankAccount
	if err := d.db.GetContext(ctx, &account, query, employeeID, r.BankBIC, r.AccountNumber, r.AccountName); err != nil {
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "23503" { // foreign_key_violation
			return BankAccount{}, fmt.Errorf("employee %d: %w", employeeID, sql.ErrNoRows)
		}
		return BankAccount{}, fmt.Errorf("d.db.GetContext: %w", err)
	}

	return account, nil
}

// DeleteBankAccount removes an employee's bank account. It returns
// sql.ErrNoRows when there is none.
func (d *DB) DeleteBankAccount(ctx context.Context, employeeID int64) error {
	res, err := d.db.ExecContext(ctx, d.db.Rebind(`DELETE FROM salary_bank_accounts WHERE employee_id = ?`), employeeID)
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

// GetBankAccounts returns every employee's bank account.
func (s *Service) GetBankAccounts(ctx context.Context) ([]BankAccountView, error) {
	accounts, err := s.db.GetBankAccounts(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("get bank accounts: %w", err)
	}

	views := make([]BankAccountView, len(accounts))
	for i, account := range accounts {
		views[i] = newBankAccountView(account)
	}

	return views, nil
}

// GetBankAccount returns an employee's bank account, or sql.ErrNoRows.
func (s *Service) GetBankAccount(ctx context.Context, employeeID int64) (BankAccountView, error) {
	account, err := s.db.GetBankAccount(ctx, employeeID)
	if err != nil {
		return BankAccountView{}, fmt.Errorf("get bank account of employee %d: %w", employeeID, err)
	}

	return newBankAccountView(account), nil
}

// PutBankAccount sets an employee's bank account. It returns a
// *BankAccountError when the request is invalid, and sql.ErrNoRows when the
// employee does not exist.
func (s *Service) PutBankAccount(ctx context.Context, employeeID int64, r PutBankAccountRequest) (BankAccountView, error) {
	r, err := r.normalize()
	if err != nil {
		return BankAccountView{}, err
	}

	account, err := s.db.UpsertBankAccount(ctx, employeeID, r)
	if err != nil {
		return BankAccountView{}, fmt.Errorf("upsert bank account of employee %d: %w", employeeID, err)
	}

	return newBankAccountView(account), nil
}

// DeleteBankAccount removes an employee's bank account, or returns
// sql.ErrNoRows when there is none.
func (s *Service) DeleteBankAccount(ctx context.Context, employeeID int64) error {
	if err := s.db.DeleteBankAccount(ctx, employeeID); err != nil {
		return fmt.Errorf("delete bank account of employee %d: %w", employeeID, err)
	}

	return nil
}
