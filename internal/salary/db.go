package salary

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jmoiron/sqlx"
	"github.com/turfaa/apotek-hris/pkg/timex"
)

type DB struct {
	db *sqlx.DB
}

func NewDB(db *sqlx.DB) *DB {
	return &DB{db: db}
}

func (d *DB) GetEmployeeStaticComponents(ctx context.Context, employeeID int64) ([]StaticComponent, error) {
	query := `
		SELECT id, employee_id, description, amount, multiplier, created_at
		FROM salary_static_components
		WHERE employee_id = ?
		ORDER BY id ASC
	`

	query = d.db.Rebind(query)
	args := []any{employeeID}

	var staticComponents []StaticComponent
	if err := d.db.SelectContext(ctx, &staticComponents, query, args...); err != nil {
		return nil, fmt.Errorf("d.db.SelectContext: %w", err)
	}

	return staticComponents, nil
}

func (d *DB) CreateStaticComponent(
	ctx context.Context,
	employeeID int64,
	component Component,
) (StaticComponent, error) {
	query := `
		INSERT INTO salary_static_components (employee_id, description, amount, multiplier, created_at)
		VALUES (?, ?, ?, ?, NOW())
		RETURNING id, employee_id, description, amount, multiplier, created_at
	`

	query = d.db.Rebind(query)
	args := []any{employeeID, component.Description, component.Amount, component.Multiplier}

	var staticComponent StaticComponent
	if err := d.db.GetContext(ctx, &staticComponent, query, args...); err != nil {
		return StaticComponent{}, fmt.Errorf("d.db.GetContext: %w", err)
	}

	return staticComponent, nil
}

func (d *DB) DeleteStaticComponent(ctx context.Context, employeeID int64, id int64) error {
	query := `
		DELETE FROM salary_static_components WHERE id = ? AND employee_id = ?
	`
	query = d.db.Rebind(query)
	args := []any{id, employeeID}

	if _, err := d.db.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("exec context to db: %w", err)
	}

	return nil
}

func (d *DB) GetEmployeeAdditionalComponents(ctx context.Context, employeeID int64, month timex.Month) ([]AdditionalComponent, error) {
	query := `
		SELECT id, employee_id, month, description, amount, multiplier, created_at,
			EXISTS (SELECT 1 FROM salary_employee_debt_deductions d WHERE d.component_id = salary_additional_components.id) AS from_employee_debt
		FROM salary_additional_components
		WHERE employee_id = ? AND month = ?
		ORDER BY id ASC
	`

	query = d.db.Rebind(query)
	args := []any{employeeID, month}

	var additionalComponents []AdditionalComponent
	if err := d.db.SelectContext(ctx, &additionalComponents, query, args...); err != nil {
		return nil, fmt.Errorf("d.db.SelectContext: %w", err)
	}

	return additionalComponents, nil
}

func (d *DB) CreateAdditionalComponent(
	ctx context.Context,
	employeeID int64,
	month timex.Month,
	component Component,
) (AdditionalComponent, error) {
	query := `
		INSERT INTO salary_additional_components (employee_id, month, description, amount, multiplier, created_at)
		VALUES (?, ?, ?, ?, ?, NOW())
		RETURNING id, employee_id, month, description, amount, multiplier, created_at
	`

	query = d.db.Rebind(query)
	args := []any{employeeID, month, component.Description, component.Amount, component.Multiplier}

	var additionalComponent AdditionalComponent
	if err := d.db.GetContext(ctx, &additionalComponent, query, args...); err != nil {
		return AdditionalComponent{}, fmt.Errorf("d.db.GetContext: %w", err)
	}

	return additionalComponent, nil
}

func (d *DB) BulkCreateAdditionalComponents(
	ctx context.Context,
	employeeIDs []int64,
	month timex.Month,
	component Component,
) ([]AdditionalComponent, error) {
	if len(employeeIDs) == 0 {
		return []AdditionalComponent{}, nil
	}

	// Build VALUES clause for bulk insert
	query := `
		INSERT INTO salary_additional_components (employee_id, month, description, amount, multiplier, created_at)
		VALUES
	`

	args := []any{}
	for i, employeeID := range employeeIDs {
		if i > 0 {
			query += ","
		}
		query += " (?, ?, ?, ?, ?, NOW())"
		args = append(args, employeeID, month, component.Description, component.Amount, component.Multiplier)
	}

	query += " RETURNING id, employee_id, month, description, amount, multiplier, created_at"

	query = d.db.Rebind(query)

	var additionalComponents []AdditionalComponent
	if err := d.db.SelectContext(ctx, &additionalComponents, query, args...); err != nil {
		return nil, fmt.Errorf("d.db.SelectContext: %w", err)
	}

	return additionalComponents, nil
}

// DeleteAdditionalComponent deletes an additional component by id.
// The employeeID and month are used to verify that the component belongs to the employee and month.
func (d *DB) DeleteAdditionalComponent(ctx context.Context, tx *sqlx.Tx, employeeID int64, month timex.Month, id int64) error {
	query := `
		DELETE FROM salary_additional_components WHERE id = ? AND employee_id = ? AND month = ?
	`

	query = tx.Rebind(query)
	args := []any{id, employeeID, month}

	if _, err := tx.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("tx.ExecContext: %w", err)
	}

	return nil
}

func (d *DB) GetEmployeeExtraInfos(ctx context.Context, employeeID int64, month timex.Month) ([]ExtraInfo, error) {
	query := `
		SELECT id, employee_id, month, title, description, created_at
		FROM salary_extra_infos
		WHERE employee_id = ? AND month = ?
		ORDER BY id ASC
	`

	query = d.db.Rebind(query)
	args := []any{employeeID, month}

	var extraInfos []ExtraInfo
	if err := d.db.SelectContext(ctx, &extraInfos, query, args...); err != nil {
		return nil, fmt.Errorf("d.db.SelectContext: %w", err)
	}

	return extraInfos, nil
}

func (d *DB) CreateExtraInfo(ctx context.Context, employeeID int64, month timex.Month, title string, description string) (ExtraInfo, error) {
	query := `
		INSERT INTO salary_extra_infos (employee_id, month, title, description, created_at)
		VALUES (?, ?, ?, ?, NOW())
		RETURNING id, employee_id, month, title, description, created_at
	`

	query = d.db.Rebind(query)
	args := []any{employeeID, month, title, description}

	var extraInfo ExtraInfo
	if err := d.db.GetContext(ctx, &extraInfo, query, args...); err != nil {
		return ExtraInfo{}, fmt.Errorf("d.db.GetContext: %w", err)
	}

	return extraInfo, nil
}

func (d *DB) DeleteExtraInfo(ctx context.Context, employeeID int64, month timex.Month, id int64) error {
	query := `
		DELETE FROM salary_extra_infos WHERE id = ? AND employee_id = ? AND month = ?
	`

	query = d.db.Rebind(query)
	args := []any{id, employeeID, month}

	if _, err := d.db.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("d.db.ExecContext: %w", err)
	}

	return nil
}

func (d *DB) GetSnapshots(ctx context.Context, request GetSnapshotsRequest) ([]Snapshot, error) {
	var filters []string
	var args []any

	if request.EmployeeID != nil {
		filters = append(filters, "s.employee_id = ?")
		args = append(args, *request.EmployeeID)
	}

	if request.Month != nil {
		filters = append(filters, "s.month = ?")
		args = append(args, *request.Month)
	}

	filters = append(filters, "s.deleted_at IS NULL")

	filter := "WHERE " + strings.Join(filters, " AND ")

	query := `
		SELECT s.id, s.employee_id, s.month, s.salary, s.created_at, s.deleted_at, ` + snapshotJournalStatusColumn + `
		FROM salary_snapshots s
		` + snapshotJournalStatusJoin + `
		` + filter + `
		ORDER BY s.id DESC
	`

	query = d.db.Rebind(query)

	var snapshotDBs []SnapshotDB
	if err := d.db.SelectContext(ctx, &snapshotDBs, query, args...); err != nil {
		return nil, fmt.Errorf("d.db.SelectContext: %w", err)
	}

	snapshots := make([]Snapshot, len(snapshotDBs))
	for i, snapshotDB := range snapshotDBs {
		snapshot, err := snapshotDB.ToSnapshot()
		if err != nil {
			return nil, fmt.Errorf("to snapshot: %w", err)
		}

		snapshots[i] = snapshot
	}

	return snapshots, nil
}

func (d *DB) GetSnapshot(ctx context.Context, id int64) (Snapshot, error) {
	query := `
		SELECT s.id, s.employee_id, s.month, s.salary, s.created_at, ` + snapshotJournalStatusColumn + `
		FROM salary_snapshots s
		` + snapshotJournalStatusJoin + `
		WHERE s.id = ? AND s.deleted_at IS NULL
	`

	query = d.db.Rebind(query)
	args := []any{id}

	var snapshotDB SnapshotDB
	if err := d.db.GetContext(ctx, &snapshotDB, query, args...); err != nil {
		return Snapshot{}, fmt.Errorf("d.db.GetContext: %w", err)
	}

	snapshot, err := snapshotDB.ToSnapshot()
	if err != nil {
		return Snapshot{}, fmt.Errorf("snapshotDB.ToSnapshot: %w", err)
	}

	return snapshot, nil
}

// CreateSnapshot saves the salary, calculated with the converted leave in
// conversions and the debt deduction deductionID (0 for none). It returns
// errLeaveConversionsChanged or ErrEmployeeDebtChanging when the month's are
// no longer those: conversions and deductions take the same lock, and are
// refused once the snapshot exists.
func (d *DB) CreateSnapshot(ctx context.Context, employeeID int64, month timex.Month, salary Salary, conversions []LeaveConversion, deductionID int64) (Snapshot, error) {
	tx, err := d.db.BeginTxx(ctx, nil)
	if err != nil {
		return Snapshot{}, fmt.Errorf("d.db.BeginTxx: %w", err)
	}
	defer tx.Rollback()

	if err := lockSalaryMonth(ctx, tx, employeeID, month); err != nil {
		return Snapshot{}, err
	}

	current, err := getEmployeeLeaveConversions(ctx, tx, employeeID, month)
	if err != nil {
		return Snapshot{}, err
	}
	if !slices.EqualFunc(current, conversions, func(a, b LeaveConversion) bool { return a.ID == b.ID }) {
		return Snapshot{}, errLeaveConversionsChanged
	}

	currentDeductionID, err := d.getDebtDeductionID(ctx, tx, employeeID, month)
	if err != nil {
		return Snapshot{}, err
	}
	if currentDeductionID != deductionID {
		return Snapshot{}, ErrEmployeeDebtChanging
	}

	query := tx.Rebind(`
		INSERT INTO salary_snapshots (employee_id, month, salary, created_at)
		VALUES (?, ?, ?, NOW())
		RETURNING id, employee_id, month, salary, created_at
	`)

	var snapshotDB SnapshotDB
	if err := tx.GetContext(ctx, &snapshotDB, query, employeeID, month, salary); err != nil {
		return Snapshot{}, fmt.Errorf("tx.GetContext: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return Snapshot{}, fmt.Errorf("tx.Commit: %w", err)
	}

	return snapshotDB.ToSnapshot()
}

// DeleteSnapshot soft-deletes the snapshot. It returns sql.ErrNoRows when the
// snapshot doesn't exist (or was deleted), and ErrSnapshotPosted when it has
// journal entries in Vmedis.
func (d *DB) DeleteSnapshot(ctx context.Context, id int64) error {
	return d.WithLockedSnapshot(ctx, id, func(tx *sqlx.Tx) error {
		posted, err := d.HasJournalEntriesInVmedis(ctx, tx, id)
		if err != nil {
			return err
		}
		if posted {
			return ErrSnapshotPosted
		}

		query := tx.Rebind(`UPDATE salary_snapshots SET deleted_at = CURRENT_TIMESTAMP WHERE id = ? AND deleted_at IS NULL`)
		if _, err := tx.ExecContext(ctx, query, id); err != nil {
			return fmt.Errorf("tx.ExecContext: %w", err)
		}

		return nil
	})
}

// snapshotJournalStatusJoin joins salary_snapshots s with the journal status
// of each snapshot, selected by snapshotJournalStatusColumn. It follows
// journalStatusOf.
const snapshotJournalStatusJoin = `
	LEFT JOIN LATERAL (
		SELECT CASE
			WHEN COUNT(*) FILTER (WHERE j.status IN ('posted', 'pending')) = 0 THEN 'none'
			WHEN COUNT(*) FILTER (WHERE j.status <> 'posted') = 0 THEN 'posted'
			ELSE 'partial'
		END AS status
		FROM salary_snapshot_journal_entries j
		WHERE j.snapshot_id = s.id
	) journal ON TRUE
`

const snapshotJournalStatusColumn = `journal.status AS journal_status`
