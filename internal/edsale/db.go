package edsale

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jmoiron/sqlx"
	"github.com/shopspring/decimal"

	"github.com/turfaa/apotek-hris/pkg/timex"
)

// uniqueViolation is the Postgres error code of a unique constraint violation.
const uniqueViolation = "23505"

// DB reads and writes ED sales.
type DB struct {
	db *sqlx.DB
}

func NewDB(db *sqlx.DB) *DB {
	return &DB{db: db}
}

const recordColumns = `
	s.id, s.recipient_source, s.invoice_number, s.id_in_sale, s.sold_at, s.salary_month,
	s.drug_code, s.drug_name, s.batch, s.amount, s.unit, s.unit_price, s.discount, s.base, s.bonus_rate,
	s.vmedis_salesman, s.vmedis_cashier, s.created_by_email, s.created_by_name, s.created_at,
	s.recipient_changed_by_email, s.recipient_changed_at,
	s.returned_amount, s.returned_base, s.returns_checked_at, s.returned_after_snapshot,
	e.id AS "employee.id",
	e.name AS "employee.name"`

// ListByMonth returns the live records whose salary month is month, of one
// employee when employeeID is set, most recent sale first.
func (d *DB) ListByMonth(ctx context.Context, month timex.Month, employeeID *int64) ([]Record, error) {
	query := `
	SELECT ` + recordColumns + `
	FROM ed_sales s
	JOIN employees e ON e.id = s.employee_id
	WHERE s.deleted_at IS NULL AND s.salary_month = ?`
	args := []any{month}

	if employeeID != nil {
		query += ` AND s.employee_id = ?`
		args = append(args, *employeeID)
	}
	query += ` ORDER BY s.sold_at DESC, s.invoice_number, s.id_in_sale`

	records := []Record{}
	if err := d.db.SelectContext(ctx, &records, d.db.Rebind(query), args...); err != nil {
		return nil, fmt.Errorf("select ed sales: %w", err)
	}

	return records, nil
}

// Get returns the live record with the id, or ErrNotFound.
func (d *DB) Get(ctx context.Context, id int64) (Record, error) {
	return d.get(ctx, d.db, id, false)
}

func (d *DB) get(ctx context.Context, q sqlx.QueryerContext, id int64, forUpdate bool) (Record, error) {
	query := `
	SELECT ` + recordColumns + `
	FROM ed_sales s
	JOIN employees e ON e.id = s.employee_id
	WHERE s.deleted_at IS NULL AND s.id = ?`
	if forUpdate {
		query += ` FOR UPDATE OF s`
	}

	var record Record
	if err := sqlx.GetContext(ctx, q, &record, d.db.Rebind(query), id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Record{}, ErrNotFound
		}
		return Record{}, fmt.Errorf("get ed sale %d: %w", id, err)
	}

	return record, nil
}

// lineKey identifies a sale line.
type lineKey struct {
	InvoiceNumber string
	IDInSale      int
}

// RecordedLines returns which of the sale lines have a live record.
func (d *DB) RecordedLines(ctx context.Context, keys []lineKey) (map[lineKey]bool, error) {
	recorded := make(map[lineKey]bool)
	if len(keys) == 0 {
		return recorded, nil
	}

	invoiceNumbers := make([]string, len(keys))
	for i, k := range keys {
		invoiceNumbers[i] = k.InvoiceNumber
	}

	query, args, err := sqlx.In(`
	SELECT invoice_number, id_in_sale
	FROM ed_sales
	WHERE deleted_at IS NULL AND invoice_number IN (?)`, invoiceNumbers)
	if err != nil {
		return nil, fmt.Errorf("sqlx.In: %w", err)
	}

	var rows []struct {
		InvoiceNumber string `db:"invoice_number"`
		IDInSale      int    `db:"id_in_sale"`
	}
	if err := d.db.SelectContext(ctx, &rows, d.db.Rebind(query), args...); err != nil {
		return nil, fmt.Errorf("select recorded sale lines: %w", err)
	}

	for _, r := range rows {
		recorded[lineKey(r)] = true
	}

	return recorded, nil
}

// LockedMonths returns, per employee, the months from `from` on whose salary
// has a live snapshot. With no employee IDs it covers every employee.
func (d *DB) LockedMonths(ctx context.Context, employeeIDs []int64, from timex.Month) (map[int64]map[timex.Month]bool, error) {
	return lockedMonths(ctx, d.db, employeeIDs, from)
}

func lockedMonths(ctx context.Context, q sqlx.QueryerContext, employeeIDs []int64, from timex.Month) (map[int64]map[timex.Month]bool, error) {
	query := `
	SELECT DISTINCT employee_id, month
	FROM salary_snapshots
	WHERE deleted_at IS NULL AND month >= ?`
	args := []any{from}

	if len(employeeIDs) > 0 {
		var err error
		query, args, err = sqlx.In(query+` AND employee_id IN (?)`, from, employeeIDs)
		if err != nil {
			return nil, fmt.Errorf("sqlx.In: %w", err)
		}
	}

	var rows []struct {
		EmployeeID int64       `db:"employee_id"`
		Month      timex.Month `db:"month"`
	}
	if err := sqlx.SelectContext(ctx, q, &rows, sqlx.Rebind(sqlx.DOLLAR, query), args...); err != nil {
		return nil, fmt.Errorf("select salary snapshot months: %w", err)
	}

	locked := make(map[int64]map[timex.Month]bool)
	for _, r := range rows {
		if locked[r.EmployeeID] == nil {
			locked[r.EmployeeID] = make(map[timex.Month]bool)
		}
		locked[r.EmployeeID][r.Month] = true
	}

	return locked, nil
}

// newRecord is a record to insert.
type newRecord struct {
	EmployeeID      int64
	RecipientSource string
	Line            Record
}

// Insert inserts the records in one transaction and returns their IDs, in
// order. It fails with an already_recorded Error when a sale line already
// has a live record.
func (d *DB) Insert(ctx context.Context, records []newRecord, actor Actor) ([]int64, error) {
	tx, err := d.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // a no-op after Commit

	query := tx.Rebind(`
	INSERT INTO ed_sales (
		employee_id, recipient_source, invoice_number, id_in_sale, sold_at, salary_month,
		drug_code, drug_name, batch, amount, unit, unit_price, discount, base, bonus_rate,
		vmedis_salesman, vmedis_cashier, created_by_email, created_by_name,
		returned_amount, returned_base, returns_checked_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	RETURNING id`)

	ids := make([]int64, len(records))
	for i, r := range records {
		l := r.Line
		err := tx.GetContext(ctx, &ids[i], query,
			r.EmployeeID, r.RecipientSource, l.InvoiceNumber, l.IDInSale, l.SoldAt, l.SalaryMonth,
			l.DrugCode, l.DrugName, l.Batch, l.Amount, l.Unit, l.UnitPrice, l.Discount, l.Base, l.BonusRate,
			l.VmedisSalesman, l.VmedisCashier, actor.Email, actor.Name,
			l.ReturnedAmount, l.ReturnedBase, l.ReturnsCheckedAt,
		)
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation {
				return nil, alreadyRecorded(l.InvoiceNumber)
			}
			return nil, fmt.Errorf("insert ed sale: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}

	return ids, nil
}

func alreadyRecorded(invoiceNumber string) *Error {
	return &Error{
		Status:        http.StatusConflict,
		Code:          "already_recorded",
		Message:       fmt.Sprintf("penjualan di faktur %s sudah dicatat", invoiceNumber),
		InvoiceNumber: invoiceNumber,
	}
}

// WithLockedRecord runs fn in a transaction holding the live record with the
// id locked. It returns ErrNotFound when there is no such record, and
// ErrSnapshotExists when its employee's salary for its salary month has a
// snapshot.
func (d *DB) WithLockedRecord(ctx context.Context, id int64, fn func(tx *sqlx.Tx, record Record) error) error {
	tx, err := d.db.BeginTxx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // a no-op after Commit

	record, err := d.get(ctx, tx, id, true)
	if err != nil {
		return err
	}

	locked, err := lockedMonths(ctx, tx, []int64{record.Employee.ID}, record.SalaryMonth)
	if err != nil {
		return err
	}
	if locked[record.Employee.ID][record.SalaryMonth] {
		return ErrSnapshotExists
	}

	if err := fn(tx, record); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}

	return nil
}

// SoftDelete marks the record deleted by email.
func softDelete(ctx context.Context, tx *sqlx.Tx, id int64, email string) error {
	query := tx.Rebind(`UPDATE ed_sales SET deleted_at = CURRENT_TIMESTAMP, deleted_by_email = ? WHERE id = ? AND deleted_at IS NULL`)
	if _, err := tx.ExecContext(ctx, query, email, id); err != nil {
		return fmt.Errorf("soft delete ed sale %d: %w", id, err)
	}
	return nil
}

// changeRecipient gives the record another employee and salary month.
func changeRecipient(ctx context.Context, tx *sqlx.Tx, id, employeeID int64, salaryMonth timex.Month, email string) error {
	query := tx.Rebind(`
	UPDATE ed_sales
	SET employee_id = ?, salary_month = ?, recipient_changed_by_email = ?, recipient_changed_at = CURRENT_TIMESTAMP
	WHERE id = ? AND deleted_at IS NULL`)
	if _, err := tx.ExecContext(ctx, query, employeeID, salaryMonth, email, id); err != nil {
		return fmt.Errorf("change ed sale %d recipient: %w", id, err)
	}
	return nil
}

// returnsUpdate is what a record's line returned, as just checked.
type returnsUpdate struct {
	ID             int64
	ReturnedAmount decimal.Decimal
	ReturnedBase   decimal.Decimal
}

// UpdateReturns stores what the records' lines returned, checked at
// checkedAt. A record whose salary month has a snapshot keeps its values:
// it only gets returned_after_snapshot when more of it came back.
func (d *DB) UpdateReturns(ctx context.Context, updates []returnsUpdate, checkedAt time.Time) error {
	if len(updates) == 0 {
		return nil
	}

	tx, err := d.db.BeginTxx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // a no-op after Commit

	query := tx.Rebind(`
	UPDATE ed_sales s
	SET returned_amount = CASE WHEN snapshotted THEN s.returned_amount ELSE ? END,
		returned_base = CASE WHEN snapshotted THEN s.returned_base ELSE ? END,
		returned_after_snapshot = s.returned_after_snapshot OR (snapshotted AND ? > s.returned_amount),
		returns_checked_at = ?
	FROM (
		SELECT EXISTS (
			SELECT 1 FROM salary_snapshots ss
			WHERE ss.deleted_at IS NULL AND ss.employee_id = e.employee_id AND ss.month = e.salary_month
		) AS snapshotted
		FROM ed_sales e WHERE e.id = ?
	) AS lock
	WHERE s.id = ? AND s.deleted_at IS NULL`)

	for _, u := range updates {
		if _, err := tx.ExecContext(ctx, query, u.ReturnedAmount, u.ReturnedBase, u.ReturnedAmount, checkedAt, u.ID, u.ID); err != nil {
			return fmt.Errorf("update ed sale %d returns: %w", u.ID, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}

	return nil
}
