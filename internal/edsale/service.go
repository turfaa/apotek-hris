package edsale

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/shopspring/decimal"

	"github.com/turfaa/apotek-hris/internal/hris"
	"github.com/turfaa/apotek-hris/pkg/telemetry"
	"github.com/turfaa/apotek-hris/pkg/timex"
	"github.com/turfaa/apotek-hris/pkg/validatorx"
	"github.com/turfaa/apotek-hris/pkg/vmedisproxy"
)

const (
	// candidateDefaultLimit and candidateMaxLimit bound the sale lines one
	// candidate search returns. The maximum is vmedis-proxy-api's.
	candidateDefaultLimit = 50
	candidateMaxLimit     = 200
)

// SaleLines reads Vmedis sale lines through vmedis-proxy-api.
type SaleLines interface {
	SearchSaleLines(ctx context.Context, email string, req vmedisproxy.SearchSaleLinesRequest) ([]vmedisproxy.SaleLine, int, error)
	LookupSaleLines(ctx context.Context, email string, keys []vmedisproxy.SaleLineKey) ([]vmedisproxy.SaleLine, error)
	GetSalesAccounts(ctx context.Context, email string) (vmedisproxy.SalesAccounts, error)
}

// Employees lists HRIS employees.
type Employees interface {
	GetEmployees(ctx context.Context) ([]hris.Employee, error)
}

// Service records ED sales.
type Service struct {
	db        *DB
	rate      decimal.Decimal
	saleLines SaleLines
	employees Employees
	location  *time.Location
}

// NewService returns a Service paying rate of each sale's base as bonus.
func NewService(db *sqlx.DB, rate decimal.Decimal, saleLines SaleLines, employees Employees) *Service {
	location, err := time.LoadLocation("Asia/Jakarta")
	if err != nil {
		location = time.FixedZone("WIB", 7*60*60)
	}

	return &Service{db: NewDB(db), rate: rate, saleLines: saleLines, employees: employees, location: location}
}

// Rate is the bonus rate new records get.
func (s *Service) Rate() decimal.Decimal {
	return s.rate
}

func (s *Service) saleMonth(t time.Time) timex.Month {
	return timex.MonthOf(t.In(s.location))
}

// salaryMonth is the first month from saleMonth on that isn't locked.
func salaryMonth(saleMonth timex.Month, locked map[timex.Month]bool) timex.Month {
	month := saleMonth
	for locked[month] {
		month = month.AddMonths(1)
	}
	return month
}

// base is unit price x amount - discount: tuslah and embalase are left out.
func base(line vmedisproxy.SaleLine) decimal.Decimal {
	return line.UnitPrice.Mul(line.Amount).Sub(line.Discount)
}

// recipients resolves the bonus recipient of sale lines from the employees'
// Vmedis names.
type recipients struct {
	bySalesman map[string]EmployeeRef
	byCashier  map[string]EmployeeRef
	byID       map[int64]EmployeeRef
}

func normalizeName(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

func newRecipients(employees []hris.Employee) recipients {
	r := recipients{
		bySalesman: make(map[string]EmployeeRef),
		byCashier:  make(map[string]EmployeeRef),
		byID:       make(map[int64]EmployeeRef),
	}

	for _, e := range employees {
		ref := EmployeeRef{ID: e.ID, Name: e.Name}
		r.byID[e.ID] = ref
		if e.VmedisSalesmanName != nil && normalizeName(*e.VmedisSalesmanName) != "" {
			r.bySalesman[normalizeName(*e.VmedisSalesmanName)] = ref
		}
		if e.VmedisCashierUsername != nil && normalizeName(*e.VmedisCashierUsername) != "" {
			r.byCashier[normalizeName(*e.VmedisCashierUsername)] = ref
		}
	}

	return r
}

// resolve returns the employee whose salesman name is the sale's salesman,
// or, when the sale has none, whose cashier username is the sale's cashier.
// ok is false when that name is linked to no employee.
func (r recipients) resolve(line vmedisproxy.SaleLine) (ref EmployeeRef, source string, ok bool) {
	if salesman := normalizeName(line.Salesman); salesman != "" {
		ref, ok = r.bySalesman[salesman]
		return ref, SourceSalesman, ok
	}

	ref, ok = r.byCashier[normalizeName(line.Cashier)]
	return ref, SourceCashier, ok
}

func (s *Service) loadRecipients(ctx context.Context) (recipients, error) {
	employees, err := s.employees.GetEmployees(ctx)
	if err != nil {
		return recipients{}, fmt.Errorf("get employees: %w", err)
	}
	return newRecipients(employees), nil
}

// GetMonth returns the records whose salary month is month, of one employee
// when employeeID is set, with the per-employee recap. Their returns are
// checked first with vmedis-proxy-api as email; when that fails, the last
// checked values are used and ReturnsUnchecked is set.
func (s *Service) GetMonth(ctx context.Context, email string, month timex.Month, employeeID *int64) (MonthReport, error) {
	records, checked, err := s.monthRecords(ctx, email, month, employeeID)
	if err != nil {
		return MonthReport{}, err
	}

	locked, err := s.db.LockedMonths(ctx, nil, month)
	if err != nil {
		return MonthReport{}, err
	}

	snapshotted := []int64{}
	for id, months := range locked {
		if months[month] {
			snapshotted = append(snapshotted, id)
		}
	}
	slices.Sort(snapshotted)

	byEmployee := make(map[int64][]Record)
	var order []EmployeeRef
	for i := range records {
		r := &records[i]
		s.decorate(r, locked)
		if byEmployee[r.Employee.ID] == nil {
			order = append(order, r.Employee)
		}
		byEmployee[r.Employee.ID] = append(byEmployee[r.Employee.ID], *r)
	}

	summary := make([]EmployeeSummary, 0, len(order))
	total := Totals{Base: decimal.Zero, Bonus: decimal.Zero}
	for _, employee := range order {
		employeeRecords := byEmployee[employee.ID]
		row := EmployeeSummary{
			Employee:    employee,
			Lines:       len(employeeRecords),
			Base:        decimal.Zero,
			Bonus:       TotalBonus(employeeRecords),
			Snapshotted: locked[employee.ID][month],
		}
		for _, r := range employeeRecords {
			row.Base = row.Base.Add(r.EffectiveBase)
		}

		summary = append(summary, row)
		total.Base = total.Base.Add(row.Base)
		total.Bonus = total.Bonus.Add(row.Bonus)
	}
	slices.SortFunc(summary, func(a, b EmployeeSummary) int { return strings.Compare(a.Employee.Name, b.Employee.Name) })

	return MonthReport{
		Month:                  month,
		Rate:                   s.rate,
		Records:                records,
		Summary:                summary,
		Total:                  total,
		SnapshottedEmployeeIDs: snapshotted,
		ReturnsUnchecked:       !checked,
	}, nil
}

// ErrReturnsUnchecked is returned when a salary snapshot would freeze ED
// sale bonuses whose returns couldn't be checked.
var ErrReturnsUnchecked = &Error{Status: http.StatusBadGateway, Code: "returns_unchecked", Message: "retur penjualan ED belum bisa dicek ke Vmedis, coba lagi nanti"}

// EmployeeMonthRecords returns the employee's live records whose salary
// month is month, for the salary calculation, after checking their returns
// with vmedis-proxy-api as email. checked is false when that failed and the
// last checked values are used; with requireChecked that is ErrReturnsUnchecked
// instead, unless there are no records.
func (s *Service) EmployeeMonthRecords(ctx context.Context, email string, employeeID int64, month timex.Month, requireChecked bool) (_ []Record, checked bool, _ error) {
	records, checked, err := s.monthRecords(ctx, email, month, &employeeID)
	if err != nil {
		return nil, false, err
	}
	if requireChecked && !checked && len(records) > 0 {
		return nil, false, ErrReturnsUnchecked
	}

	for i := range records {
		records[i].EffectiveBase = records[i].effectiveBase()
	}
	return records, checked, nil
}

// monthRecords lists the month's records, checks their returns, and lists
// them again with what was stored. checked is false when the check failed.
func (s *Service) monthRecords(ctx context.Context, email string, month timex.Month, employeeID *int64) ([]Record, bool, error) {
	records, err := s.db.ListByMonth(ctx, month, employeeID)
	if err != nil {
		return nil, false, err
	}
	if len(records) == 0 {
		return records, true, nil
	}

	checked, err := s.checkReturns(ctx, email, records)
	if err != nil {
		return nil, false, err
	}
	if !checked {
		return records, false, nil
	}

	records, err = s.db.ListByMonth(ctx, month, employeeID)
	if err != nil {
		return nil, false, err
	}
	return records, true, nil
}

// returnsLookupBatch is how many lines one lookup asks vmedis-proxy-api
// for, its maximum.
const returnsLookupBatch = 100

// checkReturns looks up the records' sale lines and stores how much of each
// was returned. It returns false, storing nothing, when vmedis-proxy-api
// can't be asked. A line the proxy no longer has, or whose returns it
// doesn't know, is left as it was.
func (s *Service) checkReturns(ctx context.Context, email string, records []Record) (bool, error) {
	checkedAt := time.Now()
	ids := make(map[lineKey]int64, len(records))
	keys := make([]vmedisproxy.SaleLineKey, 0, len(records))
	for _, r := range records {
		key := lineKey{InvoiceNumber: r.InvoiceNumber, IDInSale: r.IDInSale}
		ids[key] = r.ID
		keys = append(keys, vmedisproxy.SaleLineKey(key))
	}

	var updates []returnsUpdate
	for batch := range slices.Chunk(keys, returnsLookupBatch) {
		lines, err := s.saleLines.LookupSaleLines(ctx, email, batch)
		if err != nil {
			telemetry.Printf(ctx, "Checking ED sale returns failed, using the last checked values: %v", err)
			return false, nil
		}

		for _, l := range lines {
			id, ok := ids[lineKey{InvoiceNumber: l.InvoiceNumber, IDInSale: l.IDInSale}]
			if !ok || l.ReturnedAmount == nil || l.ReturnedTotal == nil {
				continue
			}
			updates = append(updates, returnsUpdate{ID: id, ReturnedAmount: *l.ReturnedAmount, ReturnedBase: *l.ReturnedTotal})
		}
	}

	if err := s.db.UpdateReturns(ctx, updates, checkedAt); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Service) decorate(r *Record, locked map[int64]map[timex.Month]bool) {
	r.SaleMonth = s.saleMonth(r.SoldAt)
	r.EffectiveBase = r.effectiveBase()
	r.Bonus = r.EffectiveBase.Mul(r.BonusRate)
	r.Locked = locked[r.Employee.ID][r.SalaryMonth]
}

// fullyReturned tells whether all of the line came back.
func fullyReturned(line vmedisproxy.SaleLine) bool {
	return line.ReturnedAmount != nil && line.Amount.IsPositive() && line.ReturnedAmount.GreaterThanOrEqual(line.Amount)
}

// SearchCandidates returns the sale lines sold from `from` to `until`
// (YYYY-MM-DD) that match query, only the discounted ones when
// discountedOnly, with the recipient their bonus would go to, whether they
// are already recorded and the month they would be paid in. It returns at most
// limit lines after skipping offset, and how many match in all.
func (s *Service) SearchCandidates(ctx context.Context, email, query, from, until string, discountedOnly bool, limit, offset int) (CandidatesResponse, error) {
	lines, total, err := s.saleLines.SearchSaleLines(ctx, email, vmedisproxy.SearchSaleLinesRequest{
		Query:          query,
		From:           from,
		Until:          until,
		DiscountedOnly: discountedOnly,
		Limit:          limit,
		Offset:         offset,
	})
	if err != nil {
		return CandidatesResponse{}, proxyError(err)
	}

	res := CandidatesResponse{Rate: s.rate, Total: total, Lines: []Candidate{}, LockedMonths: []EmployeeLockedMonths{}}
	if len(lines) == 0 {
		return res, nil
	}

	recipients, err := s.loadRecipients(ctx)
	if err != nil {
		return CandidatesResponse{}, err
	}

	keys := make([]lineKey, len(lines))
	earliest := s.saleMonth(lines[0].SoldAt)
	for i, l := range lines {
		keys[i] = lineKey{InvoiceNumber: l.InvoiceNumber, IDInSale: l.IDInSale}
		if m := s.saleMonth(l.SoldAt); m.Before(earliest) {
			earliest = m
		}
	}

	recorded, err := s.db.RecordedLines(ctx, keys)
	if err != nil {
		return CandidatesResponse{}, err
	}

	locked, err := s.db.LockedMonths(ctx, nil, earliest)
	if err != nil {
		return CandidatesResponse{}, err
	}

	for i, l := range lines {
		lineBase := base(l)
		candidate := Candidate{
			InvoiceNumber:   l.InvoiceNumber,
			IDInSale:        l.IDInSale,
			SoldAt:          l.SoldAt,
			DrugCode:        l.DrugCode,
			DrugName:        l.DrugName,
			Batch:           l.Batch,
			Amount:          l.Amount,
			Unit:            l.Unit,
			UnitPrice:       l.UnitPrice,
			Discount:        l.Discount,
			Base:            lineBase,
			Bonus:           lineBase.Mul(s.rate),
			Salesman:        l.Salesman,
			Cashier:         l.Cashier,
			ReturnedAmount:  l.ReturnedAmount,
			FullyReturned:   fullyReturned(l),
			AlreadyRecorded: recorded[keys[i]],
			SaleMonth:       s.saleMonth(l.SoldAt),
		}
		candidate.SalaryMonth = candidate.SaleMonth

		if ref, source, ok := recipients.resolve(l); ok {
			candidate.Recipient = &ref
			candidate.RecipientSource = source
			candidate.SalaryMonth = salaryMonth(candidate.SaleMonth, locked[ref.ID])
		}

		res.Lines = append(res.Lines, candidate)
	}

	for id, months := range locked {
		entry := EmployeeLockedMonths{EmployeeID: id, Months: []timex.Month{}}
		for m := range months {
			entry.Months = append(entry.Months, m)
		}
		slices.SortFunc(entry.Months, func(a, b timex.Month) int { return strings.Compare(a.String(), b.String()) })
		res.LockedMonths = append(res.LockedMonths, entry)
	}
	slices.SortFunc(res.LockedMonths, func(a, b EmployeeLockedMonths) int { return int(a.EmployeeID - b.EmployeeID) })

	return res, nil
}

// Create records the sale lines as ED sales. Every value is copied from the
// sale line as vmedis-proxy-api has it, never from the request.
func (s *Service) Create(ctx context.Context, actor Actor, req CreateRequest) ([]Record, error) {
	if err := validatorx.Validate(req); err != nil {
		return nil, badRequest("invalid_request", fmt.Sprintf("invalid request: %s", err))
	}

	seen := make(map[lineKey]bool)
	keys := make([]vmedisproxy.SaleLineKey, len(req.Lines))
	for i, l := range req.Lines {
		key := lineKey{InvoiceNumber: l.InvoiceNumber, IDInSale: l.IDInSale}
		if seen[key] {
			return nil, badRequest("duplicate_line", fmt.Sprintf("baris %d faktur %s dipilih dua kali", l.IDInSale, l.InvoiceNumber))
		}
		seen[key] = true
		keys[i] = vmedisproxy.SaleLineKey(key)
	}

	found, err := s.saleLines.LookupSaleLines(ctx, actor.Email, keys)
	if err != nil {
		return nil, proxyError(err)
	}

	byKey := make(map[lineKey]vmedisproxy.SaleLine, len(found))
	for _, l := range found {
		byKey[lineKey{InvoiceNumber: l.InvoiceNumber, IDInSale: l.IDInSale}] = l
	}

	recipients, err := s.loadRecipients(ctx)
	if err != nil {
		return nil, err
	}

	recorded, err := s.db.RecordedLines(ctx, slices.Collect(maps.Keys(seen)))
	if err != nil {
		return nil, err
	}

	records := make([]newRecord, len(req.Lines))
	employeeIDs := []int64{}
	earliest := timex.Month{}
	for i, l := range req.Lines {
		key := lineKey{InvoiceNumber: l.InvoiceNumber, IDInSale: l.IDInSale}
		line, ok := byKey[key]
		if !ok {
			return nil, &Error{Status: http.StatusBadRequest, Code: "line_not_found", Message: fmt.Sprintf("baris %d faktur %s tidak ditemukan", l.IDInSale, l.InvoiceNumber), InvoiceNumber: l.InvoiceNumber}
		}
		if recorded[key] {
			return nil, alreadyRecorded(l.InvoiceNumber)
		}
		if fullyReturned(line) {
			return nil, &Error{Status: http.StatusBadRequest, Code: "fully_returned", Message: fmt.Sprintf("baris %d faktur %s sudah diretur semua", l.IDInSale, l.InvoiceNumber), InvoiceNumber: l.InvoiceNumber}
		}

		ref, source, resolved := recipients.resolve(line)
		switch {
		case resolved && l.EmployeeID != nil && *l.EmployeeID != ref.ID:
			return nil, &Error{Status: http.StatusBadRequest, Code: "recipient_resolved", Message: fmt.Sprintf("penerima bonus faktur %s sudah ditentukan dari Vmedis", l.InvoiceNumber), InvoiceNumber: l.InvoiceNumber}
		case !resolved && l.EmployeeID == nil:
			return nil, &Error{Status: http.StatusBadRequest, Code: "recipient_required", Message: fmt.Sprintf("pilih penerima bonus faktur %s", l.InvoiceNumber), InvoiceNumber: l.InvoiceNumber}
		case !resolved:
			ref, ok = recipients.byID[*l.EmployeeID]
			if !ok {
				return nil, &Error{Status: http.StatusBadRequest, Code: "employee_not_found", Message: fmt.Sprintf("karyawan %d tidak ditemukan", *l.EmployeeID), InvoiceNumber: l.InvoiceNumber}
			}
			source = SourceManual
		}

		saleMonth := s.saleMonth(line.SoldAt)
		if earliest == (timex.Month{}) || saleMonth.Before(earliest) {
			earliest = saleMonth
		}
		if !slices.Contains(employeeIDs, ref.ID) {
			employeeIDs = append(employeeIDs, ref.ID)
		}

		records[i] = newRecord{
			EmployeeID:      ref.ID,
			RecipientSource: source,
			Line: Record{
				InvoiceNumber:  line.InvoiceNumber,
				IDInSale:       line.IDInSale,
				SoldAt:         line.SoldAt,
				SaleMonth:      saleMonth,
				DrugCode:       line.DrugCode,
				DrugName:       line.DrugName,
				Batch:          line.Batch,
				Amount:         line.Amount,
				Unit:           line.Unit,
				UnitPrice:      line.UnitPrice,
				Discount:       line.Discount,
				Base:           base(line),
				BonusRate:      s.rate,
				VmedisSalesman: line.Salesman,
				VmedisCashier:  line.Cashier,
			},
		}
		if line.ReturnedAmount != nil && line.ReturnedTotal != nil {
			checkedAt := time.Now()
			records[i].Line.ReturnedAmount = *line.ReturnedAmount
			records[i].Line.ReturnedBase = *line.ReturnedTotal
			records[i].Line.ReturnsCheckedAt = &checkedAt
		}
	}

	locked, err := s.db.LockedMonths(ctx, employeeIDs, earliest)
	if err != nil {
		return nil, err
	}
	for i := range records {
		records[i].Line.SalaryMonth = salaryMonth(records[i].Line.SaleMonth, locked[records[i].EmployeeID])
	}

	ids, err := s.db.Insert(ctx, records, actor)
	if err != nil {
		return nil, err
	}

	created := make([]Record, len(ids))
	for i, id := range ids {
		record, err := s.db.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		s.decorate(&record, locked)
		created[i] = record
	}

	return created, nil
}

// Delete soft-deletes the record, unless its salary month has a snapshot.
func (s *Service) Delete(ctx context.Context, actor Actor, id int64) error {
	return s.db.WithLockedRecord(ctx, id, func(tx *sqlx.Tx, _ Record) error {
		return softDelete(ctx, tx, id, actor.Email)
	})
}

// ChangeRecipient gives the record another employee, unless its salary month
// has a snapshot. The salary month is worked out again for the new employee.
func (s *Service) ChangeRecipient(ctx context.Context, actor Actor, id int64, req ChangeRecipientRequest) (Record, error) {
	if err := validatorx.Validate(req); err != nil {
		return Record{}, badRequest("invalid_request", fmt.Sprintf("invalid request: %s", err))
	}

	recipients, err := s.loadRecipients(ctx)
	if err != nil {
		return Record{}, err
	}
	if _, ok := recipients.byID[req.EmployeeID]; !ok {
		return Record{}, badRequest("employee_not_found", fmt.Sprintf("karyawan %d tidak ditemukan", req.EmployeeID))
	}

	var locked map[int64]map[timex.Month]bool
	err = s.db.WithLockedRecord(ctx, id, func(tx *sqlx.Tx, record Record) error {
		saleMonth := s.saleMonth(record.SoldAt)

		var err error
		locked, err = lockedMonths(ctx, tx, []int64{req.EmployeeID}, saleMonth)
		if err != nil {
			return err
		}

		return changeRecipient(ctx, tx, id, req.EmployeeID, salaryMonth(saleMonth, locked[req.EmployeeID]), actor.Email)
	})
	if err != nil {
		return Record{}, err
	}

	record, err := s.db.Get(ctx, id)
	if err != nil {
		return Record{}, err
	}
	s.decorate(&record, locked)

	return record, nil
}

// GetSalesAccounts returns the salesman names and cashier usernames seen in
// recent sales, to link employees to.
func (s *Service) GetSalesAccounts(ctx context.Context, email string) (vmedisproxy.SalesAccounts, error) {
	accounts, err := s.saleLines.GetSalesAccounts(ctx, email)
	if err != nil {
		return vmedisproxy.SalesAccounts{}, proxyError(err)
	}
	return accounts, nil
}

// proxyError turns a vmedis-proxy-api failure into an Error: the proxy's
// 400 and 403 pass through, anything else is a bad gateway.
func proxyError(err error) error {
	var proxyErr *vmedisproxy.Error
	if errors.As(err, &proxyErr) && (proxyErr.Status == http.StatusBadRequest || proxyErr.Status == http.StatusForbidden || proxyErr.Status == http.StatusUnauthorized) {
		return &Error{Status: proxyErr.Status, Code: "proxy_refused", Message: proxyErr.Message}
	}

	return &Error{Status: http.StatusBadGateway, Code: "proxy_failed", Message: fmt.Sprintf("gagal mengambil data penjualan Vmedis: %s", err)}
}
