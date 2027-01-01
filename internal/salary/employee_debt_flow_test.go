package salary

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/turfaa/apotek-hris/docs"
	"github.com/turfaa/apotek-hris/internal/apicontract"
	"github.com/turfaa/apotek-hris/internal/attendance"
	"github.com/turfaa/apotek-hris/internal/hris"
	"github.com/turfaa/apotek-hris/internal/salary/payslip"
	"github.com/turfaa/apotek-hris/pkg/timex"
	"github.com/turfaa/apotek-hris/pkg/vmedisproxy"
	bifast "github.com/turfaa/ocbc-bifast-generator"
)

type debtEnv struct {
	t       *testing.T
	service *Service
	proxy   *fakeProxy
	router  http.Handler
	suffix  string
	name    string
	a, b    int64
}

var january = timex.NewMonth(2027, 1)

// newDebtEnv is on 5 January 2027, with two employees whose names are unique
// to the test.
func newDebtEnv(t *testing.T) *debtEnv {
	t.Helper()
	db := openJournalTestDB(t)
	env := &debtEnv{t: t, proxy: newFakeProxy(), suffix: strconv.Itoa(rand.IntN(1_000_000_000))}
	letters := ""
	for _, c := range env.suffix {
		letters += string('a' + c - '0')
	}
	env.name = "Aa" + letters
	env.service = NewService(db, hris.NewService(db), attendance.NewService(db), payslip.Letterhead{}, JournalConfig{Accounts: testAccounts}, env.proxy, bifast.Config{}, nil, EmployeeDebtConfig{StartMonth: "2026-12"})
	env.service.now = func() time.Time { return time.Date(2027, 1, 5, 10, 0, 0, 0, time.Local) }
	for name, id := range map[string]*int64{env.name + " Contoh": &env.a, "Bb" + letters: &env.b} {
		if err := db.Get(id, `INSERT INTO employees (name, shift_fee) VALUES ($1, 0) RETURNING id`, name); err != nil {
			t.Fatal(err)
		}
		// Other tests' employees would each have their salary calculated.
		t.Cleanup(func() { _, _ = db.Exec(`UPDATE employees SET is_active = FALSE WHERE id = $1`, *id) })
	}

	spec, err := apicontract.LoadSpec(docs.OpenAPISpec)
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	NewHandler(env.service).RegisterRoutes(router)
	env.router = apicontract.NewChecker(t, spec, "/api/v1").Wrap(router)
	return env
}

func (e *debtEnv) v(voucher string) string { return voucher + "-" + e.suffix }

func (e *debtEnv) ledger(entries ...vmedisproxy.LedgerEntry) {
	for i := range entries {
		entries[i].VoucherNo = e.v(entries[i].VoucherNo)
	}
	e.proxy.ledger = entries
}

func (e *debtEnv) do(method, path string, body any, want int, into any) {
	e.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.MarshalWrite(&buf, body); err != nil {
			e.t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("X-Email", "admin@example.com")
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	if rec.Code != want {
		e.t.Fatalf("%s %s: got %d, want %d: %s", method, path, rec.Code, want, rec.Body)
	}
	if into != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), into); err != nil {
			e.t.Fatal(err)
		}
	}
}

func (e *debtEnv) get(month timex.Month) (res EmployeeDebts) {
	e.t.Helper()
	e.do("GET", "/salary/"+month.String()+"/employee-debts", nil, 200, &res)
	return res
}

func (e *debtEnv) save(month timex.Month, req SaveEmployeeDebtsRequest, want int) (res EmployeeDebts) {
	e.t.Helper()
	var into any
	if want == 200 {
		into = &res
	}
	e.do("POST", "/salary/"+month.String()+"/employee-debts", req, want, into)
	return res
}

func (e *debtEnv) employee(debts EmployeeDebts, id int64) EmployeeDebt {
	e.t.Helper()
	for _, emp := range debts.Employees {
		if emp.EmployeeID == id {
			return emp
		}
	}
	e.t.Fatalf("employee %d isn't in the response", id)
	return EmployeeDebt{}
}

func (e *debtEnv) assign(voucher string, employeeID int64) EmployeeDebtAssignment {
	return EmployeeDebtAssignment{VoucherNo: e.v(voucher), EmployeeID: &employeeID}
}

func deduct(employeeID, amount, expected int64) EmployeeDebtDeductionRequest {
	return EmployeeDebtDeductionRequest{EmployeeID: employeeID, Amount: rp(amount), ExpectedDebt: rp(expected)}
}

func (e *debtEnv) components(month timex.Month, id int64) (res []map[string]any) {
	e.t.Helper()
	e.do("GET", fmt.Sprintf("/salary/%s/%d/additional-components", month, id), nil, 200, &res)
	return res
}

func TestEmployeeDebtsFlow(t *testing.T) {
	e := newDebtEnv(t)
	e.ledger(
		ledgerEntry("K1", 12, 8, "KASBON "+e.name, 500_000, 0),
		ledgerEntry("K2", 12, 9, "kasbon tanpa nama", 300_000, 0),
		ledgerEntry("X", 12, 10, "bukan kasbon", 99_000, 0),
	)

	// Suggested, but not counted until saved.
	got := e.get(december)
	if len(got.Journals) != 3 || got.StartMonth != december || got.FetchedAt.IsZero() {
		t.Fatalf("got %+v", got)
	}
	if j := got.Journals[0]; j.SuggestedEmployeeID == nil || *j.SuggestedEmployeeID != e.a || j.EmployeeID != nil || j.Ignored {
		t.Errorf("K1 = %+v", j)
	}
	if got.Journals[1].SuggestedEmployeeID != nil {
		t.Errorf("K2 = %+v, want no suggestion", got.Journals[1])
	}
	if a := e.employee(got, e.a); !a.Debt.IsZero() {
		t.Errorf("a suggestion counts as debt: %+v", a)
	}
	if from, until := e.proxy.ledgerFrom, e.proxy.ledgerUntil; from != "2026-12-01" || until != "2027-01-05" || e.proxy.ledgerAccount != "171001" {
		t.Errorf("read the ledger of %s from %s until %s", e.proxy.ledgerAccount, from, until)
	}

	// Matches only.
	got = e.save(december, SaveEmployeeDebtsRequest{Assignments: []EmployeeDebtAssignment{{VoucherNo: e.v("X"), Ignored: true}}}, 200)
	if !got.Journals[2].Ignored {
		t.Errorf("X = %+v, want ignored", got.Journals[2])
	}

	// A partial deduction, with its matches.
	got = e.save(december, SaveEmployeeDebtsRequest{
		Assignments: []EmployeeDebtAssignment{e.assign("K1", e.a)},
		Deductions:  []EmployeeDebtDeductionRequest{deduct(e.a, 200_000, 500_000)},
	}, 200)
	a := e.employee(got, e.a)
	if a.Deduction == nil || !a.Deduction.Amount.Equal(rp(200_000)) || !a.Debt.Equal(rp(300_000)) || !a.NewDebt.Equal(rp(500_000)) {
		t.Errorf("after deducting: %+v", a)
	}
	components := e.components(december, e.a)
	if len(components) != 1 || components[0]["description"] != "Utang kasbon" || components[0]["amount"] != "-200000" || components[0]["multiplier"] != "1" || components[0]["fromEmployeeDebt"] != true {
		t.Errorf("components = %v", components)
	}
	var recorded struct {
		AssignedBy string `db:"assigned_by"`
		CreatedBy  string `db:"created_by"`
	}
	if err := e.service.db.db.Get(&recorded, `SELECT j.assigned_by, d.created_by FROM salary_employee_debt_journals j JOIN salary_employee_debt_deductions d USING (employee_id) WHERE j.voucher_no = $1`, e.v("K1")); err != nil || recorded.AssignedBy != "admin@example.com" || recorded.CreatedBy != "admin@example.com" {
		t.Errorf("recorded %+v, %v", recorded, err)
	}

	// At most one a month.
	e.save(december, SaveEmployeeDebtsRequest{Deductions: []EmployeeDebtDeductionRequest{deduct(e.a, 100_000, 300_000)}}, 409)

	// The rest carries over; the journal without a choice stays listed.
	got = e.get(january)
	if a := e.employee(got, e.a); !a.CarriedOver.Equal(rp(300_000)) || !a.Debt.Equal(rp(300_000)) || a.Deduction != nil {
		t.Errorf("in january: %+v", a)
	}
	if len(got.Journals) != 1 || got.Journals[0].VoucherNo != e.v("K2") {
		t.Errorf("listed in january: %+v", got.Journals)
	}

	// Deleting the component gives the debt back.
	e.do("DELETE", fmt.Sprintf("/salary/%s/%d/additional-components/%d", december, e.a, a.Deduction.ComponentID), nil, 200, nil)
	if a := e.employee(e.get(december), e.a); a.Deduction != nil || !a.Debt.Equal(rp(500_000)) {
		t.Errorf("after deleting the component: %+v", a)
	}
}

func TestEmployeeDebtsSnapshot(t *testing.T) {
	e := newDebtEnv(t)
	e.ledger(ledgerEntry("K1", 12, 8, "Kasbon", 500_000, 0), ledgerEntry("K2", 12, 8, "Kasbon", 100_000, 0))
	got := e.save(december, SaveEmployeeDebtsRequest{
		Assignments: []EmployeeDebtAssignment{e.assign("K1", e.a), e.assign("K2", e.b)},
		Deductions:  []EmployeeDebtDeductionRequest{deduct(e.a, 500_000, 500_000)},
	}, 200)
	componentPath := fmt.Sprintf("/salary/%s/%d/additional-components/%d", december, e.a, e.employee(got, e.a).Deduction.ComponentID)

	snapshots := map[int64]Snapshot{}
	for _, id := range []int64{e.a, e.b} {
		snapshot, err := e.service.CreateSnapshot(context.Background(), "admin@example.com", CreateSnapshotRequest{EmployeeID: id, Month: december})
		if err != nil {
			t.Fatal(err)
		}
		snapshots[id] = snapshot
	}
	if total := snapshots[e.a].Salary.Total(); !total.Equal(rp(-500_000)) {
		t.Errorf("the snapshot's total is %s, without the deduction", total)
	}

	b := e.employee(e.get(december), e.b)
	if b.BlockedReason == nil || *b.BlockedReason != DebtBlockedSnapshot || b.SnapshotID == nil || *b.SnapshotID != snapshots[e.b].ID {
		t.Errorf("with a snapshot: %+v", b)
	}
	e.save(december, SaveEmployeeDebtsRequest{Deductions: []EmployeeDebtDeductionRequest{deduct(e.b, 100_000, 100_000)}}, 409)
	e.do("DELETE", componentPath, nil, 409, nil)

	// A deleted snapshot blocks nothing.
	for _, s := range snapshots {
		if err := e.service.DeleteSnapshot(context.Background(), s.ID); err != nil {
			t.Fatal(err)
		}
	}
	e.do("DELETE", componentPath, nil, 200, nil)
	if components := e.components(december, e.a); len(components) != 0 {
		t.Errorf("components after deleting = %v", components)
	}
}

// Posting a snapshot creates one Pelunasan for the deducted amount, which is
// neither listed nor counted, and leaves the account as tracked here.
func TestEmployeeDebtsPostedRepayment(t *testing.T) {
	e := newDebtEnv(t)
	e.ledger(ledgerEntry("K1", 12, 8, "Kasbon", 500_000, 0))
	e.do("POST", fmt.Sprintf("/salary/%s/%d/additional-components", december, e.a), map[string]string{"description": "Gaji", "amount": "1000000", "multiplier": "1"}, 200, nil)
	before := e.get(december)
	if a := e.employee(before, e.a); !a.SalaryTotal.Equal(rp(1_000_000)) {
		t.Errorf("salaryTotal = %s", a.SalaryTotal)
	}
	e.save(december, SaveEmployeeDebtsRequest{
		Assignments: []EmployeeDebtAssignment{e.assign("K1", e.a)},
		Deductions:  []EmployeeDebtDeductionRequest{deduct(e.a, 200_000, 500_000)},
	}, 200)
	snapshot, err := e.service.CreateSnapshot(context.Background(), "admin@example.com", CreateSnapshotRequest{EmployeeID: e.a, Month: december})
	if err != nil {
		t.Fatal(err)
	}
	index := -1
	for i, c := range snapshot.Salary.Components {
		if c.Description == "Utang kasbon" {
			index = i
		}
	}
	journal, err := e.service.PostSnapshotJournal(context.Background(), snapshot.ID, PostSnapshotJournalRequest{DebtComponentIndexes: []int{index}}, JournalPoster{Email: "admin@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	line := journal.Lines[1]
	if !line.Amount.Equal(rp(200_000)) || line.Entry == nil {
		t.Fatalf("pelunasan = %+v", line)
	}

	// Posted, but not in the account: the difference shows.
	difference := e.get(december).AccountDifference.Sub(before.AccountDifference)
	if !difference.Equal(rp(200_000)) {
		t.Errorf("difference without the pelunasan = %s, want 200000", difference)
	}

	pelunasan := ledgerEntry("", 12, 31, line.Description, 0, 200_000)
	pelunasan.VoucherNo = *line.Entry.VoucherNo
	e.proxy.ledger = append(e.proxy.ledger, pelunasan)
	got := e.get(december)
	if len(got.Journals) != 1 || !e.employee(got, e.a).Debt.Equal(rp(300_000)) || !got.AccountDifference.Equal(before.AccountDifference) {
		t.Errorf("with the pelunasan: %+v", got)
	}

	// Found by its keterangan while its outcome is unknown.
	if _, err := e.service.db.db.Exec(`UPDATE salary_snapshot_journal_entries SET status = 'pending', vmedis_voucher_no = NULL WHERE snapshot_id = $1 AND kind = 'debt'`, snapshot.ID); err != nil {
		t.Fatal(err)
	}
	if got := e.get(december); len(got.Journals) != 1 || !e.employee(got, e.a).Debt.Equal(rp(300_000)) {
		t.Errorf("with a pelunasan of unknown outcome: %+v", got)
	}
}

func TestEmployeeDebtsManualComponentAndOverpaid(t *testing.T) {
	e := newDebtEnv(t)
	e.ledger(ledgerEntry("K1", 12, 8, "Kasbon", 500_000, 0), ledgerEntry("P1", 12, 9, "Bayar", 0, 50_000))
	e.do("POST", fmt.Sprintf("/salary/%s/%d/additional-components", december, e.a), map[string]string{"description": "Utang KASBON", "amount": "-500000", "multiplier": "1"}, 200, nil)
	save := SaveEmployeeDebtsRequest{Assignments: []EmployeeDebtAssignment{e.assign("K1", e.a), e.assign("P1", e.b)}}
	got := e.save(december, save, 200)
	a, b := e.employee(got, e.a), e.employee(got, e.b)
	if a.BlockedReason == nil || *a.BlockedReason != DebtBlockedManualComponent {
		t.Errorf("with a manual component: %+v", a)
	}
	if b.BlockedReason == nil || *b.BlockedReason != DebtBlockedOverpaid || !b.Debt.Equal(rp(-50_000)) {
		t.Errorf("overpaid: %+v", b)
	}
	if c := e.components(december, e.a); c[0]["fromEmployeeDebt"] != false {
		t.Errorf("manual component = %v", c)
	}
	e.save(december, SaveEmployeeDebtsRequest{Deductions: []EmployeeDebtDeductionRequest{deduct(e.a, 1, 500_000)}}, 409)
	// Only the month it is in is blocked.
	e.save(january, SaveEmployeeDebtsRequest{Deductions: []EmployeeDebtDeductionRequest{deduct(e.a, 1, 500_000)}}, 200)
}

// A refused save stores nothing, its matches included.
func TestEmployeeDebtsRefusedSaves(t *testing.T) {
	e := newDebtEnv(t)
	e.ledger(ledgerEntry("K1", 12, 8, "Kasbon", 500_000, 0), ledgerEntry("K2", 12, 8, "Kasbon", 10_000, 0))
	assignments := []EmployeeDebtAssignment{e.assign("K1", e.a), e.assign("K2", e.b)}
	unknown := int64(1 << 40)

	var changed struct {
		Message string               `json:"message"`
		Changes []EmployeeDebtChange `json:"changes"`
	}
	e.do("POST", "/salary/2026-12/employee-debts", SaveEmployeeDebtsRequest{Assignments: assignments, Deductions: []EmployeeDebtDeductionRequest{deduct(e.b, 10_000, 10_000), deduct(e.a, 400_000, 400_000)}}, 409, &changed)
	if len(changed.Changes) != 1 || changed.Changes[0].EmployeeID != e.a || !changed.Changes[0].Debt.Equal(rp(500_000)) || !changed.Changes[0].ExpectedDebt.Equal(rp(400_000)) {
		t.Errorf("got %+v", changed)
	}

	fraction := deduct(e.a, 1, 500_000)
	fraction.Amount = fraction.Amount.Div(rp(2))
	for name, req := range map[string]SaveEmployeeDebtsRequest{
		"more than the debt": {Assignments: assignments, Deductions: []EmployeeDebtDeductionRequest{deduct(e.a, 500_001, 500_000)}},
		"zero":               {Assignments: assignments, Deductions: []EmployeeDebtDeductionRequest{deduct(e.a, 0, 500_000)}},
		"negative":           {Assignments: assignments, Deductions: []EmployeeDebtDeductionRequest{deduct(e.a, -1, 500_000)}},
		"not whole":          {Assignments: assignments, Deductions: []EmployeeDebtDeductionRequest{fraction}},
		"twice":              {Assignments: assignments, Deductions: []EmployeeDebtDeductionRequest{deduct(e.a, 1, 500_000), deduct(e.a, 1, 500_000)}},
		"journal twice":      {Assignments: append([]EmployeeDebtAssignment{{VoucherNo: e.v("K1"), Ignored: true}}, assignments...)},
		"no choice":          {Assignments: []EmployeeDebtAssignment{{VoucherNo: e.v("K1")}}},
		"both choices":       {Assignments: []EmployeeDebtAssignment{{VoucherNo: e.v("K1"), EmployeeID: &e.a, Ignored: true}}},
		"unknown journal":    {Assignments: append([]EmployeeDebtAssignment{{VoucherNo: "tidak ada", Ignored: true}}, assignments...)},
		"unknown employee":   {Assignments: append([]EmployeeDebtAssignment{{VoucherNo: e.v("K1"), EmployeeID: &unknown}}, assignments[1])},
	} {
		t.Run(name, func(t *testing.T) {
			e.t = t
			e.save(december, req, 400)
		})
	}
	e.t = t

	e.do("GET", "/salary/2026-11/employee-debts", nil, 400, nil)
	e.save(timex.NewMonth(2026, 11), SaveEmployeeDebtsRequest{}, 400)

	e.proxy.ledgerErr = errors.New("proxy is down")
	e.do("GET", "/salary/2026-12/employee-debts", nil, 502, nil)
	e.save(december, SaveEmployeeDebtsRequest{Assignments: assignments}, 502)
	e.proxy.ledgerErr = nil

	got := e.get(december)
	for _, j := range got.Journals {
		if j.EmployeeID != nil || j.Ignored {
			t.Errorf("a refused save stored %+v", j)
		}
	}
	if c := e.components(december, e.b); len(c) != 0 {
		t.Errorf("a refused save stored %v", c)
	}
}

// Of saves, snapshots and deletions at the same time, no snapshot misses a
// deduction that stays recorded, and no deduction is added twice.
func TestEmployeeDebtsConcurrent(t *testing.T) {
	e := newDebtEnv(t)
	e.ledger(ledgerEntry("K1", 12, 8, "Kasbon", 500_000, 0))
	e.save(december, SaveEmployeeDebtsRequest{Assignments: []EmployeeDebtAssignment{e.assign("K1", e.a)}}, 200)

	ctx := context.Background()
	var wg sync.WaitGroup
	var mu sync.Mutex
	saved := 0
	for _, month := range []timex.Month{december, january, december, january} {
		wg.Go(func() {
			_, err := e.service.SaveEmployeeDebts(ctx, "admin@example.com", month, SaveEmployeeDebtsRequest{Deductions: []EmployeeDebtDeductionRequest{deduct(e.a, 500_000, 500_000)}})
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				saved++
			}
		})
	}
	for range 2 {
		wg.Go(func() {
			_, _ = e.service.CreateSnapshot(ctx, "admin@example.com", CreateSnapshotRequest{EmployeeID: e.a, Month: december})
		})
	}
	wg.Wait()
	if saved != 1 {
		t.Errorf("%d saves deducted the same debt, want 1", saved)
	}

	deducted := len(e.components(december, e.a)) == 1
	snapshots, err := e.service.GetSnapshots(ctx, GetSnapshotsRequest{EmployeeID: &e.a})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range snapshots {
		if got := !s.Salary.Total().IsZero(); got != deducted {
			t.Errorf("snapshot %d has the deduction: %v, but it is recorded: %v", s.ID, got, deducted)
		}
	}
}

// A salary calculated before the deduction was added can't be snapshotted.
func TestEmployeeDebtsStaleSnapshot(t *testing.T) {
	e := newDebtEnv(t)
	e.ledger(ledgerEntry("K1", 12, 8, "Kasbon", 500_000, 0))
	e.save(december, SaveEmployeeDebtsRequest{
		Assignments: []EmployeeDebtAssignment{e.assign("K1", e.a)},
		Deductions:  []EmployeeDebtDeductionRequest{deduct(e.a, 500_000, 500_000)},
	}, 200)
	if _, err := e.service.db.CreateSnapshot(context.Background(), e.a, december, Salary{}, nil, 0); !errors.Is(err, ErrEmployeeDebtChanging) {
		t.Errorf("got %v, want ErrEmployeeDebtChanging", err)
	}
}
