package salary

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/shopspring/decimal"
	"github.com/turfaa/apotek-hris/internal/hris"
	"github.com/turfaa/apotek-hris/pkg/timex"
	"github.com/turfaa/apotek-hris/pkg/vmedisproxy"
)

// employeeDebtDescription is the description of the components that deduct a
// debt. It contains "utang", so posting a snapshot journals their repayment
// (isDebtComponent).
const employeeDebtDescription = "Utang kasbon"

// EmployeeDebtConfig configures deducting employees' debts (kasbon).
type EmployeeDebtConfig struct {
	// StartMonth (YYYY-MM) is the first month debts are tracked from, with
	// every balance at zero.
	StartMonth string `mapstructure:"start_month"`
}

// Month returns StartMonth, or an error when it isn't a month.
func (c EmployeeDebtConfig) Month() (timex.Month, error) {
	t, err := time.Parse("2006-01", c.StartMonth)
	if err != nil {
		return timex.Month{}, fmt.Errorf("employee_debt.start_month %q is not YYYY-MM", c.StartMonth)
	}
	return timex.MonthOf(t), nil
}

// Kinds of employee debt journals.
const (
	// DebtJournalDebt is a debit: a kasbon.
	DebtJournalDebt = "debt"
	// DebtJournalPayment is a credit: a repayment outside salaries.
	DebtJournalPayment = "payment"
)

// Reasons an employee's debt can't be deducted in a month.
const (
	// DebtBlockedSnapshot is a month whose salary is snapshotted.
	DebtBlockedSnapshot = "snapshot"
	// DebtBlockedManualComponent is a month with a kasbon component typed by
	// hand.
	DebtBlockedManualComponent = "manual_component"
	// DebtBlockedOverpaid is an employee who repaid more than they owed.
	DebtBlockedOverpaid = "overpaid"
)

var (
	// ErrEmployeeDebtSnapshotted is returned when deleting a debt deduction
	// whose month's salary is snapshotted.
	ErrEmployeeDebtSnapshotted = errors.New("potongan kasbon ini sudah ada di snapshot gaji bulan tersebut, jadi tidak bisa dihapus; hapus snapshotnya dulu")
	// ErrEmployeeDebtChanging is returned when a snapshot can't be created
	// because the employee's debt deduction keeps changing.
	ErrEmployeeDebtChanging = errors.New("potongan kasbon karyawan ini sedang diubah, coba lagi")
	// ErrEmployeeDebtLedger is returned when the journals can't be read.
	ErrEmployeeDebtLedger = errors.New("jurnal Piutang Pegawai tidak bisa diambil dari Vmedis")
)

// EmployeeDebtRequestError is an invalid request about employee debts.
type EmployeeDebtRequestError struct {
	Message string
}

func (e *EmployeeDebtRequestError) Error() string {
	return e.Message
}

// EmployeeDebtConflictError is returned when deductions can't be added as
// things are now.
type EmployeeDebtConflictError struct {
	Message string
	// Changes are the debts that differ from what the request expected.
	Changes []EmployeeDebtChange
}

func (e *EmployeeDebtConflictError) Error() string {
	return e.Message
}

// EmployeeDebtChange is a debt that differs from what a request expected.
type EmployeeDebtChange struct {
	EmployeeID   int64           `json:"employeeID"`
	ExpectedDebt decimal.Decimal `json:"expectedDebt"`
	Debt         decimal.Decimal `json:"debt"`
}

// EmployeeDebts are the employees' debts as of a salary month.
type EmployeeDebts struct {
	Month timex.Month `json:"month"`
	// StartMonth is the first month debts are tracked from.
	StartMonth timex.Month `json:"startMonth"`
	// FetchedAt is when the journals were read from Vmedis.
	FetchedAt time.Time `json:"fetchedAt"`
	// Journals are the ones to match in this month: its kasbon, the payments
	// since it began, and earlier ones without a saved choice. Oldest first.
	Journals []EmployeeDebtJournal `json:"journals"`
	// Employees are the active employees, and others with a balance.
	Employees []EmployeeDebt `json:"employees"`
	// AccountDifference is how much more Vmedis says employees owe, by the
	// account's movement since StartMonth, than the balances here do. Zero
	// when they agree.
	AccountDifference decimal.Decimal `json:"accountDifference"`
}

// EmployeeDebtJournal is a journal entry on the employee receivable account.
type EmployeeDebtJournal struct {
	VoucherNo   string          `json:"voucherNo"`
	Time        time.Time       `json:"time"`
	Description string          `json:"description"`
	Username    string          `json:"username"`
	Kind        string          `json:"kind"`
	Amount      decimal.Decimal `json:"amount"`
	// EmployeeID is the saved employee. Journals without a saved choice
	// don't count.
	EmployeeID *int64 `json:"employeeID"`
	// SuggestedEmployeeID is the employee the description names.
	SuggestedEmployeeID *int64 `json:"suggestedEmployeeID"`
	Ignored             bool   `json:"ignored"`
}

// signed is how much the journal adds to a debt.
func (j EmployeeDebtJournal) signed() decimal.Decimal {
	if j.Kind == DebtJournalPayment {
		return j.Amount.Neg()
	}
	return j.Amount
}

// EmployeeDebt is an employee's debt as of a salary month.
type EmployeeDebt struct {
	EmployeeID int64 `json:"employeeID"`
	// CarriedOver is what was left when the month began: earlier kasbon less
	// the payments and deductions before it.
	CarriedOver decimal.Decimal `json:"carriedOver"`
	// NewDebt is the month's kasbon.
	NewDebt decimal.Decimal `json:"newDebt"`
	// Paid is what was repaid since the month began, other than by the
	// month's own deduction: payments, and deductions of later months.
	Paid decimal.Decimal `json:"paid"`
	// Debt is what is still owed: CarriedOver + NewDebt - Paid, less the
	// month's deduction. Negative when overpaid.
	Debt decimal.Decimal `json:"debt"`
	// SalaryTotal is the calculated salary of the month.
	SalaryTotal decimal.Decimal `json:"salaryTotal"`
	// Deduction is the month's deduction, if added.
	Deduction *EmployeeDebtDeduction `json:"deduction"`
	// BlockedReason is why nothing can be deducted in the month, if so.
	BlockedReason *string `json:"blockedReason"`
	// SnapshotID is the month's latest salary snapshot, if there is one.
	SnapshotID *int64 `json:"snapshotID"`
}

// EmployeeDebtDeduction is a debt deduction in a salary.
type EmployeeDebtDeduction struct {
	ComponentID int64 `json:"componentID"`
	// Amount is what is deducted, positive.
	Amount decimal.Decimal `json:"amount"`
}

// SaveEmployeeDebtsRequest saves whose the journals are, and adds deductions
// to the month's salaries, all or nothing.
type SaveEmployeeDebtsRequest struct {
	Assignments []EmployeeDebtAssignment       `json:"assignments"`
	Deductions  []EmployeeDebtDeductionRequest `json:"deductions"`
}

// EmployeeDebtAssignment says whose a journal is, or that it is ignored.
type EmployeeDebtAssignment struct {
	VoucherNo  string `json:"voucherNo"`
	EmployeeID *int64 `json:"employeeID"`
	Ignored    bool   `json:"ignored"`
}

// EmployeeDebtDeductionRequest deducts Amount (positive, whole Rupiah) from
// the employee's salary.
type EmployeeDebtDeductionRequest struct {
	EmployeeID int64           `json:"employeeID"`
	Amount     decimal.Decimal `json:"amount"`
	// ExpectedDebt is the debt the user saw. Nothing is saved when it isn't
	// the debt any more.
	ExpectedDebt decimal.Decimal `json:"expectedDebt"`
}

// postedRepayments identifies the journal entries posted from salary
// snapshots for debt components.
type postedRepayments struct {
	voucherNos map[string]bool
	// unknownDescriptions are the keterangan of entries that may or may not
	// have been saved in Vmedis.
	unknownDescriptions map[string]bool
}

// debtJournals turns the account's ledger into kasbon and payments, oldest
// first, one per No. Bukti. Repayments posted from snapshots are left out,
// since the deductions already count, and summed in posted.
func debtJournals(entries []vmedisproxy.LedgerEntry, repayments postedRepayments) (journals []EmployeeDebtJournal, posted decimal.Decimal) {
	type voucher struct {
		entry vmedisproxy.LedgerEntry
		net   decimal.Decimal
	}
	var vouchers []*voucher
	byNo := map[string]*voucher{}
	for _, e := range entries {
		v, ok := byNo[e.VoucherNo]
		if !ok {
			v = &voucher{entry: e}
			byNo[e.VoucherNo] = v
			vouchers = append(vouchers, v)
		}
		v.net = v.net.Add(e.Debit).Sub(e.Credit)
	}

	for _, v := range vouchers {
		if repayments.voucherNos[v.entry.VoucherNo] ||
			(v.net.IsNegative() && repayments.unknownDescriptions[strings.TrimSpace(v.entry.Description)]) {
			posted = posted.Sub(v.net)
			continue
		}

		kind := DebtJournalDebt
		switch {
		case v.net.IsZero():
			continue
		case v.net.IsNegative():
			kind = DebtJournalPayment
		}
		journals = append(journals, EmployeeDebtJournal{
			VoucherNo:   v.entry.VoucherNo,
			Time:        v.entry.Time.In(time.Local),
			Description: v.entry.Description,
			Username:    v.entry.Username,
			Kind:        kind,
			Amount:      v.net.Abs(),
		})
	}

	slices.SortStableFunc(journals, func(a, b EmployeeDebtJournal) int {
		return cmp.Or(a.Time.Compare(b.Time), cmp.Compare(a.VoucherNo, b.VoucherNo))
	})
	return journals, posted
}

// minSuggestedNameLength is the length of the shortest part of a name that
// suggests an employee: shorter ones are often just words ("di").
const minSuggestedNameLength = 3

// suggestEmployee returns the only active employee with a part of their name
// (such as the first name) as a whole word in the description, ignoring case.
// Digits end a word, since amounts are typed right after names.
func suggestEmployee(description string, employees []hris.Employee) *int64 {
	split := func(s string) []string {
		return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) })
	}
	words := split(description)

	var suggested *int64
	for _, e := range employees {
		if !e.IsActive {
			continue
		}
		if !slices.ContainsFunc(split(e.Name), func(part string) bool {
			return utf8.RuneCountInString(part) >= minSuggestedNameLength && slices.Contains(words, part)
		}) {
			continue
		}
		if suggested != nil {
			return nil
		}
		suggested = new(e.ID)
	}
	return suggested
}

// debtAssignment is the saved choice for a journal.
type debtAssignment struct {
	VoucherNo  string `db:"voucher_no"`
	EmployeeID *int64 `db:"employee_id"`
	Ignored    bool   `db:"ignored"`
}

// debtDeduction is a recorded deduction. Amount is positive.
type debtDeduction struct {
	ID          int64           `db:"id"`
	EmployeeID  int64           `db:"employee_id"`
	Month       timex.Month     `db:"month"`
	ComponentID int64           `db:"component_id"`
	Amount      decimal.Decimal `db:"amount"`
	// Posted is whether the month's salary was posted to the journal, by
	// today.
	Posted bool `db:"posted"`
}

// employeeBalances sums the debts as of month of the employees who have a
// saved journal or a deduction. The journals are of any month.
func employeeBalances(journals []EmployeeDebtJournal, assignments map[string]debtAssignment, deductions []debtDeduction, month timex.Month) map[int64]*EmployeeDebt {
	balances := map[int64]*EmployeeDebt{}
	balance := func(employeeID int64) *EmployeeDebt {
		b, ok := balances[employeeID]
		if !ok {
			b = &EmployeeDebt{EmployeeID: employeeID}
			balances[employeeID] = b
		}
		return b
	}

	for _, j := range journals {
		assignment := assignments[j.VoucherNo]
		if assignment.EmployeeID == nil {
			continue
		}
		b := balance(*assignment.EmployeeID)
		journalMonth := timex.MonthOf(j.Time)
		switch {
		case journalMonth.Before(month):
			b.CarriedOver = b.CarriedOver.Add(j.signed())
		case j.Kind == DebtJournalPayment:
			b.Paid = b.Paid.Add(j.Amount)
		case journalMonth == month:
			b.NewDebt = b.NewDebt.Add(j.Amount)
		}
	}

	for _, d := range deductions {
		b := balance(d.EmployeeID)
		switch {
		case d.Month.Before(month):
			b.CarriedOver = b.CarriedOver.Sub(d.Amount)
		case d.Month == month:
			b.Deduction = &EmployeeDebtDeduction{ComponentID: d.ComponentID, Amount: d.Amount}
		default:
			b.Paid = b.Paid.Add(d.Amount)
		}
	}

	for _, b := range balances {
		b.Debt = b.CarriedOver.Add(b.NewDebt).Sub(b.Paid)
		if b.Deduction != nil {
			b.Debt = b.Debt.Sub(b.Deduction.Amount)
		}
	}
	return balances
}

// listedInMonth is whether a journal is shown to be matched in month.
func listedInMonth(j EmployeeDebtJournal, saved bool, month timex.Month) bool {
	journalMonth := timex.MonthOf(j.Time)
	switch {
	case journalMonth == month:
		return true
	case journalMonth.Before(month):
		return !saved
	default:
		// A later payment already lowers this month's debt; a later kasbon
		// doesn't raise it.
		return j.Kind == DebtJournalPayment
	}
}
