package salary

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/shopspring/decimal"
	"github.com/turfaa/apotek-hris/pkg/timex"
	bifast "github.com/turfaa/ocbc-bifast-generator"
)

// Reasons an employee cannot be paid by the transfer file.
const (
	BIFASTReasonMissingBankAccount = "missing_bank_account"
	BIFASTReasonNonPositiveTotal   = "non_positive_total"
	BIFASTReasonBankNotParticipant = "bank_not_participant"
	// BIFASTReasonNoSnapshot is only returned by the download, for an
	// employee asked for that has no snapshot in the month.
	BIFASTReasonNoSnapshot = "no_snapshot"
	// BIFASTReasonDuplicateSnapshots is only returned by the download, for an
	// employee with more than one snapshot in the month.
	BIFASTReasonDuplicateSnapshots = "duplicate_snapshots"
)

// BIFASTPreview is what the transfer file of a month would hold.
type BIFASTPreview struct {
	Month timex.Month `json:"month"`
	// ValueDate is today in Jakarta: the date the transfers are made.
	ValueDate      string `json:"valueDate"`
	DebitAccountNo string `json:"debitAccountNo"`
	// Duplicates are the employees with more than one snapshot in the month.
	// No file can be made while there are any; they have no row.
	Duplicates []BIFASTDuplicate `json:"duplicates"`
	Rows       []BIFASTRow       `json:"rows"`
}

// BIFASTDuplicate is an employee with more than one snapshot in a month.
type BIFASTDuplicate struct {
	EmployeeID   int64  `json:"employeeID"`
	EmployeeName string `json:"employeeName"`
	Count        int    `json:"count"`
}

// BIFASTRow is an employee's transfer. When Eligible is false, Reason says
// why, and the employee cannot be put in the file.
type BIFASTRow struct {
	EmployeeID    int64           `json:"employeeID"`
	SnapshotID    int64           `json:"snapshotID"`
	EmployeeName  string          `json:"employeeName"`
	Amount        decimal.Decimal `json:"amount"`
	BankBIC       string          `json:"bankBIC"`
	BankName      string          `json:"bankName"`
	AccountNumber string          `json:"accountNumber"`
	AccountName   string          `json:"accountName"`
	// Email is the address OCBC notifies of the transfer, empty when the
	// employee has none.
	Email    string  `json:"email"`
	Eligible bool    `json:"eligible"`
	Reason   *string `json:"reason"`
}

// RenderBIFASTRequest asks for the transfer file of some employees' salaries
// of a month.
type RenderBIFASTRequest struct {
	Month       timex.Month `json:"month"`
	EmployeeIDs []int64     `json:"employeeIDs"`
}

// BIFASTFile is a transfer file, with what it pays for the log.
type BIFASTFile struct {
	Filename string
	Content  []byte
	Count    int
	Total    decimal.Decimal
}

// ErrBIFASTDuplicates is returned when an employee asked for has more than
// one snapshot in the month.
var ErrBIFASTDuplicates = errors.New("ada karyawan dengan lebih dari satu snapshot gaji di bulan ini")

// BIFASTSelectionError is a download asking for employees that cannot be
// paid.
type BIFASTSelectionError struct {
	Problems []BIFASTProblem `json:"employees"`
}

// BIFASTProblem is an employee that cannot be paid, and why.
type BIFASTProblem struct {
	EmployeeID int64  `json:"employeeID"`
	Reason     string `json:"reason"`
}

func (e *BIFASTSelectionError) Error() string {
	parts := make([]string, len(e.Problems))
	for i, p := range e.Problems {
		parts[i] = fmt.Sprintf("karyawan #%d: %s", p.EmployeeID, p.Reason)
	}

	return "karyawan tidak dapat ditransfer: " + strings.Join(parts, ", ")
}

// bifastMonth is a month's snapshots with everything the file needs.
type bifastMonth struct {
	duplicates []BIFASTDuplicate
	rows       []BIFASTRow
	// counts is the number of snapshots of each employee.
	counts map[int64]int
}

// loadBIFASTMonth gathers a month's snapshots, of one employee when
// employeeID is set, with their employees' names, bank accounts and
// e-mail addresses.
func (s *Service) loadBIFASTMonth(ctx context.Context, month timex.Month, employeeID *int64) (bifastMonth, error) {
	snapshots, err := s.db.GetSnapshots(ctx, GetSnapshotsRequest{EmployeeID: employeeID, Month: &month})
	if err != nil {
		return bifastMonth{}, fmt.Errorf("get snapshots: %w", err)
	}
	if len(snapshots) == 0 {
		return bifastMonth{}, ErrNoSnapshots
	}

	names, err := s.employeeNames(ctx, snapshots)
	if err != nil {
		return bifastMonth{}, err
	}

	byEmployee := make(map[int64][]Snapshot)
	for _, snapshot := range snapshots {
		byEmployee[snapshot.EmployeeID] = append(byEmployee[snapshot.EmployeeID], snapshot)
	}

	ids := make([]int64, 0, len(byEmployee))
	for id := range byEmployee {
		ids = append(ids, id)
	}

	accounts, err := s.db.GetBankAccounts(ctx, ids)
	if err != nil {
		return bifastMonth{}, fmt.Errorf("get bank accounts: %w", err)
	}
	accountOf := make(map[int64]BankAccount, len(accounts))
	for _, account := range accounts {
		accountOf[account.EmployeeID] = account
	}

	emails, err := s.db.GetEmployeeEmails(ctx, ids)
	if err != nil {
		return bifastMonth{}, fmt.Errorf("get employee emails: %w", err)
	}
	emailOf := make(map[int64]string, len(emails))
	for _, email := range emails {
		emailOf[email.EmployeeID] = email.Email
	}

	m := bifastMonth{
		duplicates: []BIFASTDuplicate{},
		rows:       []BIFASTRow{},
		counts:     make(map[int64]int, len(byEmployee)),
	}

	for id, group := range byEmployee {
		m.counts[id] = len(group)
		if len(group) > 1 {
			m.duplicates = append(m.duplicates, BIFASTDuplicate{EmployeeID: id, EmployeeName: names[id], Count: len(group)})
			continue
		}

		snapshot := group[0]
		row := BIFASTRow{
			EmployeeID:   id,
			SnapshotID:   snapshot.ID,
			EmployeeName: names[id],
			Amount:       snapshot.Salary.Total(),
			Email:        emailOf[id],
		}

		account, hasAccount := accountOf[id]
		if hasAccount {
			row.BankBIC = account.BankBIC
			row.BankName, _ = bifast.BankName(account.BankBIC)
			row.AccountNumber = account.AccountNumber
			row.AccountName = account.AccountName
		}

		var reason string
		switch {
		case !hasAccount:
			reason = BIFASTReasonMissingBankAccount
		case row.BankName == "":
			reason = BIFASTReasonBankNotParticipant
		case !row.Amount.IsPositive():
			reason = BIFASTReasonNonPositiveTotal
		}
		if reason != "" {
			row.Reason = &reason
		} else {
			row.Eligible = true
		}

		m.rows = append(m.rows, row)
	}

	byName := func(aName, bName string, aID, bID int64) int {
		return cmp.Or(cmp.Compare(strings.ToLower(aName), strings.ToLower(bName)), cmp.Compare(aID, bID))
	}
	slices.SortFunc(m.rows, func(a, b BIFASTRow) int { return byName(a.EmployeeName, b.EmployeeName, a.EmployeeID, b.EmployeeID) })
	slices.SortFunc(m.duplicates, func(a, b BIFASTDuplicate) int {
		return byName(a.EmployeeName, b.EmployeeName, a.EmployeeID, b.EmployeeID)
	})

	return m, nil
}

// PreviewBIFAST returns what the transfer file of a month would hold, for one
// employee when employeeID is set. It returns bifast.ErrNotConfigured when
// the OCBC settings are not set, and ErrNoSnapshots when there are no
// snapshots.
func (s *Service) PreviewBIFAST(ctx context.Context, month timex.Month, employeeID *int64, now time.Time) (BIFASTPreview, error) {
	if !s.bankTransfer.Configured() {
		return BIFASTPreview{}, bifast.ErrNotConfigured
	}

	m, err := s.loadBIFASTMonth(ctx, month, employeeID)
	if err != nil {
		return BIFASTPreview{}, err
	}

	return BIFASTPreview{
		Month:          month,
		ValueDate:      now.In(bifast.Jakarta).Format(time.DateOnly),
		DebitAccountNo: s.bankTransfer.DebitAccountNo,
		Duplicates:     m.duplicates,
		Rows:           m.rows,
	}, nil
}

// RenderBIFAST returns the transfer file paying the employees' salaries of a
// month, dated now. It checks the selection again, whatever the preview said:
// ErrBIFASTDuplicates when one of them has more than one snapshot, and a
// *BIFASTSelectionError when one cannot be paid.
func (s *Service) RenderBIFAST(ctx context.Context, req RenderBIFASTRequest, now time.Time) (BIFASTFile, error) {
	if !s.bankTransfer.Configured() {
		return BIFASTFile{}, bifast.ErrNotConfigured
	}

	m, err := s.loadBIFASTMonth(ctx, req.Month, nil)
	if err != nil {
		return BIFASTFile{}, err
	}

	wanted := make(map[int64]bool, len(req.EmployeeIDs))
	for _, id := range req.EmployeeIDs {
		wanted[id] = true
	}

	var problems []BIFASTProblem
	var duplicates bool
	for _, id := range slices.Sorted(maps.Keys(wanted)) {
		switch m.counts[id] {
		case 0:
			problems = append(problems, BIFASTProblem{EmployeeID: id, Reason: BIFASTReasonNoSnapshot})
		case 1:
		default:
			duplicates = true
		}
	}
	if duplicates {
		return BIFASTFile{}, ErrBIFASTDuplicates
	}

	transfers := make([]bifast.Transfer, 0, len(wanted))
	total := decimal.Zero
	// Rows are ordered by name, so the file is too.
	for _, row := range m.rows {
		if !wanted[row.EmployeeID] {
			continue
		}
		if !row.Eligible {
			problems = append(problems, BIFASTProblem{EmployeeID: row.EmployeeID, Reason: *row.Reason})
			continue
		}

		transfers = append(transfers, bifast.Transfer{
			CustomerRef:   bifastCustomerRef(req.Month.Year, req.Month.Month, row.EmployeeID),
			BankBIC:       row.BankBIC,
			AccountNumber: row.AccountNumber,
			AccountName:   row.AccountName,
			Amount:        row.Amount,
			Remarks:       bifastRemarks(req.Month.Year, req.Month.Month),
			NotifyEmail:   row.Email,
		})
		total = total.Add(row.Amount)
	}
	if len(problems) > 0 {
		slices.SortFunc(problems, func(a, b BIFASTProblem) int { return cmp.Compare(a.EmployeeID, b.EmployeeID) })
		return BIFASTFile{}, &BIFASTSelectionError{Problems: problems}
	}

	content, err := bifast.File(s.bankTransfer, now, transfers)
	if err != nil {
		return BIFASTFile{}, fmt.Errorf("make transfer file: %w", err)
	}

	return BIFASTFile{
		Filename: bifastFilename(req.Month.Year, req.Month.Month, now),
		Content:  content,
		Count:    len(transfers),
		Total:    total,
	}, nil
}

// LogBIFASTDownload records who downloaded a transfer file, without any
// account details.
func LogBIFASTDownload(ctx context.Context, email string, month timex.Month, file BIFASTFile) {
	slog.InfoContext(ctx, "salary: BI-FAST transfer file downloaded",
		"email", email,
		"month", month.String(),
		"count", file.Count,
		"total", file.Total.String(),
	)
}
