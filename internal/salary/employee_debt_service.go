package salary

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/shopspring/decimal"
	"github.com/turfaa/apotek-hris/internal/hris"
	"github.com/turfaa/apotek-hris/pkg/timex"
	"github.com/turfaa/apotek-hris/pkg/vmedisproxy"
	"golang.org/x/sync/errgroup"
)

// salaryConcurrency is how many employees' salaries are calculated at a time.
const salaryConcurrency = 4

// debtLedger is the employee receivable account as read from Vmedis.
type debtLedger struct {
	entries    []vmedisproxy.LedgerEntry
	startMonth timex.Month
	fetchedAt  time.Time
}

// debtState is the debts as of a month: the ledger with what HRIS recorded.
type debtState struct {
	journals    []EmployeeDebtJournal
	assignments map[string]debtAssignment
	balances    map[int64]*EmployeeDebt
	snapshotIDs map[int64]int64
	manual      map[int64]bool
	difference  decimal.Decimal
}

// GetEmployeeDebts returns the employees' debts as of the month, reading the
// journals from Vmedis as email.
func (s *Service) GetEmployeeDebts(ctx context.Context, email string, month timex.Month) (EmployeeDebts, error) {
	ledger, err := s.readDebtLedger(ctx, email, month)
	if err != nil {
		return EmployeeDebts{}, err
	}
	employees, err := s.hrisService.GetEmployees(ctx)
	if err != nil {
		return EmployeeDebts{}, fmt.Errorf("get employees: %w", err)
	}
	return s.employeeDebts(ctx, email, month, ledger, employees)
}

// SaveEmployeeDebts saves whose the journals are and adds the deductions to
// the month's salaries, all or nothing, and returns the debts after that. The
// journals are read again first: a debt that isn't what the user saw refuses
// it (EmployeeDebtConflictError).
func (s *Service) SaveEmployeeDebts(ctx context.Context, email string, month timex.Month, req SaveEmployeeDebtsRequest) (EmployeeDebts, error) {
	if email == "" {
		return EmployeeDebts{}, &EmployeeDebtRequestError{Message: "header X-Email wajib diisi"}
	}

	ledger, err := s.readDebtLedger(ctx, email, month)
	if err != nil {
		return EmployeeDebts{}, err
	}
	employees, err := s.hrisService.GetEmployees(ctx)
	if err != nil {
		return EmployeeDebts{}, fmt.Errorf("get employees: %w", err)
	}

	// In the order every request locks salary months.
	lockedIDs := make([]int64, len(req.Deductions))
	for i, d := range req.Deductions {
		lockedIDs[i] = d.EmployeeID
	}
	slices.Sort(lockedIDs)

	err = s.db.withEmployeeDebtLock(ctx, func(tx *sqlx.Tx) error {
		for _, id := range lockedIDs {
			if err := lockSalaryMonth(ctx, tx, id, month); err != nil {
				return err
			}
		}

		if err := s.saveDebtAssignments(ctx, tx, email, month, ledger, employees, req.Assignments); err != nil {
			return err
		}
		if len(req.Deductions) == 0 {
			return nil
		}

		// The matches just saved count.
		state, err := s.debtState(ctx, tx, month, ledger)
		if err != nil {
			return err
		}
		if err := checkDebtDeductions(state, employees, req.Deductions); err != nil {
			return err
		}
		for _, deduction := range req.Deductions {
			if err := s.db.createDebtDeduction(ctx, tx, month, deduction, email); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return EmployeeDebts{}, err
	}

	return s.employeeDebts(ctx, email, month, ledger, employees)
}

func (s *Service) saveDebtAssignments(
	ctx context.Context,
	tx *sqlx.Tx,
	email string,
	month timex.Month,
	ledger debtLedger,
	employees []hris.Employee,
	assignments []EmployeeDebtAssignment,
) error {
	state, err := s.debtState(ctx, tx, month, ledger)
	if err != nil {
		return err
	}
	known := make(map[string]bool, len(state.journals))
	for _, j := range state.journals {
		known[j.VoucherNo] = true
	}

	for _, a := range assignments {
		switch {
		case !known[a.VoucherNo]:
			return &EmployeeDebtRequestError{Message: fmt.Sprintf("jurnal %q tidak ada di Piutang Pegawai, atau dipilih dua kali", a.VoucherNo)}
		case (a.EmployeeID == nil) != a.Ignored:
			return &EmployeeDebtRequestError{Message: fmt.Sprintf("jurnal %s harus punya karyawan atau diabaikan", a.VoucherNo)}
		case a.EmployeeID != nil && employeeNamed(employees, *a.EmployeeID) == nil:
			return &EmployeeDebtRequestError{Message: fmt.Sprintf("karyawan %d tidak ditemukan", *a.EmployeeID)}
		}
		delete(known, a.VoucherNo)

		if err := s.db.saveDebtAssignment(ctx, tx, a, email); err != nil {
			return err
		}
	}
	return nil
}

// checkDebtDeductions returns why the deductions can't be added, if so.
func checkDebtDeductions(state debtState, employees []hris.Employee, deductions []EmployeeDebtDeductionRequest) error {
	var changes []EmployeeDebtChange
	seen := map[int64]bool{}
	for _, d := range deductions {
		employee := employeeNamed(employees, d.EmployeeID)
		if employee == nil {
			return &EmployeeDebtRequestError{Message: fmt.Sprintf("karyawan %d tidak ditemukan", d.EmployeeID)}
		}
		if seen[d.EmployeeID] {
			return &EmployeeDebtRequestError{Message: fmt.Sprintf("potongan %s dikirim dua kali", employee.Name)}
		}
		seen[d.EmployeeID] = true
		if !d.Amount.IsPositive() || !d.Amount.IsInteger() {
			return &EmployeeDebtRequestError{Message: fmt.Sprintf("potongan %s harus rupiah bulat lebih dari 0", employee.Name)}
		}

		balance := state.balances[d.EmployeeID]
		if balance == nil {
			balance = &EmployeeDebt{}
		}
		if balance.Deduction != nil {
			return &EmployeeDebtConflictError{Message: fmt.Sprintf("Kasbon %s sudah dipotong di bulan ini", employee.Name)}
		}
		if _, ok := state.snapshotIDs[d.EmployeeID]; ok {
			return &EmployeeDebtConflictError{Message: fmt.Sprintf("%s sudah punya snapshot gaji bulan ini", employee.Name)}
		}
		if state.manual[d.EmployeeID] {
			return &EmployeeDebtConflictError{Message: fmt.Sprintf("%s sudah punya komponen kasbon manual di bulan ini", employee.Name)}
		}
		if !balance.Debt.Equal(d.ExpectedDebt) {
			changes = append(changes, EmployeeDebtChange{EmployeeID: d.EmployeeID, ExpectedDebt: d.ExpectedDebt, Debt: balance.Debt})
			continue
		}
		if d.Amount.GreaterThan(balance.Debt) {
			return &EmployeeDebtRequestError{Message: fmt.Sprintf("potongan %s lebih besar dari utangnya", employee.Name)}
		}
	}
	if len(changes) > 0 {
		return &EmployeeDebtConflictError{Message: "Utang berubah sejak halaman dibuka", Changes: changes}
	}
	return nil
}

func employeeNamed(employees []hris.Employee, id int64) *hris.Employee {
	i := slices.IndexFunc(employees, func(e hris.Employee) bool { return e.ID == id })
	if i < 0 {
		return nil
	}
	return &employees[i]
}

// readDebtLedger reads the employee receivable account from the start month
// until today. It is never cached.
func (s *Service) readDebtLedger(ctx context.Context, email string, month timex.Month) (debtLedger, error) {
	startMonth, err := s.employeeDebt.Month()
	if err != nil {
		return debtLedger{}, err
	}
	if month.Before(startMonth) {
		return debtLedger{}, &EmployeeDebtRequestError{Message: fmt.Sprintf("Kasbon dicatat mulai %s", startMonth)}
	}
	if !s.journalConfigured() {
		return debtLedger{}, fmt.Errorf("%w: %w", ErrEmployeeDebtLedger, ErrJournalNotConfigured)
	}

	now := s.now()
	entries, err := s.journalProxy.ListLedgerEntries(ctx, email, s.journal.Accounts.EmployeeReceivable, startMonth.String()+"-01", now.Format(time.DateOnly))
	if err != nil {
		return debtLedger{}, fmt.Errorf("%w: %w", ErrEmployeeDebtLedger, err)
	}
	return debtLedger{entries: entries, startMonth: startMonth, fetchedAt: now}, nil
}

func (s *Service) debtState(ctx context.Context, q sqlx.QueryerContext, month timex.Month, ledger debtLedger) (debtState, error) {
	repayments, err := s.db.getPostedRepayments(ctx, q)
	if err != nil {
		return debtState{}, err
	}
	assignments, err := s.db.getDebtAssignments(ctx, q)
	if err != nil {
		return debtState{}, err
	}
	deductions, err := s.db.getDebtDeductions(ctx, q, ledger.fetchedAt)
	if err != nil {
		return debtState{}, err
	}
	snapshotIDs, manual, err := s.db.getDebtBlocks(ctx, q, month)
	if err != nil {
		return debtState{}, err
	}

	journals, postedRepaid := debtJournals(ledger.entries, repayments)

	// The account moved by the journals less the repayments posted from
	// salaries; the balances here, with the journals that are ignored or not
	// matched yet, by the journals less the deductions. Deductions whose
	// salary isn't posted yet aside, what remains is the difference.
	difference := postedRepaid.Neg()
	for _, d := range deductions {
		if d.Posted {
			difference = difference.Add(d.Amount)
		}
	}

	return debtState{
		journals:    journals,
		assignments: assignments,
		balances:    employeeBalances(journals, assignments, deductions, month),
		snapshotIDs: snapshotIDs,
		manual:      manual,
		difference:  difference,
	}, nil
}

func (s *Service) employeeDebts(ctx context.Context, email string, month timex.Month, ledger debtLedger, employees []hris.Employee) (EmployeeDebts, error) {
	state, err := s.debtState(ctx, s.db.db, month, ledger)
	if err != nil {
		return EmployeeDebts{}, err
	}

	res := EmployeeDebts{
		Month:             month,
		StartMonth:        ledger.startMonth,
		FetchedAt:         ledger.fetchedAt,
		Journals:          []EmployeeDebtJournal{},
		Employees:         []EmployeeDebt{},
		AccountDifference: state.difference,
	}

	for _, j := range state.journals {
		assignment, saved := state.assignments[j.VoucherNo]
		if !listedInMonth(j, saved, month) {
			continue
		}
		j.EmployeeID = assignment.EmployeeID
		j.Ignored = assignment.Ignored
		j.SuggestedEmployeeID = suggestEmployee(j.Description, employees)
		res.Journals = append(res.Journals, j)
	}

	for _, e := range employees {
		balance, ok := state.balances[e.ID]
		if !ok {
			if !e.IsActive {
				continue
			}
			balance = &EmployeeDebt{EmployeeID: e.ID}
		}

		if id, ok := state.snapshotIDs[e.ID]; ok {
			balance.SnapshotID = &id
		}
		switch {
		case balance.SnapshotID != nil:
			balance.BlockedReason = new(DebtBlockedSnapshot)
		case state.manual[e.ID]:
			balance.BlockedReason = new(DebtBlockedManualComponent)
		case balance.Debt.IsNegative():
			balance.BlockedReason = new(DebtBlockedOverpaid)
		}
		res.Employees = append(res.Employees, *balance)
	}
	slices.SortFunc(res.Employees, func(a, b EmployeeDebt) int { return cmp.Compare(a.EmployeeID, b.EmployeeID) })

	eg, gCtx := errgroup.WithContext(ctx)
	eg.SetLimit(salaryConcurrency)
	for i := range res.Employees {
		employee := &res.Employees[i]
		eg.Go(func() error {
			salary, err := s.GetSalary(gCtx, email, employee.EmployeeID, month)
			if err != nil {
				return fmt.Errorf("calculate salary of employee %d: %w", employee.EmployeeID, err)
			}
			employee.SalaryTotal = salary.Total()
			return nil
		})
	}
	if err := eg.Wait(); err != nil {
		return EmployeeDebts{}, err
	}

	return res, nil
}

// DeleteAdditionalComponent deletes an additional component. One that deducts
// a debt gives the debt back, so it is refused (ErrEmployeeDebtSnapshotted)
// while the month's salary is snapshotted with it. email is who deletes it.
func (s *Service) DeleteAdditionalComponent(ctx context.Context, email string, employeeID int64, month timex.Month, id int64) error {
	var fromDebt bool
	err := s.db.withEmployeeDebtLock(ctx, func(tx *sqlx.Tx) error {
		if err := lockSalaryMonth(ctx, tx, employeeID, month); err != nil {
			return err
		}

		var snapshotted bool
		if err := tx.QueryRowxContext(ctx, `
			SELECT
				EXISTS (SELECT 1 FROM salary_employee_debt_deductions WHERE component_id = $1 AND employee_id = $2 AND month = $3),
				EXISTS (SELECT 1 FROM salary_snapshots WHERE employee_id = $2 AND month = $3 AND deleted_at IS NULL)
		`, id, employeeID, month).Scan(&fromDebt, &snapshotted); err != nil {
			return fmt.Errorf("check debt deduction: %w", err)
		}
		if fromDebt && snapshotted {
			return ErrEmployeeDebtSnapshotted
		}
		return s.db.DeleteAdditionalComponent(ctx, tx, employeeID, month, id)
	})
	if err != nil {
		return err
	}

	if fromDebt {
		slog.InfoContext(ctx, "Employee debt deduction deleted", "component_id", id, "employee_id", employeeID, "month", month.String(), "deleted_by", strings.TrimSpace(email))
	}
	return nil
}
