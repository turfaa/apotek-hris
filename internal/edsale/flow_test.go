package edsale_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/postgres"
	_ "github.com/golang-migrate/migrate/v4/source/file"
	"github.com/jmoiron/sqlx"
	"github.com/shopspring/decimal"

	"github.com/turfaa/apotek-hris/docs"
	"github.com/turfaa/apotek-hris/internal/apicontract"
	"github.com/turfaa/apotek-hris/internal/attendance"
	"github.com/turfaa/apotek-hris/internal/edsale"
	"github.com/turfaa/apotek-hris/internal/hris"
	"github.com/turfaa/apotek-hris/internal/salary"
	"github.com/turfaa/apotek-hris/internal/salary/payslip"
	"github.com/turfaa/apotek-hris/pkg/database"
	"github.com/turfaa/apotek-hris/pkg/timex"
	"github.com/turfaa/apotek-hris/pkg/vmedisproxy"
	bifast "github.com/turfaa/ocbc-bifast-generator"
)

var (
	testDBOnce sync.Once
	testDB     *sqlx.DB
	testDBErr  error
)

// openTestDB connects to the migrated postgres database of
// HRIS_TEST_POSTGRES_URL, skipping the test when it isn't set.
func openTestDB(t *testing.T) *sqlx.DB {
	t.Helper()

	dbURL := os.Getenv("HRIS_TEST_POSTGRES_URL")
	if dbURL == "" {
		t.Skip("HRIS_TEST_POSTGRES_URL is not set")
	}

	testDBOnce.Do(func() {
		m, err := migrate.New("file://../../migrations", dbURL)
		if err != nil {
			testDBErr = fmt.Errorf("migrate.New: %w", err)
			return
		}
		if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
			testDBErr = fmt.Errorf("migrate up: %w", err)
			return
		}

		rest := strings.TrimPrefix(dbURL, "postgres://")
		userinfo, rest, _ := strings.Cut(rest, "@")
		user, password, _ := strings.Cut(userinfo, ":")
		hostport, rest, _ := strings.Cut(rest, "/")
		host, portStr, _ := strings.Cut(hostport, ":")
		dbName, query, _ := strings.Cut(rest, "?")
		port, _ := strconv.Atoi(portStr)
		testDB, testDBErr = database.NewPostgresConnection(context.Background(), database.Config{
			Host: host, Port: port, User: user, Password: password, DBName: dbName, SSLMode: strings.TrimPrefix(query, "sslmode="),
		})
	})
	if testDBErr != nil {
		t.Fatalf("open test database: %v", testDBErr)
	}
	return testDB
}

// fakeProxy serves sale lines like vmedis-proxy-api. With down set, the
// lookup fails.
type fakeProxy struct {
	lines []vmedisproxy.SaleLine
	down  bool
}

func (p *fakeProxy) SearchSaleLines(_ context.Context, _ string, req vmedisproxy.SearchSaleLinesRequest) ([]vmedisproxy.SaleLine, int, error) {
	var found []vmedisproxy.SaleLine
	for _, l := range p.lines {
		if req.DiscountedOnly && !l.Discount.IsPositive() {
			continue
		}
		if q := strings.ToLower(req.Query); q != "" && !strings.Contains(strings.ToLower(l.InvoiceNumber), q) && !strings.Contains(strings.ToLower(l.DrugName), q) {
			continue
		}
		found = append(found, l)
	}
	start := min(req.Offset, len(found))
	return found[start:min(start+req.Limit, len(found))], len(found), nil
}

func (p *fakeProxy) LookupSaleLines(_ context.Context, _ string, keys []vmedisproxy.SaleLineKey) ([]vmedisproxy.SaleLine, error) {
	if p.down {
		return nil, errors.New("proxy is down")
	}
	var found []vmedisproxy.SaleLine
	for _, k := range keys {
		for _, l := range p.lines {
			if l.InvoiceNumber == k.InvoiceNumber && l.IDInSale == k.IDInSale {
				found = append(found, l)
			}
		}
	}
	return found, nil
}

func (p *fakeProxy) GetSalesAccounts(context.Context, string) (vmedisproxy.SalesAccounts, error) {
	return vmedisproxy.SalesAccounts{Salesmen: []string{"Sales Satu"}, Cashiers: []string{"kasir2"}}, nil
}

type flowEnv struct {
	t        *testing.T
	db       *sqlx.DB
	proxy    *fakeProxy
	router   http.Handler
	hris     *hris.Service
	salary   *salary.Service
	suffix   string
	salesman string
	cashier  string
	// a is linked as salesman, b as cashier, c is not linked.
	a, b, c hris.Employee
}

func newFlowEnv(t *testing.T) *flowEnv {
	t.Helper()

	db := openTestDB(t)
	suffix := strconv.FormatUint(rand.Uint64(), 36)
	env := &flowEnv{t: t, db: db, hris: hris.NewService(db), suffix: suffix, salesman: "Sales Satu " + suffix, cashier: "kasir2-" + suffix}

	ctx := context.Background()
	create := func(name string, salesman, cashier *string) hris.Employee {
		e, err := env.hris.CreateEmployee(ctx, hris.CreateEmployeeRequest{Name: name + " " + suffix, ShiftFee: decimal.NewFromInt(1)})
		if err != nil {
			t.Fatalf("create employee: %v", err)
		}
		e, err = env.hris.UpdateEmployee(ctx, e.ID, hris.UpdateEmployeeRequest{Name: e.Name, ShiftFee: e.ShiftFee, VmedisSalesmanName: salesman, VmedisCashierUsername: cashier})
		if err != nil {
			t.Fatalf("link employee: %v", err)
		}
		return e
	}
	env.a = create("Karyawan A", &env.salesman, nil)
	env.b = create("Karyawan B", nil, &env.cashier)
	env.c = create("Karyawan C", nil, nil)

	proxy := &fakeProxy{lines: []vmedisproxy.SaleLine{
		env.line("PJ-A", 1, "2026-12-03T10:00:00+07:00", " "+strings.ToUpper(env.salesman), "kasir9", "12500", "3", "7500"),
		env.line("PJ-B", 1, "2026-12-31T23:30:00+07:00", "", env.cashier, "10000", "2", "4000"),
		env.line("PJ-X", 2, "2026-12-05T08:00:00+07:00", "Sales Lain "+suffix, "kasir9", "50000", "1", "25000"),
		env.line("PJ-N", 1, "2026-12-05T08:00:00+07:00", env.salesman, "kasir9", "5000", "1", "0"),
	}}

	env.proxy = proxy
	service := edsale.NewService(db, decimal.RequireFromString("0.1"), proxy, env.hris)
	env.salary = salary.NewService(db, env.hris, attendance.NewService(db), payslip.Letterhead{}, salary.JournalConfig{}, nil, bifast.Config{}, service, salary.EmployeeDebtConfig{})

	router := chi.NewRouter()
	edsale.NewHandler(service).RegisterRoutes(router)
	spec, err := apicontract.LoadSpec(docs.OpenAPISpec)
	if err != nil {
		t.Fatal(err)
	}
	env.router = apicontract.NewChecker(t, spec, "/api/v1").Wrap(router)

	return env
}

func (e *flowEnv) line(invoice string, id int, soldAt, salesman, cashier, unitPrice, amount, discount string) vmedisproxy.SaleLine {
	at, err := time.Parse(time.RFC3339, soldAt)
	if err != nil {
		e.t.Fatal(err)
	}
	return vmedisproxy.SaleLine{
		InvoiceNumber: invoice + "-" + e.suffix,
		IDInSale:      id,
		SoldAt:        at,
		Salesman:      salesman,
		Cashier:       cashier,
		DrugCode:      "OBT" + strconv.Itoa(id),
		DrugName:      "Obat " + invoice,
		Batch:         "B1 (ED : 2027-01-31)",
		Amount:        decimal.RequireFromString(amount),
		Unit:          "Strip",
		UnitPrice:     decimal.RequireFromString(unitPrice),
		Discount:      decimal.RequireFromString(discount),
		Tuslah:        decimal.NewFromInt(1000),
		Embalase:      decimal.NewFromInt(500),
	}
}

func (e *flowEnv) invoice(name string) string {
	return name + "-" + e.suffix
}

func (e *flowEnv) do(method, path, body string) (int, string) {
	e.t.Helper()

	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("X-Email", "staff@example.com")
	req.Header.Set("X-Name", "Staf%20Contoh")
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func (e *flowEnv) snapshot(employeeID int64, month string) {
	e.t.Helper()
	if _, err := e.db.Exec(`INSERT INTO salary_snapshots (employee_id, month, salary) VALUES ($1, $2, '{"components":[],"extraInfos":[]}')`, employeeID, month); err != nil {
		e.t.Fatalf("insert snapshot: %v", err)
	}
}

func decode[T any](t *testing.T, body string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return v
}

func TestEDSalesFlow(t *testing.T) {
	env := newFlowEnv(t)

	// Candidates: discounted lines only, with their recipients.
	code, body := env.do(http.MethodGet, "/ed-sales/candidates?from=2026-12-01&until=2026-12-31&q="+env.suffix, "")
	if code != http.StatusOK {
		t.Fatalf("candidates: %d %s", code, body)
	}
	candidates := decode[edsale.CandidatesResponse](t, body)
	if len(candidates.Lines) != 3 {
		t.Fatalf("candidates: want the 3 discounted lines, got %s", body)
	}
	byInvoice := map[string]edsale.Candidate{}
	for _, c := range candidates.Lines {
		byInvoice[c.InvoiceNumber] = c
	}
	if c := byInvoice[env.invoice("PJ-A")]; c.Recipient == nil || c.Recipient.ID != env.a.ID || c.RecipientSource != edsale.SourceSalesman ||
		!c.Base.Equal(decimal.NewFromInt(30000)) || !c.Bonus.Equal(decimal.NewFromInt(3000)) || c.SalaryMonth.String() != "2026-12" {
		t.Errorf("PJ-A candidate: %+v", c)
	}
	if c := byInvoice[env.invoice("PJ-B")]; c.Recipient == nil || c.Recipient.ID != env.b.ID || c.RecipientSource != edsale.SourceCashier {
		t.Errorf("PJ-B candidate: %+v", c)
	}
	if c := byInvoice[env.invoice("PJ-X")]; c.Recipient != nil || c.RecipientSource != "" {
		t.Errorf("PJ-X candidate must have no recipient: %+v", c)
	}

	// An unlinked salesman needs a picked recipient; a resolved one can't be overridden.
	if code, body := env.do(http.MethodPost, "/ed-sales", fmt.Sprintf(`{"lines":[{"invoiceNumber":%q,"idInSale":2}]}`, env.invoice("PJ-X"))); code != http.StatusBadRequest || !strings.Contains(body, "recipient_required") {
		t.Errorf("unlinked without recipient: %d %s", code, body)
	}
	if code, body := env.do(http.MethodPost, "/ed-sales", fmt.Sprintf(`{"lines":[{"invoiceNumber":%q,"idInSale":1,"employeeId":%d}]}`, env.invoice("PJ-A"), env.c.ID)); code != http.StatusBadRequest || !strings.Contains(body, "recipient_resolved") {
		t.Errorf("overriding a resolved recipient: %d %s", code, body)
	}
	if code, body := env.do(http.MethodPost, "/ed-sales", fmt.Sprintf(`{"lines":[{"invoiceNumber":%q,"idInSale":7}]}`, env.invoice("PJ-A"))); code != http.StatusBadRequest || !strings.Contains(body, "line_not_found") {
		t.Errorf("missing line: %d %s", code, body)
	}

	// B's December salary is snapshotted, so B's sale rolls into January.
	env.snapshot(env.b.ID, "2026-12")

	code, body = env.do(http.MethodPost, "/ed-sales", fmt.Sprintf(`{"lines":[
		{"invoiceNumber":%q,"idInSale":1},
		{"invoiceNumber":%q,"idInSale":1},
		{"invoiceNumber":%q,"idInSale":2,"employeeId":%d}]}`, env.invoice("PJ-A"), env.invoice("PJ-B"), env.invoice("PJ-X"), env.c.ID))
	if code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}
	created := decode[struct {
		Records []edsale.Record `json:"records"`
	}](t, body).Records
	if len(created) != 3 {
		t.Fatalf("create: want 3 records, got %s", body)
	}
	recA, recB, recX := created[0], created[1], created[2]
	if recA.Employee.ID != env.a.ID || recA.SalaryMonth.String() != "2026-12" || !recA.Base.Equal(decimal.NewFromInt(30000)) ||
		!recA.BonusRate.Equal(decimal.RequireFromString("0.1")) || recA.CreatedByName != "Staf Contoh" || recA.CreatedByEmail != "staff@example.com" {
		t.Errorf("record A: %+v", recA)
	}
	if recB.Employee.ID != env.b.ID || recB.RecipientSource != edsale.SourceCashier || recB.SalaryMonth.String() != "2027-01" || recB.SaleMonth.String() != "2026-12" {
		t.Errorf("record B must roll into 2027-01: %+v", recB)
	}
	if recX.Employee.ID != env.c.ID || recX.RecipientSource != edsale.SourceManual {
		t.Errorf("record X: %+v", recX)
	}

	// A sale line is recorded once.
	code, body = env.do(http.MethodPost, "/ed-sales", fmt.Sprintf(`{"lines":[{"invoiceNumber":%q,"idInSale":1}]}`, env.invoice("PJ-A")))
	if code != http.StatusConflict || !strings.Contains(body, "already_recorded") {
		t.Errorf("duplicate: %d %s", code, body)
	}
	code, body = env.do(http.MethodGet, "/ed-sales/candidates?from=2026-12-01&until=2026-12-31&q="+env.suffix, "")
	for _, c := range decode[edsale.CandidatesResponse](t, body).Lines {
		if !c.AlreadyRecorded {
			t.Errorf("candidate %s should be marked recorded", c.InvoiceNumber)
		}
	}

	// The month report and the salary line.
	code, body = env.do(http.MethodGet, fmt.Sprintf("/ed-sales?month=2026-12&employeeID=%d", env.a.ID), "")
	report := decode[edsale.MonthReport](t, body)
	if code != http.StatusOK || len(report.Records) != 1 || len(report.Summary) != 1 || !report.Total.Bonus.Equal(decimal.NewFromInt(3000)) {
		t.Errorf("month report: %d %s", code, body)
	}

	salaryA, err := env.salary.GetSalary(context.Background(), "staff@example.com", env.a.ID, timex.NewMonth(2026, 12))
	if err != nil {
		t.Fatalf("salary: %v", err)
	}
	if c := findComponent(salaryA, "Bonus penjualan ED"); c == nil || !c.Amount.Equal(decimal.NewFromInt(30000)) || !c.Multiplier.Equal(decimal.RequireFromString("0.1")) || !c.Total().Equal(decimal.NewFromInt(3000)) {
		t.Errorf("salary A component: %+v", c)
	}
	salaryB, _ := env.salary.GetSalary(context.Background(), "staff@example.com", env.b.ID, timex.NewMonth(2026, 12))
	if c := findComponent(salaryB, "Bonus penjualan ED"); c != nil {
		t.Errorf("B's December salary must not have the rolled sale: %+v", c)
	}
	salaryB, _ = env.salary.GetSalary(context.Background(), "staff@example.com", env.b.ID, timex.NewMonth(2027, 1))
	if c := findComponent(salaryB, "Bonus penjualan ED"); c == nil || !c.Total().Equal(decimal.NewFromInt(1600)) {
		t.Errorf("B's January salary component: %+v", c)
	}

	// Change recipient: X goes to A; A's December is snapshotted now, so X moves to January.
	env.snapshot(env.a.ID, "2026-12")
	code, body = env.do(http.MethodPut, fmt.Sprintf("/ed-sales/%d/recipient", recX.ID), fmt.Sprintf(`{"employeeId":%d}`, env.a.ID))
	changed := decode[edsale.Record](t, body)
	if code != http.StatusOK || changed.Employee.ID != env.a.ID || changed.SalaryMonth.String() != "2027-01" || changed.RecipientChangedByEmail == nil {
		t.Errorf("change recipient: %d %s", code, body)
	}

	// Snapshotted months are locked.
	if code, body := env.do(http.MethodDelete, fmt.Sprintf("/ed-sales/%d", recA.ID), ""); code != http.StatusConflict || !strings.Contains(body, "snapshot_exists") {
		t.Errorf("delete in a snapshotted month: %d %s", code, body)
	}
	if code, body := env.do(http.MethodPut, fmt.Sprintf("/ed-sales/%d/recipient", recA.ID), fmt.Sprintf(`{"employeeId":%d}`, env.c.ID)); code != http.StatusConflict {
		t.Errorf("change recipient in a snapshotted month: %d %s", code, body)
	}

	// Delete, then the line can be recorded again.
	if code, body := env.do(http.MethodDelete, fmt.Sprintf("/ed-sales/%d", recB.ID), ""); code != http.StatusOK {
		t.Fatalf("delete: %d %s", code, body)
	}
	if code, body := env.do(http.MethodDelete, fmt.Sprintf("/ed-sales/%d", recB.ID), ""); code != http.StatusNotFound {
		t.Errorf("delete twice: %d %s", code, body)
	}
	var deletedBy string
	if err := env.db.Get(&deletedBy, `SELECT deleted_by_email FROM ed_sales WHERE id = $1`, recB.ID); err != nil || deletedBy != "staff@example.com" {
		t.Errorf("deleted_by_email = %q, %v", deletedBy, err)
	}
	if code, body := env.do(http.MethodPost, "/ed-sales", fmt.Sprintf(`{"lines":[{"invoiceNumber":%q,"idInSale":1}]}`, env.invoice("PJ-B"))); code != http.StatusCreated {
		t.Errorf("record again after delete: %d %s", code, body)
	}

	// Lines without a discount show when asked for, and can be recorded: the
	// base is the full price.
	code, body = env.do(http.MethodGet, "/ed-sales/candidates?discounted=false&from=2026-12-01&until=2026-12-31&q="+env.suffix, "")
	if code != http.StatusOK || !strings.Contains(body, env.invoice("PJ-N")) {
		t.Errorf("candidates with discounted=false must include PJ-N: %d %s", code, body)
	}
	if code, body := env.do(http.MethodGet, "/ed-sales/candidates?discounted=maybe&from=2026-12-01&until=2026-12-31", ""); code != http.StatusBadRequest {
		t.Errorf("discounted=maybe: %d %s", code, body)
	}
	code, body = env.do(http.MethodPost, "/ed-sales", fmt.Sprintf(`{"lines":[{"invoiceNumber":%q,"idInSale":1}]}`, env.invoice("PJ-N")))
	if code != http.StatusCreated {
		t.Fatalf("line without discount: %d %s", code, body)
	}
	if recN := decode[struct {
		Records []edsale.Record `json:"records"`
	}](t, body).Records[0]; !recN.Base.Equal(decimal.NewFromInt(5000)) || !recN.Bonus.Equal(decimal.NewFromInt(500)) {
		t.Errorf("PJ-N record: %+v", recN)
	}

	// Writes need the user's email.
	req := httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/ed-sales/%d", recX.ID), nil)
	w := httptest.NewRecorder()
	env.router.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("delete without X-Email: %d", w.Code)
	}
}

func TestVmedisNamesAreUniquePerEmployee(t *testing.T) {
	env := newFlowEnv(t)

	upper := strings.ToUpper(env.salesman)
	_, err := env.hris.UpdateEmployee(context.Background(), env.c.ID, hris.UpdateEmployeeRequest{Name: env.c.Name, ShiftFee: env.c.ShiftFee, VmedisSalesmanName: &upper})
	if !errors.Is(err, hris.ErrVmedisNameTaken) {
		t.Errorf("taking another employee's salesman name: %v", err)
	}

	// Omitting the fields keeps them; an empty string unlinks.
	a, err := env.hris.UpdateEmployee(context.Background(), env.a.ID, hris.UpdateEmployeeRequest{Name: env.a.Name, ShiftFee: env.a.ShiftFee})
	if err != nil || a.VmedisSalesmanName == nil || *a.VmedisSalesmanName != env.salesman {
		t.Errorf("update without the fields: %+v, %v", a.VmedisSalesmanName, err)
	}
	empty := " "
	a, err = env.hris.UpdateEmployee(context.Background(), env.a.ID, hris.UpdateEmployeeRequest{Name: env.a.Name, ShiftFee: env.a.ShiftFee, VmedisSalesmanName: &empty})
	if err != nil || a.VmedisSalesmanName != nil {
		t.Errorf("unlink: %+v, %v", a.VmedisSalesmanName, err)
	}
}

func findComponent(s salary.Salary, description string) *salary.Component {
	for i := range s.Components {
		if s.Components[i].Description == description {
			return &s.Components[i]
		}
	}
	return nil
}

// setReturned makes the proxy say how much of a line was returned.
func (e *flowEnv) setReturned(invoice string, id int, amount, total string) {
	e.t.Helper()
	for i := range e.proxy.lines {
		l := &e.proxy.lines[i]
		if l.InvoiceNumber == e.invoice(invoice) && l.IDInSale == id {
			a, t := decimal.RequireFromString(amount), decimal.RequireFromString(total)
			l.ReturnedAmount, l.ReturnedTotal = &a, &t
			return
		}
	}
	e.t.Fatalf("no line %s/%d", invoice, id)
}

func (e *flowEnv) monthOf(employeeID int64) edsale.MonthReport {
	e.t.Helper()
	code, body := e.do(http.MethodGet, fmt.Sprintf("/ed-sales?month=2026-12&employeeID=%d", employeeID), "")
	if code != http.StatusOK {
		e.t.Fatalf("month report: %d %s", code, body)
	}
	return decode[edsale.MonthReport](e.t, body)
}

// TestEDSalesReturns checks the bonus after returns: paid on the base less
// what came back, checked whenever the month or the salary is read; a fully
// returned line can't be recorded; a snapshot is refused when the returns
// can't be checked; and a return after the snapshot changes nothing paid.
func TestEDSalesReturns(t *testing.T) {
	env := newFlowEnv(t)
	ctx := context.Background()
	december := timex.NewMonth(2026, 12)

	// PJ-A: 3 strips at 12500 less 7500, base 30000. Nothing returned yet.
	env.setReturned("PJ-A", 1, "0", "0")
	code, body := env.do(http.MethodPost, "/ed-sales", fmt.Sprintf(`{"lines":[{"invoiceNumber":%q,"idInSale":1}]}`, env.invoice("PJ-A")))
	if code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}

	// One strip comes back: Rp12.500 less its share of the discount, 10000.
	env.setReturned("PJ-A", 1, "1", "10000")
	report := env.monthOf(env.a.ID)
	if len(report.Records) != 1 || report.ReturnsUnchecked {
		t.Fatalf("month report: %+v", report)
	}
	rec := report.Records[0]
	if !rec.Base.Equal(decimal.NewFromInt(30000)) || !rec.ReturnedAmount.Equal(decimal.NewFromInt(1)) || !rec.ReturnedBase.Equal(decimal.NewFromInt(10000)) ||
		!rec.EffectiveBase.Equal(decimal.NewFromInt(20000)) || !rec.Bonus.Equal(decimal.NewFromInt(2000)) || rec.ReturnsCheckedAt == nil || rec.ReturnedAfterSnapshot {
		t.Errorf("returned record: %+v", rec)
	}
	if !report.Total.Base.Equal(decimal.NewFromInt(20000)) || !report.Total.Bonus.Equal(decimal.NewFromInt(2000)) {
		t.Errorf("month total after returns: %+v", report.Total)
	}

	salaryA, err := env.salary.GetSalary(ctx, "staff@example.com", env.a.ID, december)
	if c := findComponent(salaryA, "Bonus penjualan ED"); err != nil || c == nil || !c.Amount.Equal(decimal.NewFromInt(20000)) || !c.Total().Equal(decimal.NewFromInt(2000)) {
		t.Errorf("salary component after returns: %+v, %v", c, err)
	}

	// A line that came back in full can't be recorded.
	env.setReturned("PJ-X", 2, "1", "25000")
	code, body = env.do(http.MethodGet, "/ed-sales/candidates?from=2026-12-01&until=2026-12-31&q="+env.invoice("PJ-X"), "")
	if c := decode[edsale.CandidatesResponse](t, body).Lines; code != http.StatusOK || len(c) != 1 || !c[0].FullyReturned || c[0].ReturnedAmount == nil {
		t.Errorf("fully returned candidate: %d %s", code, body)
	}
	code, body = env.do(http.MethodPost, "/ed-sales", fmt.Sprintf(`{"lines":[{"invoiceNumber":%q,"idInSale":2,"employeeId":%d}]}`, env.invoice("PJ-X"), env.c.ID))
	if code != http.StatusBadRequest || !strings.Contains(body, "fully_returned") {
		t.Errorf("recording a fully returned line: %d %s", code, body)
	}

	// With the proxy down, the last checked values are shown and said to be
	// so, and a snapshot is refused.
	env.proxy.down = true
	env.setReturned("PJ-A", 1, "3", "30000")
	report = env.monthOf(env.a.ID)
	if !report.ReturnsUnchecked || !report.Records[0].EffectiveBase.Equal(decimal.NewFromInt(20000)) {
		t.Errorf("month report with the proxy down: %+v", report)
	}
	salaryA, err = env.salary.GetSalary(ctx, "staff@example.com", env.a.ID, december)
	if err != nil || !hasExtraInfo(salaryA, "Bonus penjualan ED") {
		t.Errorf("salary with the proxy down must say the returns are unchecked: %+v, %v", salaryA.ExtraInfos, err)
	}
	if _, err := env.salary.CreateSnapshot(ctx, "staff@example.com", salary.CreateSnapshotRequest{EmployeeID: env.a.ID, Month: december}); !errors.Is(err, edsale.ErrReturnsUnchecked) {
		t.Errorf("snapshot with the proxy down: %v, want ErrReturnsUnchecked", err)
	}

	// After the snapshot, a later return only marks the record.
	env.proxy.down = false
	env.setReturned("PJ-A", 1, "1", "10000")
	if _, err := env.salary.CreateSnapshot(ctx, "staff@example.com", salary.CreateSnapshotRequest{EmployeeID: env.a.ID, Month: december}); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	env.setReturned("PJ-A", 1, "2", "20000")
	rec = env.monthOf(env.a.ID).Records[0]
	if !rec.ReturnedAmount.Equal(decimal.NewFromInt(1)) || !rec.EffectiveBase.Equal(decimal.NewFromInt(20000)) || !rec.ReturnedAfterSnapshot || !rec.Locked {
		t.Errorf("record returned after the snapshot: %+v", rec)
	}
}

func hasExtraInfo(s salary.Salary, title string) bool {
	for _, info := range s.ExtraInfos {
		if info.Title == title {
			return true
		}
	}
	return false
}
