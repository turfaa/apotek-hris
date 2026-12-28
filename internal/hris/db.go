package hris

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/jmoiron/sqlx"
	"github.com/shopspring/decimal"
)

type DB struct {
	db *sqlx.DB
}

type Queryer interface {
	GetContext(ctx context.Context, dest any, query string, args ...any) error
	SelectContext(ctx context.Context, dest any, query string, args ...any) error
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	Rebind(query string) string
}

// uniqueViolation is the Postgres error code of a unique constraint violation.
const uniqueViolation = "23505"

// employeeColumns are the columns of an Employee.
const employeeColumns = `id, name, shift_fee, show_in_attendances, is_active, email, vmedis_salesman_name, vmedis_cashier_username, created_at, updated_at`

func New(db *sqlx.DB) *DB {
	return &DB{db: db}
}

func (d *DB) GetEmployees(ctx context.Context) ([]Employee, error) {
	query := `
	SELECT ` + employeeColumns + `
	FROM employees
	ORDER BY id ASC`
	query = d.db.Rebind(query)

	var employees []Employee
	if err := d.db.SelectContext(ctx, &employees, query); err != nil {
		return []Employee{}, fmt.Errorf("select context from db: %w", err)
	}

	return employees, nil
}

func (d *DB) GetEmployeesByIDs(ctx context.Context, ids []int64) ([]Employee, error) {
	if len(ids) == 0 {
		return []Employee{}, nil
	}

	query := `
	SELECT ` + employeeColumns + `
	FROM employees
	WHERE id IN (?)`

	query, args, err := sqlx.In(query, ids)
	if err != nil {
		return nil, fmt.Errorf("sqlx.In: %w", err)
	}

	query = d.db.Rebind(query)

	var employees []Employee
	if err := d.db.SelectContext(ctx, &employees, query, args...); err != nil {
		return nil, fmt.Errorf("select context from db: %w", err)
	}

	return employees, nil
}

func (d *DB) GetEmployee(ctx context.Context, id int64) (Employee, error) {
	query := `
	SELECT ` + employeeColumns + `
	FROM employees
	WHERE id = ?`
	query = d.db.Rebind(query)
	args := []any{id}

	var employee Employee
	if err := d.db.GetContext(ctx, &employee, query, args...); err != nil {
		return Employee{}, fmt.Errorf("get context from db: %w", err)
	}

	return employee, nil
}

func (d *DB) CreateEmployee(ctx context.Context, request CreateEmployeeRequest) (Employee, error) {
	query := `
	INSERT INTO employees (name, shift_fee, show_in_attendances, is_active, email)
	VALUES (?, ?, ?, ?, NULLIF(?::text, ''))
	RETURNING ` + employeeColumns
	query = d.db.Rebind(query)

	showInAttendances := true
	if request.ShowInAttendances != nil {
		showInAttendances = *request.ShowInAttendances
	}

	isActive := true
	if request.IsActive != nil {
		isActive = *request.IsActive
	}

	args := []any{request.Name, request.ShiftFee, showInAttendances, isActive, request.Email}

	var employee Employee
	if err := d.db.GetContext(ctx, &employee, query, args...); err != nil {
		return Employee{}, fmt.Errorf("get context from db: %w", err)
	}

	return employee, nil
}

func (d *DB) UpdateEmployee(ctx context.Context, id int64, request UpdateEmployeeRequest) (Employee, error) {
	query := `
	UPDATE employees
	SET name = ?, shift_fee = ?, show_in_attendances = COALESCE(?, show_in_attendances), is_active = COALESCE(?, is_active),
		email = CASE WHEN ?::boolean THEN NULLIF(?::text, '') ELSE email END,
		vmedis_salesman_name = CASE WHEN ?::boolean THEN NULLIF(TRIM(?::text), '') ELSE vmedis_salesman_name END,
		vmedis_cashier_username = CASE WHEN ?::boolean THEN NULLIF(TRIM(?::text), '') ELSE vmedis_cashier_username END,
		updated_at = CURRENT_TIMESTAMP
	WHERE id = ?
	RETURNING ` + employeeColumns
	query = d.db.Rebind(query)
	args := []any{
		request.Name, request.ShiftFee, request.ShowInAttendances, request.IsActive,
		request.Email != nil, request.Email,
		request.VmedisSalesmanName != nil, request.VmedisSalesmanName,
		request.VmedisCashierUsername != nil, request.VmedisCashierUsername,
		id,
	}

	var employee Employee
	if err := d.db.GetContext(ctx, &employee, query, args...); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation && strings.Contains(pgErr.ConstraintName, "vmedis") {
			return Employee{}, ErrVmedisNameTaken
		}
		return Employee{}, fmt.Errorf("get context from db: %w", err)
	}

	return employee, nil
}

func (d *DB) UpdateEmployeeShiftFee(ctx context.Context, id int64, shiftFee decimal.Decimal) (Employee, error) {
	query := `
	UPDATE employees 
	SET shift_fee = ?, updated_at = CURRENT_TIMESTAMP
	WHERE id = ? 
	RETURNING ` + employeeColumns
	query = d.db.Rebind(query)
	args := []any{shiftFee, id}

	var employee Employee
	if err := d.db.GetContext(ctx, &employee, query, args...); err != nil {
		return Employee{}, fmt.Errorf("get context from db: %w", err)
	}

	return employee, nil
}

func (d *DB) CreateLeaveBalanceChange(ctx context.Context, employeeID int64, changeAmount int, description string) error {
	query := `
	INSERT INTO leave_balance_changes (employee_id, change_amount, description)
	VALUES (?, ?, ?)`
	query = d.db.Rebind(query)
	args := []any{employeeID, changeAmount, description}

	if _, err := d.db.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("exec context to db: %w", err)
	}

	return nil
}

func (d *DB) GetWorkLogsBetween(ctx context.Context, startDate time.Time, endDate time.Time) ([]WorkLog, error) {
	workLogs, _, err := d.ListWorkLogs(ctx, WorkLogFilter{From: startDate, To: endDate})
	return workLogs, err
}

func (d *DB) GetEmployeeWorkLogsBetween(ctx context.Context, employeeID int64, startDate time.Time, endDate time.Time) ([]WorkLog, error) {
	workLogs, _, err := d.ListWorkLogs(ctx, WorkLogFilter{From: startDate, To: endDate, EmployeeID: &employeeID})
	return workLogs, err
}

// ListWorkLogs returns the work logs matching filter. When filter.Page is set,
// it returns that page, newest first, and the number of matching work logs;
// otherwise it returns every match in the database's order and a total of
// len(workLogs).
func (d *DB) ListWorkLogs(ctx context.Context, filter WorkLogFilter) ([]WorkLog, int, error) {
	startDate, endDate := filter.From, filter.To
	if startDate.After(endDate) {
		startDate, endDate = endDate, startDate
	}

	where := `
	WHERE wl.deleted_at IS NULL
	AND wl.created_at BETWEEN ? AND ?`
	args := []any{startDate, endDate}
	if filter.EmployeeID != nil {
		where += `
	AND wl.employee_id = ?`
		args = append(args, *filter.EmployeeID)
	}

	query := `
	SELECT 
		wl.id, wl.patient_name, wl.created_at, wl.deleted_at, wl.deleted_by,
		e.id AS "employee.id",
		e.name AS "employee.name",
		e.shift_fee AS "employee.shift_fee",
		e.created_at AS "employee.created_at",
		e.updated_at AS "employee.updated_at"
	FROM work_logs wl
	JOIN employees e ON wl.employee_id = e.id` + where
	selectArgs := args
	if filter.Page != nil {
		query += `
	ORDER BY wl.created_at DESC, wl.id DESC
	LIMIT ? OFFSET ?`
		selectArgs = append(append([]any{}, args...), filter.Page.Size, filter.Page.Offset())
	}
	query = d.db.Rebind(query)

	var workLogs []WorkLog
	if err := d.db.SelectContext(ctx, &workLogs, query, selectArgs...); err != nil {
		return []WorkLog{}, 0, fmt.Errorf("select context from db: %w", err)
	}

	total := len(workLogs)
	if filter.Page != nil {
		countQuery := d.db.Rebind(`
	SELECT COUNT(*)
	FROM work_logs wl
	JOIN employees e ON wl.employee_id = e.id` + where)
		if err := d.db.GetContext(ctx, &total, countQuery, args...); err != nil {
			return []WorkLog{}, 0, fmt.Errorf("count work logs: %w", err)
		}
	}

	if len(workLogs) == 0 {
		return nil, total, nil
	}

	workLogIDs := make([]int64, len(workLogs))
	for i, workLog := range workLogs {
		workLogIDs[i] = workLog.ID
	}

	workLogUnitsByWorkLogID, err := d.GetWorkLogUnitsByWorkLogIDs(ctx, workLogIDs)
	if err != nil {
		return []WorkLog{}, 0, fmt.Errorf("get work log units by work log ids: %w", err)
	}

	for i, workLog := range workLogs {
		workLog.Units = workLogUnitsByWorkLogID[workLog.ID]
		workLogs[i] = workLog
	}

	return workLogs, total, nil
}

func (d *DB) GetWorkLog(ctx context.Context, id int64) (WorkLog, error) {
	query := `
	SELECT 
		wl.id, wl.patient_name, wl.created_at, wl.deleted_at, wl.deleted_by,
		e.id AS "employee.id",
		e.name AS "employee.name",
		e.shift_fee AS "employee.shift_fee",
		e.created_at AS "employee.created_at",
		e.updated_at AS "employee.updated_at"
	FROM work_logs wl
	JOIN employees e ON wl.employee_id = e.id
	WHERE wl.deleted_at IS NULL AND wl.id = ?`
	query = d.db.Rebind(query)
	args := []any{id}

	var workLog WorkLog
	if err := d.db.GetContext(ctx, &workLog, query, args...); err != nil {
		return WorkLog{}, fmt.Errorf("get context from db: %w", err)
	}

	workLogUnits, err := d.GetWorkLogUnitsByWorkLogIDs(ctx, []int64{id})
	if err != nil {
		return WorkLog{}, fmt.Errorf("get work log units by work log ids: %w", err)
	}
	workLog.Units = workLogUnits[id]

	return workLog, nil
}

func (d *DB) CreateWorkLog(ctx context.Context, request CreateWorkLogRequest) (workLog WorkLog, returnedErr error) {
	tx, err := d.db.BeginTxx(ctx, nil)
	if err != nil {
		return WorkLog{}, fmt.Errorf("begin tx: %w", err)
	}
	defer func() {
		if returnedErr != nil {
			_ = tx.Rollback()
		} else {
			_ = tx.Commit()
		}
	}()

	defer func() {
		if r := recover(); r != nil {
			returnedErr = fmt.Errorf("panic: %v", r)
		}
	}()

	query := `
	WITH inserted_work_log AS (
		INSERT INTO work_logs (employee_id, patient_name)
		VALUES (?, ?)
		RETURNING id, employee_id, patient_name, created_at
	)
	SELECT 
		iwl.id AS "id",
		iwl.patient_name AS "patient_name",
		iwl.created_at AS "created_at",
		e.id AS "employee.id",
		e.name AS "employee.name",
		e.shift_fee AS "employee.shift_fee",
		e.created_at AS "employee.created_at",
		e.updated_at AS "employee.updated_at"
	FROM inserted_work_log iwl
	JOIN employees e ON iwl.employee_id = e.id`
	query = d.db.Rebind(query)
	args := []any{request.EmployeeID, request.PatientName}

	if err := tx.GetContext(ctx, &workLog, query, args...); err != nil {
		return WorkLog{}, fmt.Errorf("get context from db: %w", err)
	}

	workLog.Units, err = d.CreateWorkLogUnitsWithQueryer(ctx, tx, workLog.ID, request.Units)
	if err != nil {
		return WorkLog{}, fmt.Errorf("create work log units: %w", err)
	}

	return workLog, nil
}

func (d *DB) CreateWorkLogUnitsWithQueryer(ctx context.Context, queryer Queryer, workLogID int64, units []CreateWorkLogUnitRequest) ([]WorkLogUnit, error) {
	query := `
	WITH inserted_work_log_units AS (
		INSERT INTO work_log_units (work_log_id, work_type_id, work_outcome, work_multiplier)
		SELECT 
			?, -- work_log_id
			t.work_type_id,
			t.work_outcome,
			wt.multiplier -- Set work_multiplier from work type's multiplier
		FROM unnest(?::bigint[], ?::text[]) AS t(work_type_id, work_outcome)
		JOIN work_types wt ON t.work_type_id = wt.id
		RETURNING id, work_type_id, work_outcome, work_multiplier
	)
	SELECT 
		iwl.id AS "id", 
		iwl.work_outcome AS "work_outcome",
		iwl.work_multiplier AS "work_multiplier",
		wt.id AS "work_type.id",
		wt.name AS "work_type.name",
		wt.outcome_unit AS "work_type.outcome_unit",
		wt.multiplier AS "work_type.multiplier",
		wt.notes AS "work_type.notes"
	FROM inserted_work_log_units iwl
	JOIN work_types wt ON iwl.work_type_id = wt.id`
	query = queryer.Rebind(query)

	workTypeIDs := make([]int64, len(units))
	workOutcomes := make([]string, len(units))
	for i, unit := range units {
		workTypeIDs[i] = unit.WorkTypeID
		workOutcomes[i] = unit.WorkOutcome
	}

	args := []any{workLogID, workTypeIDs, workOutcomes}

	var workLogUnits []WorkLogUnit
	if err := queryer.SelectContext(ctx, &workLogUnits, query, args...); err != nil {
		return []WorkLogUnit{}, fmt.Errorf("select context from db: %w", err)
	}

	return workLogUnits, nil
}

func (d *DB) GetWorkLogUnitsByWorkLogID(ctx context.Context, workLogID int64) ([]WorkLogUnit, error) {
	workLogUnits, err := d.GetWorkLogUnitsByWorkLogIDs(ctx, []int64{workLogID})
	if err != nil {
		return []WorkLogUnit{}, fmt.Errorf("get work log units by work log ids: %w", err)
	}

	return workLogUnits[workLogID], nil
}

func (d *DB) GetWorkLogUnitsByWorkLogIDs(ctx context.Context, workLogIDs []int64) (map[int64][]WorkLogUnit, error) {
	query := `
	SELECT 
		wlu.id AS "id",
		wlu.work_outcome AS "work_outcome",
		wlu.work_log_id,
		wlu.work_multiplier,
		wlu.deleted_at,
		wlu.deleted_by,
		wt.id AS "work_type.id",
		wt.name AS "work_type.name",
		wt.outcome_unit AS "work_type.outcome_unit",
		wt.multiplier AS "work_type.multiplier",
		wt.notes AS "work_type.notes"
	FROM work_log_units wlu
	JOIN work_types wt ON wlu.work_type_id = wt.id
	WHERE wlu.deleted_at IS NULL AND wlu.work_log_id = ANY(?)`
	query = d.db.Rebind(query)
	args := []any{workLogIDs}

	type workLogUnitWithWorkLogID struct {
		WorkLogUnit
		WorkLogID int64 `db:"work_log_id"`
	}

	var workLogUnits []workLogUnitWithWorkLogID
	if err := d.db.SelectContext(ctx, &workLogUnits, query, args...); err != nil {
		return nil, fmt.Errorf("select context from db: %w", err)
	}

	result := make(map[int64][]WorkLogUnit)
	for _, workLogUnit := range workLogUnits {
		result[workLogUnit.WorkLogID] = append(result[workLogUnit.WorkLogID], workLogUnit.WorkLogUnit)
	}

	return result, nil
}

func (d *DB) GetWorkTypes(ctx context.Context) ([]WorkType, error) {
	query := `
	SELECT id, name, outcome_unit, multiplier, notes
	FROM work_types`
	query = d.db.Rebind(query)

	var workTypes []WorkType
	if err := d.db.SelectContext(ctx, &workTypes, query); err != nil {
		return []WorkType{}, fmt.Errorf("select context from db: %w", err)
	}

	return workTypes, nil
}

func (d *DB) GetWorkType(ctx context.Context, id int64) (WorkType, error) {
	return d.GetWorkTypeQueryer(ctx, d.db, id)
}

func (d *DB) GetWorkTypeQueryer(ctx context.Context, queryer Queryer, id int64) (WorkType, error) {
	query := `
	SELECT id, name, outcome_unit, multiplier
	FROM work_types
	WHERE id = ?`
	query = queryer.Rebind(query)
	args := []any{id}

	var workType WorkType
	if err := queryer.GetContext(ctx, &workType, query, args...); err != nil {
		return WorkType{}, fmt.Errorf("get context from db: %w", err)
	}

	return workType, nil
}

func (d *DB) CreateWorkType(ctx context.Context, request CreateWorkTypeRequest) (WorkType, error) {
	query := `
	INSERT INTO work_types (name, outcome_unit, multiplier, notes)
	VALUES (?, ?, ?, ?)
	RETURNING id, name, outcome_unit, multiplier, notes`
	query = d.db.Rebind(query)
	args := []any{request.Name, request.OutcomeUnit, request.Multiplier, request.Notes}

	var workType WorkType
	if err := d.db.GetContext(ctx, &workType, query, args...); err != nil {
		return WorkType{}, fmt.Errorf("get context from db: %w", err)
	}

	return workType, nil
}

func (d *DB) DeleteWorkLog(ctx context.Context, id int64, employeeID int64) error {
	tx, err := d.db.BeginTxx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		} else {
			_ = tx.Commit()
		}
	}()

	if err := d.softDeleteWorkLogUnits(ctx, tx, id, employeeID); err != nil {
		return fmt.Errorf("soft delete work log units: %w", err)
	}

	if err := d.softDeleteWorkLog(ctx, tx, id, employeeID); err != nil {
		return fmt.Errorf("soft delete work log: %w", err)
	}

	return nil
}

func (d *DB) softDeleteWorkLogUnits(ctx context.Context, tx *sqlx.Tx, workLogID int64, employeeID int64) error {
	query := `
	UPDATE work_log_units 
	SET deleted_at = CURRENT_TIMESTAMP, deleted_by = ?
	WHERE work_log_id = ? AND deleted_at IS NULL`
	query = tx.Rebind(query)
	args := []any{employeeID, workLogID}

	if _, err := tx.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("exec context to db: %w", err)
	}

	return nil
}

func (d *DB) softDeleteWorkLog(ctx context.Context, tx *sqlx.Tx, id int64, employeeID int64) error {
	query := `
	UPDATE work_logs 
	SET deleted_at = CURRENT_TIMESTAMP, deleted_by = ?
	WHERE id = ? AND deleted_at IS NULL`
	query = tx.Rebind(query)
	args := []any{employeeID, id}

	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("exec context to db: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("rows affected: %w", err)
	}

	if rowsAffected == 0 {
		return ErrWorkLogNotFound
	}

	return nil
}
