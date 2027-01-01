// Package edsale records near-expired (ED) drugs sold at a discount, and the
// bonus their sellers get through salary.
package edsale

import (
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/shopspring/decimal"

	"github.com/turfaa/apotek-hris/pkg/timex"
)

// Config configures ED sales.
type Config struct {
	// BonusRate is the share of a sale's base paid as bonus, e.g. "0.1". It is
	// copied onto each record when the record is made.
	BonusRate string `mapstructure:"bonus_rate"`
}

// Rate parses BonusRate. It must be between 0 and 1.
func (c Config) Rate() (decimal.Decimal, error) {
	rate, err := decimal.NewFromString(c.BonusRate)
	if err != nil {
		return decimal.Decimal{}, fmt.Errorf("ed_sales.bonus_rate %q: %w", c.BonusRate, err)
	}
	if rate.IsNegative() || rate.GreaterThan(decimal.NewFromInt(1)) {
		return decimal.Decimal{}, fmt.Errorf("ed_sales.bonus_rate %q must be between 0 and 1", c.BonusRate)
	}

	return rate, nil
}

// How a record's recipient was chosen.
const (
	SourceSalesman = "salesman"
	SourceCashier  = "cashier"
	SourceManual   = "manual"
)

// EmployeeRef names an employee.
type EmployeeRef struct {
	ID   int64  `db:"id" json:"id"`
	Name string `db:"name" json:"name"`
}

// Record is one recorded ED sale: a Vmedis sale line copied when it was
// recorded. Its bonus, EffectiveBase x BonusRate, is paid in SalaryMonth.
type Record struct {
	ID              int64       `db:"id" json:"id"`
	Employee        EmployeeRef `db:"employee" json:"employee"`
	RecipientSource string      `db:"recipient_source" json:"recipientSource"`

	InvoiceNumber string      `db:"invoice_number" json:"invoiceNumber"`
	IDInSale      int         `db:"id_in_sale" json:"idInSale"`
	SoldAt        time.Time   `db:"sold_at" json:"soldAt"`
	SalaryMonth   timex.Month `db:"salary_month" json:"salaryMonth"`

	DrugCode  string          `db:"drug_code" json:"drugCode"`
	DrugName  string          `db:"drug_name" json:"drugName"`
	Batch     string          `db:"batch" json:"batch"`
	Amount    decimal.Decimal `db:"amount" json:"amount"`
	Unit      string          `db:"unit" json:"unit"`
	UnitPrice decimal.Decimal `db:"unit_price" json:"unitPrice"`
	Discount  decimal.Decimal `db:"discount" json:"discount"`
	Base      decimal.Decimal `db:"base" json:"base"`
	BonusRate decimal.Decimal `db:"bonus_rate" json:"bonusRate"`

	VmedisSalesman string `db:"vmedis_salesman" json:"vmedisSalesman"`
	VmedisCashier  string `db:"vmedis_cashier" json:"vmedisCashier"`

	// ReturnedAmount and ReturnedBase are how much of the line was returned
	// (quantity, and quantity × price − discount), as last checked at
	// ReturnsCheckedAt (nil: never). Once the salary month has a snapshot
	// they no longer change; ReturnedAfterSnapshot is set when more came
	// back after that, which changes nothing already paid.
	ReturnedAmount        decimal.Decimal `db:"returned_amount" json:"returnedAmount"`
	ReturnedBase          decimal.Decimal `db:"returned_base" json:"returnedBase"`
	ReturnsCheckedAt      *time.Time      `db:"returns_checked_at" json:"returnsCheckedAt"`
	ReturnedAfterSnapshot bool            `db:"returned_after_snapshot" json:"returnedAfterSnapshot"`

	CreatedByEmail          string     `db:"created_by_email" json:"createdByEmail"`
	CreatedByName           string     `db:"created_by_name" json:"createdByName"`
	CreatedAt               time.Time  `db:"created_at" json:"createdAt"`
	RecipientChangedByEmail *string    `db:"recipient_changed_by_email" json:"recipientChangedByEmail"`
	RecipientChangedAt      *time.Time `db:"recipient_changed_at" json:"recipientChangedAt"`

	// SaleMonth is the month SoldAt is in (Asia/Jakarta).
	SaleMonth timex.Month `db:"-" json:"saleMonth"`
	// EffectiveBase is what the bonus is paid on: Base - ReturnedBase, never
	// below 0.
	EffectiveBase decimal.Decimal `db:"-" json:"effectiveBase"`
	// Bonus is EffectiveBase x BonusRate, unrounded.
	Bonus decimal.Decimal `db:"-" json:"bonus"`
	// Locked is set when the employee's salary for SalaryMonth has a
	// snapshot: the record can no longer be deleted or reassigned.
	Locked bool `db:"-" json:"locked"`
}

// effectiveBase is what a record's bonus is paid on: its base less what was
// returned of it, never below 0.
func (r Record) effectiveBase() decimal.Decimal {
	return decimal.Max(r.Base.Sub(r.ReturnedBase), decimal.Zero)
}

// BonusLine is the bonus of records that share a bonus rate.
type BonusLine struct {
	Rate decimal.Decimal
	// Base is the sum of the records' bases after returns.
	Base decimal.Decimal
}

// Bonus is Base x Rate, rounded up to whole rupiah like every salary
// component.
func (l BonusLine) Bonus() decimal.Decimal {
	return l.Base.Mul(l.Rate).RoundUp(0)
}

// BonusLines sums the records per bonus rate, lowest rate first. Records
// usually share one rate; they differ only if the rate changed mid-month.
func BonusLines(records []Record) []BonusLine {
	var lines []BonusLine
	for _, r := range records {
		i := slices.IndexFunc(lines, func(l BonusLine) bool { return l.Rate.Equal(r.BonusRate) })
		if i < 0 {
			lines = append(lines, BonusLine{Rate: r.BonusRate})
			i = len(lines) - 1
		}
		lines[i].Base = lines[i].Base.Add(r.effectiveBase())
	}

	slices.SortFunc(lines, func(a, b BonusLine) int { return a.Rate.Cmp(b.Rate) })
	return lines
}

// TotalBonus is the bonus of the records as paid in salary.
func TotalBonus(records []Record) decimal.Decimal {
	total := decimal.Zero
	for _, l := range BonusLines(records) {
		total = total.Add(l.Bonus())
	}
	return total
}

// EmployeeSummary sums one employee's records of a month.
type EmployeeSummary struct {
	Employee EmployeeRef `json:"employee"`
	Lines    int         `json:"lines"`
	// Base is the sum of the records' bases after returns.
	Base  decimal.Decimal `json:"base"`
	Bonus decimal.Decimal `json:"bonus"`
	// Snapshotted is set when the employee's salary for the month has a
	// snapshot.
	Snapshotted bool `json:"snapshotted"`
}

// Totals sums a month's records.
type Totals struct {
	Base  decimal.Decimal `json:"base"`
	Bonus decimal.Decimal `json:"bonus"`
}

// MonthReport is the records whose salary month is Month, and their sums.
type MonthReport struct {
	Month   timex.Month       `json:"month"`
	Rate    decimal.Decimal   `json:"rate"`
	Records []Record          `json:"records"`
	Summary []EmployeeSummary `json:"summary"`
	Total   Totals            `json:"total"`
	// SnapshottedEmployeeIDs are the employees whose salary for Month has a
	// snapshot, among all of them, not only those with records.
	SnapshottedEmployeeIDs []int64 `json:"snapshottedEmployeeIds"`
	// ReturnsUnchecked is set when the returns couldn't be checked with
	// vmedis-proxy-api just now: the records show the last checked values.
	ReturnsUnchecked bool `json:"returnsUnchecked"`
}

// Candidate is a sale line that can be recorded as an ED sale.
type Candidate struct {
	InvoiceNumber string          `json:"invoiceNumber"`
	IDInSale      int             `json:"idInSale"`
	SoldAt        time.Time       `json:"soldAt"`
	DrugCode      string          `json:"drugCode"`
	DrugName      string          `json:"drugName"`
	Batch         string          `json:"batch"`
	Amount        decimal.Decimal `json:"amount"`
	Unit          string          `json:"unit"`
	UnitPrice     decimal.Decimal `json:"unitPrice"`
	Discount      decimal.Decimal `json:"discount"`
	Base          decimal.Decimal `json:"base"`
	Bonus         decimal.Decimal `json:"bonus"`
	Salesman      string          `json:"salesman"`
	Cashier       string          `json:"cashier"`
	// ReturnedAmount is how much of the line was returned so far; nil when
	// unknown. A FullyReturned line can't be recorded.
	ReturnedAmount *decimal.Decimal `json:"returnedAmount"`
	FullyReturned  bool             `json:"fullyReturned"`

	// Recipient is the employee the bonus goes to, or nil when the salesman
	// (or, without one, the cashier) is linked to no employee.
	Recipient *EmployeeRef `json:"recipient"`
	// RecipientSource is salesman or cashier; empty when Recipient is nil.
	RecipientSource string      `json:"recipientSource"`
	AlreadyRecorded bool        `json:"alreadyRecorded"`
	SaleMonth       timex.Month `json:"saleMonth"`
	// SalaryMonth is the month the bonus would be paid in. Without a
	// recipient it is the sale month; see LockedMonths for a picked one.
	SalaryMonth timex.Month `json:"salaryMonth"`
}

// EmployeeLockedMonths are the months, from the earliest candidate's sale
// month on, whose salary of the employee has a snapshot.
type EmployeeLockedMonths struct {
	EmployeeID int64         `json:"employeeId"`
	Months     []timex.Month `json:"months"`
}

// CandidatesResponse is the result of a candidate search. Total is how many
// lines match, which can be more than Lines holds.
type CandidatesResponse struct {
	Rate         decimal.Decimal        `json:"rate"`
	Total        int                    `json:"total"`
	Lines        []Candidate            `json:"lines"`
	LockedMonths []EmployeeLockedMonths `json:"lockedMonths"`
}

// CreateRequest records sale lines as ED sales.
type CreateRequest struct {
	Lines []CreateLine `json:"lines" validate:"min=1,max=100,dive"`
}

// CreateLine is a sale line to record. EmployeeID is the recipient, and is
// taken only when the sale's salesman or cashier is linked to no employee.
type CreateLine struct {
	InvoiceNumber string `json:"invoiceNumber" validate:"required"`
	IDInSale      int    `json:"idInSale"`
	EmployeeID    *int64 `json:"employeeId"`
}

// ChangeRecipientRequest gives a record another recipient.
type ChangeRecipientRequest struct {
	EmployeeID int64 `json:"employeeId" validate:"required"`
}

// Actor is who makes a change: the logged-in user of the dashboard.
type Actor struct {
	Email string
	Name  string
}

// Error is an error the API answers with its own status and code.
type Error struct {
	Status        int    `json:"-"`
	Code          string `json:"code"`
	Message       string `json:"message"`
	InvoiceNumber string `json:"invoiceNumber,omitempty"`
}

func (e *Error) Error() string {
	return e.Message
}

func badRequest(code, message string) *Error {
	return &Error{Status: http.StatusBadRequest, Code: code, Message: message}
}

var (
	// ErrNotFound is returned for a record that doesn't exist or was deleted.
	ErrNotFound = &Error{Status: http.StatusNotFound, Code: "not_found", Message: "penjualan ED tidak ditemukan"}

	// ErrSnapshotExists is returned when the record's salary month already
	// has a snapshot.
	ErrSnapshotExists = &Error{Status: http.StatusConflict, Code: "snapshot_exists", Message: "gaji bulan ini sudah di-snapshot"}
)
