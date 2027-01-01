package salary

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/shopspring/decimal"
	"github.com/turfaa/apotek-hris/internal/hris"
	"github.com/turfaa/apotek-hris/internal/salary/payslip"
	"github.com/turfaa/apotek-hris/pkg/timex"
	bifast "github.com/turfaa/ocbc-bifast-generator"
)

// testBankTransfer is made up.
var testBankTransfer = bifast.Config{
	OrgID:          "ORGID",
	DebitAccountNo: "123456789012",
	SenderName:     "Penggajian Apotek Contoh",
	PurposeCode:    "03",
}

// Without the OCBC settings, both file routes answer 503 before touching the
// database, and bad requests are refused first.
func TestBIFASTRoutesWithoutConfig(t *testing.T) {
	r := chi.NewRouter()
	NewHandler(&Service{}).RegisterRoutes(r)

	cases := []struct {
		method, path, body string
		want               int
	}{
		{http.MethodGet, "/salary/snapshots/bifast/preview?month=2026-10", "", http.StatusServiceUnavailable},
		{http.MethodGet, "/salary/snapshots/bifast/preview?month=2026-10&employeeID=3", "", http.StatusServiceUnavailable},
		{http.MethodGet, "/salary/snapshots/bifast/preview", "", http.StatusBadRequest},
		{http.MethodGet, "/salary/snapshots/bifast/preview?month=2026-10&employeeID=x", "", http.StatusBadRequest},
		{http.MethodPost, "/salary/snapshots/bifast.txt", `{"month":"2026-10","employeeIDs":[1]}`, http.StatusServiceUnavailable},
		{http.MethodPost, "/salary/snapshots/bifast.txt", `{"month":"2026-10","employeeIDs":[]}`, http.StatusBadRequest},
		{http.MethodPost, "/salary/snapshots/bifast.txt", `{"employeeIDs":[1]}`, http.StatusBadRequest},
		{http.MethodPost, "/salary/snapshots/bifast.txt", `{"month":"oktober","employeeIDs":[1]}`, http.StatusBadRequest},
		{http.MethodPost, "/salary/snapshots/bifast.txt", `not json`, http.StatusBadRequest},
		{http.MethodGet, "/salary/bank-accounts/abc", "", http.StatusNotFound},
		{http.MethodGet, "/salary/bifast/participants", "", http.StatusOK},
	}

	for _, c := range cases {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, strings.NewReader(c.body)))
		if rec.Code != c.want {
			t.Errorf("%s %s = %d, want %d (%s)", c.method, c.path, rec.Code, c.want, rec.Body.String())
		}
	}
}

// Invalid bank accounts are refused before touching the database.
func TestPutBankAccountValidation(t *testing.T) {
	r := chi.NewRouter()
	NewHandler(&Service{}).RegisterRoutes(r)

	bodies := []string{
		`{"bankBIC":"XXXXIDJA","accountNumber":"123","accountName":"Budi"}`,
		`{"bankBIC":"CENAIDJA","accountNumber":"12-3","accountName":"Budi"}`,
		`{"bankBIC":"CENAIDJA","accountNumber":"12345678901234567890","accountName":"Budi"}`,
		`{"bankBIC":"CENAIDJA","accountNumber":"123","accountName":"   "}`,
		`{"bankBIC":"CENAIDJA","accountNumber":"123","accountName":"Budi & Ani"}`,
		`{"bankBIC":"CENAIDJA","accountNumber":"123","accountName":"` + strings.Repeat("a", 101) + `"}`,
		`{"bankBIC":"","accountNumber":"","accountName":""}`,
	}
	for _, body := range bodies {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/salary/bank-accounts/1", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("PUT %s = %d, want 400 (%s)", body, rec.Code, rec.Body.String())
		}
	}
}

type bifastTestEnv struct {
	service *Service
	month   timex.Month
	// employees are named so they sort A, B, C, D.
	employees map[string]int64
}

// newBIFASTTestEnv makes four employees, A to D, in a month of its own.
func newBIFASTTestEnv(t *testing.T) *bifastTestEnv {
	t.Helper()

	db := openJournalTestDB(t)
	env := &bifastTestEnv{
		service:   NewService(db, hris.NewService(db), nil, payslip.Letterhead{}, JournalConfig{}, nil, testBankTransfer, nil, EmployeeDebtConfig{}),
		employees: map[string]int64{},
	}

	// A month no other test uses.
	var n int
	if err := db.Get(&n, `SELECT COUNT(*) FROM employees`); err != nil {
		t.Fatal(err)
	}
	env.month = timex.NewMonth(2100+n%800, 1)

	for _, key := range []string{"A", "B", "C", "D"} {
		var id int64
		if err := db.Get(&id, `INSERT INTO employees (name, shift_fee) VALUES ($1, 0) RETURNING id`, key+" Karyawan "+t.Name()); err != nil {
			t.Fatalf("insert employee: %v", err)
		}
		env.employees[key] = id
	}
	return env
}

func (env *bifastTestEnv) snapshot(t *testing.T, key string, amounts ...int64) {
	t.Helper()

	var components []Component
	for i, amount := range amounts {
		description := "Gaji Pokok"
		if i > 0 {
			description = "Utang Kasbon"
		}
		components = append(components, Component{Description: description, Amount: decimal.NewFromInt(amount), Multiplier: decimal.NewFromInt(1)})
	}

	if _, err := env.service.db.CreateSnapshot(context.Background(), env.employees[key], env.month, Salary{Components: components}, nil, 0); err != nil {
		t.Fatalf("create snapshot: %v", err)
	}
}

func (env *bifastTestEnv) account(t *testing.T, key, bic string) {
	t.Helper()

	if _, err := env.service.PutBankAccount(context.Background(), env.employees[key], PutBankAccountRequest{
		BankBIC: bic, AccountNumber: "0001112223", AccountName: " nama  karyawan " + key,
	}); err != nil {
		t.Fatalf("put bank account: %v", err)
	}
}

func TestBIFASTPreviewAndRender(t *testing.T) {
	env := newBIFASTTestEnv(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 28, 20, 0, 0, 0, time.UTC) // the 29th in Jakarta

	// A: paid 3M less 500k utang. B: no account. C: total ≤ 0. D: none.
	env.snapshot(t, "A", 3_000_000, -500_000)
	env.snapshot(t, "B", 1_000_000)
	env.snapshot(t, "C", 100_000, -100_000)
	env.account(t, "A", "BSMDIDJA")
	env.account(t, "C", "CENAIDJA")

	preview, err := env.service.PreviewBIFAST(ctx, env.month, nil, now)
	if err != nil {
		t.Fatalf("PreviewBIFAST: %v", err)
	}
	if preview.ValueDate != "2026-11-29" || preview.DebitAccountNo != "123456789012" || len(preview.Duplicates) != 0 {
		t.Errorf("preview = %+v", preview)
	}
	if len(preview.Rows) != 3 {
		t.Fatalf("got %d rows, want 3", len(preview.Rows))
	}

	a, b, c := preview.Rows[0], preview.Rows[1], preview.Rows[2]
	if a.EmployeeID != env.employees["A"] || !a.Eligible || a.Reason != nil || !a.Amount.Equal(decimal.NewFromInt(2_500_000)) ||
		a.BankName != "BANK SYARIAH INDONESIA" || a.AccountName != "nama karyawan A" {
		t.Errorf("row A = %+v", a)
	}
	if b.Eligible || b.Reason == nil || *b.Reason != BIFASTReasonMissingBankAccount {
		t.Errorf("row B = %+v", b)
	}
	if c.Eligible || c.Reason == nil || *c.Reason != BIFASTReasonNonPositiveTotal {
		t.Errorf("row C = %+v", c)
	}

	// The preview is filtered by employee.
	onlyB, err := env.service.PreviewBIFAST(ctx, env.month, new(env.employees["B"]), now)
	if err != nil || len(onlyB.Rows) != 1 || onlyB.Rows[0].EmployeeID != env.employees["B"] {
		t.Errorf("filtered preview = %+v, %v", onlyB, err)
	}

	file, err := env.service.RenderBIFAST(ctx, RenderBIFASTRequest{Month: env.month, EmployeeIDs: []int64{env.employees["A"], env.employees["A"]}}, now)
	if err != nil {
		t.Fatalf("RenderBIFAST: %v", err)
	}
	if file.Count != 1 || !file.Total.Equal(decimal.NewFromInt(2_500_000)) || file.Filename != "OCBC_BIFAST_GAJI_"+env.month.String()+"_20261129.txt" {
		t.Errorf("file = %s, %d, %s", file.Filename, file.Count, file.Total)
	}
	line := strings.TrimSuffix(string(file.Content), "\r\n")
	if len(line) != bifast.LineLength {
		t.Fatalf("line is %d characters", len(line))
	}
	if got := strings.TrimSpace(line[34:54]); got != bifastCustomerRef(env.month.Year, env.month.Month, env.employees["A"]) {
		t.Errorf("customer ref = %q", got)
	}
	if got := line[109:127]; got != "000000002500000.00" {
		t.Errorf("amount = %q", got)
	}
	if got := strings.TrimSpace(line[127:227]); got != "GAJI JANUARI "+env.month.String()[:4] {
		t.Errorf("remarks = %q", got)
	}

	// Ineligible and unknown employees are refused, with a reason each.
	_, err = env.service.RenderBIFAST(ctx, RenderBIFASTRequest{Month: env.month, EmployeeIDs: []int64{env.employees["A"], env.employees["B"], env.employees["C"], env.employees["D"]}}, now)
	selection, ok := errors.AsType[*BIFASTSelectionError](err)
	if !ok {
		t.Fatalf("err = %v, want a selection error", err)
	}
	reasons := map[int64]string{}
	for _, p := range selection.Problems {
		reasons[p.EmployeeID] = p.Reason
	}
	if reasons[env.employees["B"]] != BIFASTReasonMissingBankAccount || reasons[env.employees["C"]] != BIFASTReasonNonPositiveTotal ||
		reasons[env.employees["D"]] != BIFASTReasonNoSnapshot || len(reasons) != 3 {
		t.Errorf("reasons = %v", reasons)
	}

	// A second snapshot of A blocks the preview's row and the download.
	env.snapshot(t, "A", 3_000_000)
	preview, err = env.service.PreviewBIFAST(ctx, env.month, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Duplicates) != 1 || preview.Duplicates[0].EmployeeID != env.employees["A"] || preview.Duplicates[0].Count != 2 || len(preview.Rows) != 2 {
		t.Errorf("preview with duplicates = %+v", preview)
	}
	if _, err := env.service.RenderBIFAST(ctx, RenderBIFASTRequest{Month: env.month, EmployeeIDs: []int64{env.employees["A"]}}, now); !errors.Is(err, ErrBIFASTDuplicates) {
		t.Errorf("err = %v, want ErrBIFASTDuplicates", err)
	}

	// No snapshots at all.
	empty := timex.NewMonth(env.month.Year, 2)
	if _, err := env.service.PreviewBIFAST(ctx, empty, nil, now); !errors.Is(err, ErrNoSnapshots) {
		t.Errorf("err = %v, want ErrNoSnapshots", err)
	}
}

func TestBankAccountCRUD(t *testing.T) {
	env := newBIFASTTestEnv(t)
	ctx := context.Background()
	id := env.employees["A"]

	if _, err := env.service.GetBankAccount(ctx, id); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("get before put: err = %v", err)
	}

	account, err := env.service.PutBankAccount(ctx, id, PutBankAccountRequest{BankBIC: "pdjbidja", AccountNumber: " 0012 ", AccountName: "Ani"})
	if err != nil {
		t.Fatal(err)
	}
	if account.BankBIC != "PDJBIDJA" || account.AccountNumber != "0012" || account.BankName != "BANK PEMBANGUNAN DAERAH JAWA BARAT & BANTEN" {
		t.Errorf("account = %+v", account)
	}

	account, err = env.service.PutBankAccount(ctx, id, PutBankAccountRequest{BankBIC: "CENAIDJA", AccountNumber: "99", AccountName: "Ani B"})
	if err != nil || account.AccountNumber != "99" || account.BankName != "BANK CENTRAL ASIA" {
		t.Errorf("update = %+v, %v", account, err)
	}

	all, err := env.service.GetBankAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range all {
		found = found || a.EmployeeID == id
	}
	if !found {
		t.Error("account not listed")
	}

	if _, err := env.service.PutBankAccount(ctx, 1<<50, PutBankAccountRequest{BankBIC: "CENAIDJA", AccountNumber: "99", AccountName: "X"}); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("unknown employee: err = %v", err)
	}

	if err := env.service.DeleteBankAccount(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := env.service.DeleteBankAccount(ctx, id); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("second delete: err = %v", err)
	}
}

// The 422 body names every employee that cannot be paid.
func TestBIFASTSelectionResponse(t *testing.T) {
	rec := httptest.NewRecorder()
	bifastError(rec, &BIFASTSelectionError{Problems: []BIFASTProblem{{EmployeeID: 3, Reason: BIFASTReasonNoSnapshot}}})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("code = %d", rec.Code)
	}

	var body bifastSelectionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Employees) != 1 || body.Employees[0].EmployeeID != 3 || body.Message == "" {
		t.Errorf("body = %+v", body)
	}
}

// An employee with an OCBC account is paid by Internal Fund Transfer.
func TestBIFASTRenderOCBCAccountIsInternalTransfer(t *testing.T) {
	env := newBIFASTTestEnv(t)
	now := time.Date(2026, 11, 28, 20, 0, 0, 0, time.UTC)

	env.snapshot(t, "A", 3_000_000)
	env.account(t, "A", bifast.OCBCBIC)
	env.snapshot(t, "B", 2_000_000)
	env.account(t, "B", bifast.OCBCSyariahBIC)

	file, err := env.service.RenderBIFAST(context.Background(), RenderBIFASTRequest{Month: env.month, EmployeeIDs: []int64{env.employees["A"], env.employees["B"]}}, now)
	if err != nil {
		t.Fatalf("RenderBIFAST: %v", err)
	}
	for i, line := range strings.Split(strings.TrimSuffix(string(file.Content), "\r\n"), "\r\n") {
		if got := line[30:34]; got != "IFT " {
			t.Errorf("line %d product type = %q, want IFT", i+1, got)
		}
	}
}

// An employee's address goes in their own line, as the beneficiary's; the
// sender's stays the configured one, and a line without one asks for none.
func TestBIFASTRenderNotifiesEmployees(t *testing.T) {
	const sender = "payroll@example.com"
	env := newBIFASTTestEnv(t)
	env.service.bankTransfer.NotifySenderEmail = sender
	ctx := context.Background()
	now := time.Date(2026, 11, 28, 20, 0, 0, 0, time.UTC)

	banks := map[string]string{"A": "BSMDIDJA", "B": "CENAIDJA", "C": bifast.OCBCBIC}
	emails := map[string]string{"A": "Ani.A@example.com", "B": "", "C": "citra@example.com"}
	keys := []string{"A", "B", "C"}
	var ids []int64
	for _, key := range keys {
		env.snapshot(t, key, 1_000_000)
		env.account(t, key, banks[key])
		ids = append(ids, env.employees[key])
		if emails[key] != "" {
			if _, err := env.service.hrisService.UpdateEmployee(ctx, env.employees[key], hris.UpdateEmployeeRequest{
				Name: key + " Karyawan " + t.Name(), ShiftFee: decimal.NewFromInt(1), Email: new(emails[key]),
			}); err != nil {
				t.Fatal(err)
			}
		}
	}

	preview, err := env.service.PreviewBIFAST(ctx, env.month, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	file, err := env.service.RenderBIFAST(ctx, RenderBIFASTRequest{Month: env.month, EmployeeIDs: ids}, now)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(file.Content), "\r\n"), "\r\n")
	if len(preview.Rows) != 3 || len(lines) != 3 {
		t.Fatalf("%d rows, %d lines, want 3", len(preview.Rows), len(lines))
	}

	for i, key := range keys {
		if got := preview.Rows[i].Email; got != emails[key] {
			t.Errorf("%s: preview email = %q, want %q", key, got, emails[key])
		}
		if got := strings.TrimRight(lines[i][1292:1401], " "); got != "1111EMAIL"+sender {
			t.Errorf("%s: sender notification = %q", key, got)
		}
		want := "0"
		if emails[key] != "" {
			want = "1EMAIL" + emails[key]
		}
		if got := strings.TrimRight(lines[i][1401:1507], " "); got != want {
			t.Errorf("%s: beneficiary notification = %q, want %q", key, got, want)
		}
	}
}
