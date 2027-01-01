package salary

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jmoiron/sqlx"
	"github.com/shopspring/decimal"
	"github.com/turfaa/go-date"

	"github.com/turfaa/apotek-hris/docs"
	"github.com/turfaa/apotek-hris/internal/apicontract"
	"github.com/turfaa/apotek-hris/internal/attendance"
	"github.com/turfaa/apotek-hris/internal/hris"
	"github.com/turfaa/apotek-hris/internal/salary/payslip"
	"github.com/turfaa/apotek-hris/pkg/timex"
	bifast "github.com/turfaa/ocbc-bifast-generator"
)

func TestLeaveConversionComponents(t *testing.T) {
	fee := decimal.NewFromInt(50_000)

	if got := leaveConversionComponents(fee, nil); len(got) != 0 {
		t.Errorf("no conversions: got %+v", got)
	}

	one := leaveConversionComponents(fee, []LeaveConversion{{AttendanceTypeName: "Cuti (Berbayar)", Days: 9}})
	if len(one) != 1 || one[0].Description != "Cuti diuangkan" || !one[0].Amount.Equal(fee) || !one[0].Multiplier.Equal(decimal.NewFromInt(9)) {
		t.Errorf("one type: got %+v", one)
	}

	two := leaveConversionComponents(fee, []LeaveConversion{{AttendanceTypeName: "Cuti (Berbayar)", Days: 1}, {AttendanceTypeName: "Cuti Besar", Days: 2}})
	if len(two) != 2 || two[0].Description != "Cuti diuangkan: Cuti (Berbayar)" || two[1].Description != "Cuti diuangkan: Cuti Besar" {
		t.Errorf("two types: got %+v", two)
	}
}

// A component whose description contains "utang" is a debt: left out of the
// total and posted as a receivable. Converted leave must never be one,
// whatever the attendance type is called.
func TestLeaveConversionIsNeverDebt(t *testing.T) {
	components := leaveConversionComponents(decimal.NewFromInt(50_000), []LeaveConversion{
		{AttendanceTypeName: "Cuti Pengganti Utang", Days: 1},
		{AttendanceTypeName: "Cuti (Berbayar)", Days: 2},
	})

	if got := (Salary{Components: components}).TotalWithoutDebt(); !got.Equal(decimal.NewFromInt(150_000)) {
		t.Errorf("TotalWithoutDebt = %s, want 150000: %+v", got, components)
	}
}

var december = timex.NewMonth(2026, 12)

type leaveEnv struct {
	t          *testing.T
	db         *sqlx.DB
	hris       *hris.Service
	attendance *attendance.Service
	service    *Service
	router     http.Handler
	typeID     int64
	typeName   string
	a, b       int64
}

func newLeaveEnv(t *testing.T) *leaveEnv {
	t.Helper()

	db := openJournalTestDB(t)
	env := &leaveEnv{t: t, db: db, hris: hris.NewService(db), attendance: attendance.NewService(db)}
	env.service = NewService(db, env.hris, env.attendance, payslip.Letterhead{}, JournalConfig{}, nil, bifast.Config{}, nil, EmployeeDebtConfig{})

	env.typeName = fmt.Sprintf("Cuti %s %d", t.Name(), time.Now().UnixNano())
	leave, err := env.attendance.CreateAttendanceType(context.Background(), attendance.CreateAttendanceTypeRequest{
		Name: env.typeName, PayableType: attendance.PayableTypeBenefit, HasQuota: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	env.typeID = leave.ID
	env.a, env.b = env.employee("A"), env.employee("B")

	spec, err := apicontract.LoadSpec(docs.OpenAPISpec)
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	NewHandler(env.service).RegisterRoutes(router)
	env.router = apicontract.NewChecker(t, spec, "/api/v1").Wrap(router)
	return env
}

func (e *leaveEnv) employee(name string) int64 {
	e.t.Helper()
	employee, err := e.hris.CreateEmployee(context.Background(), hris.CreateEmployeeRequest{Name: name + " " + e.t.Name(), ShiftFee: decimal.NewFromInt(50_000)})
	if err != nil {
		e.t.Fatal(err)
	}
	return employee.ID
}

func (e *leaveEnv) exec(query string, args ...any) {
	e.t.Helper()
	if _, err := e.db.Exec(query, args...); err != nil {
		e.t.Fatal(err)
	}
}

func (e *leaveEnv) setQuota(employeeID int64, days int) {
	e.t.Helper()
	if _, err := e.attendance.SetEmployeeQuota(context.Background(), attendance.SetEmployeeAttendanceQuotaRequest{EmployeeID: employeeID, AttendanceTypeID: e.typeID, RemainingQuota: days}); err != nil {
		e.t.Fatal(err)
	}
}

// credit adds a monthly credit of one day, dated at.
func (e *leaveEnv) credit(employeeID int64, at time.Time) {
	e.t.Helper()
	if _, err := e.attendance.IncrementQuotaForEmployees(context.Background(), []int64{employeeID}, e.typeID, 1, attendance.QuotaAuditReasonMonthlyAccrual); err != nil {
		e.t.Fatal(err)
	}
	e.exec(`UPDATE attendance_quota_audit_logs SET created_at = $1 WHERE id = (SELECT MAX(id) FROM attendance_quota_audit_logs WHERE employee_id = $2)`, at, employeeID)
}

func (e *leaveEnv) quota(employeeID int64) int {
	e.t.Helper()
	var days int
	if err := e.db.Get(&days, `SELECT remaining_quota FROM employee_attendance_quotas WHERE employee_id = $1 AND attendance_type_id = $2`, employeeID, e.typeID); err != nil {
		e.t.Fatal(err)
	}
	return days
}

func (e *leaveEnv) lastLog(employeeID int64) attendance.QuotaAuditLog {
	e.t.Helper()
	logs, err := e.attendance.GetEmployeeQuotaAuditLogs(context.Background(), employeeID)
	if err != nil || len(logs) == 0 {
		e.t.Fatalf("quota audit logs: %v, %v", logs, err)
	}
	latest := logs[0]
	for _, l := range logs {
		if l.ID > latest.ID {
			latest = l
		}
	}
	return latest
}

func (e *leaveEnv) do(method, path, body string) (int, string) {
	e.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("X-Email", "admin@example.com")
	req.Header.Set("X-Name", "Admin%20Contoh")
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func (e *leaveEnv) item(employeeID int64, days int) string {
	return fmt.Sprintf(`{"employeeID":%d,"attendanceTypeID":%d,"days":%d}`, employeeID, e.typeID, days)
}

func (e *leaveEnv) convert(month string, items ...string) (int, string) {
	e.t.Helper()
	return e.do("POST", "/salary/leave-conversions", fmt.Sprintf(`{"month":%q,"items":[%s]}`, month, strings.Join(items, ",")))
}

func (e *leaveEnv) mustConvert(month string, items ...string) []LeaveConversion {
	e.t.Helper()
	code, body := e.convert(month, items...)
	if code != http.StatusCreated {
		e.t.Fatalf("convert: %d %s", code, body)
	}
	var res LeaveConversions
	if err := json.Unmarshal([]byte(body), &res); err != nil {
		e.t.Fatal(err)
	}
	return res.Conversions
}

func (e *leaveEnv) month(month string) LeaveConversionsMonth {
	e.t.Helper()
	code, body := e.do("GET", "/salary/leave-conversions?month="+month, "")
	if code != http.StatusOK {
		e.t.Fatalf("list: %d %s", code, body)
	}
	var res LeaveConversionsMonth
	if err := json.Unmarshal([]byte(body), &res); err != nil {
		e.t.Fatal(err)
	}
	return res
}

func (e *leaveEnv) candidate(month string, employeeID int64) *LeaveConversionCandidate {
	e.t.Helper()
	for _, c := range e.month(month).Candidates {
		if c.EmployeeID == employeeID && c.AttendanceType.ID == e.typeID {
			return &c
		}
	}
	return nil
}

func (e *leaveEnv) wantRefusal(code int, body string, wantCode int, wantError string, wantEmployee int64) {
	e.t.Helper()
	var res struct {
		Error      string `json:"error"`
		EmployeeID int64  `json:"employeeID"`
	}
	_ = json.Unmarshal([]byte(body), &res)
	if code != wantCode || res.Error != wantError || res.EmployeeID != wantEmployee {
		e.t.Errorf("got %d %s, want %d %s of employee %d", code, body, wantCode, wantError, wantEmployee)
	}
}

func (e *leaveEnv) convertedLine(employeeID int64, month timex.Month) *Component {
	e.t.Helper()
	salary, err := e.service.GetSalary(context.Background(), "admin@example.com", employeeID, month)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, c := range salary.Components {
		if strings.HasPrefix(c.Description, "Cuti diuangkan") {
			return &c
		}
	}
	return nil
}

func TestLeaveConversionConvertibleDays(t *testing.T) {
	env := newLeaveEnv(t)
	ctx := context.Background()

	check := func(what, month string, remaining, credited, convertible int) {
		t.Helper()
		c := env.candidate(month, env.a)
		if c == nil {
			t.Fatalf("%s: no candidate", what)
		}
		if c.RemainingDays != remaining || c.CreditedAfterMonth != credited || c.ConvertibleDays != convertible {
			t.Errorf("%s: got %d remaining, %d credited, %d convertible, want %d, %d, %d", what, c.RemainingDays, c.CreditedAfterMonth, c.ConvertibleDays, remaining, credited, convertible)
		}
	}

	check("without a quota", "2026-12", 0, 0, 0)

	env.setQuota(env.a, 8)
	env.credit(env.a, time.Date(2026, 12, 31, 23, 59, 59, 0, time.Local))
	check("credit on the month's last day", "2026-12", 9, 0, 9)

	env.credit(env.a, time.Date(2027, 1, 1, 0, 0, 0, 0, time.Local))
	check("credit after the month", "2026-12", 10, 1, 9)
	check("earlier month", "2026-11", 10, 2, 8)

	// Leave taken after the month lowers what can be converted.
	day, _ := date.New(2027, 1, 4)
	if _, err := env.attendance.UpsertAttendance(ctx, attendance.UpsertAttendanceRequest{EmployeeID: env.a, Date: day, TypeID: env.typeID}); err != nil {
		t.Fatal(err)
	}
	check("leave taken after the month", "2026-12", 9, 1, 8)

	env.setQuota(env.a, 0)
	check("never below 0", "2026-12", 0, 1, 0)

	env.exec(`UPDATE employees SET is_active = FALSE WHERE id = $1`, env.a)
	if c := env.candidate("2026-12", env.a); c != nil {
		t.Errorf("inactive employee listed: %+v", c)
	}
	env.exec(`UPDATE attendance_types SET payable_type = 'none' WHERE id = $1`, env.typeID)
	if c := env.candidate("2026-12", env.b); c != nil {
		t.Errorf("unpaid leave listed: %+v", c)
	}
}

func TestLeaveConversionConvertAndCancel(t *testing.T) {
	env := newLeaveEnv(t)
	env.setQuota(env.a, 9)
	env.credit(env.a, time.Date(2027, 1, 2, 1, 0, 3, 0, time.Local))
	env.setQuota(env.b, 3)

	created := env.mustConvert("2026-12", env.item(env.b, 2), env.item(env.a, 9))
	if len(created) != 2 {
		t.Fatalf("created %+v", created)
	}
	if env.quota(env.a) != 1 || env.quota(env.b) != 1 {
		t.Errorf("quotas %d and %d, want 1 and 1", env.quota(env.a), env.quota(env.b))
	}
	if l := env.lastLog(env.a); l.Reason != attendance.QuotaAuditReasonLeaveConversion || l.PreviousQuota != 10 || l.NewQuota != 1 {
		t.Errorf("history %+v", l)
	}

	line := env.convertedLine(env.a, december)
	if line == nil || line.Description != "Cuti diuangkan" || !line.Multiplier.Equal(decimal.NewFromInt(9)) || !line.Total().Equal(decimal.NewFromInt(450_000)) {
		t.Errorf("salary line %+v", line)
	}
	if line := env.convertedLine(env.a, december.AddMonths(1)); line != nil {
		t.Errorf("line in another month: %+v", line)
	}

	var mine *LeaveConversion
	for _, c := range env.month("2026-12").Conversions {
		if c.EmployeeID == env.a {
			mine = &c
		}
	}
	if mine == nil || mine.Days != 9 || mine.CreatedByName != "Admin Contoh" || mine.SnapshotID != nil {
		t.Fatalf("conversion %+v", mine)
	}

	code, body := env.convert("2026-12", env.item(env.a, 1))
	env.wantRefusal(code, body, 409, "already_converted", env.a)

	path := fmt.Sprintf("/salary/leave-conversions/%d", mine.ID)
	if code, body := env.do("DELETE", path, ""); code != 204 || body != "" {
		t.Fatalf("cancel: %d %q", code, body)
	}
	if env.quota(env.a) != 10 {
		t.Errorf("quota after cancel %d, want 10", env.quota(env.a))
	}
	if l := env.lastLog(env.a); l.Reason != attendance.QuotaAuditReasonLeaveConversionReversal || l.PreviousQuota != 1 || l.NewQuota != 10 {
		t.Errorf("history %+v", l)
	}
	if line := env.convertedLine(env.a, december); line != nil {
		t.Errorf("line after cancel: %+v", line)
	}
	var row struct {
		Email string `db:"deleted_by_email"`
		Name  string `db:"deleted_by_name"`
		By    string `db:"created_by_email"`
	}
	if err := env.db.Get(&row, `SELECT deleted_by_email, deleted_by_name, created_by_email FROM leave_conversions WHERE id = $1 AND deleted_at IS NOT NULL`, mine.ID); err != nil || row.Email != "admin@example.com" || row.Name != "Admin Contoh" || row.By != "admin@example.com" {
		t.Errorf("cancelled record %+v, %v", row, err)
	}

	// Cancelling twice must not return the days twice.
	if code, _ := env.do("DELETE", path, ""); code != 404 {
		t.Errorf("second cancel: %d, want 404", code)
	}
	if env.quota(env.a) != 10 {
		t.Errorf("quota after second cancel %d, want 10", env.quota(env.a))
	}

	// Leave can be converted again after cancelling.
	env.mustConvert("2026-12", env.item(env.a, 4))
}

func TestLeaveConversionSavesAllOrNothing(t *testing.T) {
	env := newLeaveEnv(t)
	env.setQuota(env.a, 5)
	env.setQuota(env.b, 5)
	env.credit(env.b, time.Date(2027, 1, 2, 1, 0, 3, 0, time.Local))

	// B has 6 days, of which 5 can be converted into December.
	code, body := env.convert("2026-12", env.item(env.a, 5), env.item(env.b, 6))
	env.wantRefusal(code, body, 409, "balance_changed", env.b)

	if env.quota(env.a) != 5 || env.quota(env.b) != 6 {
		t.Errorf("quotas %d and %d, want 5 and 6", env.quota(env.a), env.quota(env.b))
	}
	if line := env.convertedLine(env.a, december); line != nil {
		t.Errorf("A converted anyway: %+v", line)
	}
}

func TestLeaveConversionSnapshotLocksMonth(t *testing.T) {
	env := newLeaveEnv(t)
	env.setQuota(env.a, 5)
	conversion := env.mustConvert("2026-12", env.item(env.a, 2))[0]

	snapshot, err := env.service.CreateSnapshot(context.Background(), "admin@example.com", CreateSnapshotRequest{EmployeeID: env.a, Month: december})
	if err != nil {
		t.Fatal(err)
	}
	if c := env.candidate("2026-12", env.a); c.SnapshotID == nil || *c.SnapshotID != snapshot.ID {
		t.Errorf("candidate snapshot %v, want %d", c.SnapshotID, snapshot.ID)
	}

	code, body := env.do("DELETE", fmt.Sprintf("/salary/leave-conversions/%d", conversion.ID), "")
	env.wantRefusal(code, body, 409, "snapshot_exists", env.a)
	code, body = env.convert("2026-12", env.item(env.a, 1))
	env.wantRefusal(code, body, 409, "snapshot_exists", env.a)
	if env.quota(env.a) != 3 {
		t.Errorf("quota %d, want 3", env.quota(env.a))
	}

	// Deleting the snapshot unlocks the month.
	if err := env.service.DeleteSnapshot(context.Background(), snapshot.ID); err != nil {
		t.Fatal(err)
	}
	if code, body := env.do("DELETE", fmt.Sprintf("/salary/leave-conversions/%d", conversion.ID), ""); code != 204 {
		t.Errorf("cancel after deleting the snapshot: %d %s", code, body)
	}
}

func TestLeaveConversionValidation(t *testing.T) {
	env := newLeaveEnv(t)
	env.setQuota(env.a, 5)
	next := timex.MonthOf(time.Now()).AddMonths(1).String()

	for name, tt := range map[string]struct {
		month string
		items []string
	}{
		"no items":         {"2026-12", nil},
		"zero days":        {"2026-12", []string{env.item(env.a, 0)}},
		"negative days":    {"2026-12", []string{env.item(env.a, -1)}},
		"duplicate":        {"2026-12", []string{env.item(env.a, 1), env.item(env.a, 1)}},
		"future month":     {next, []string{env.item(env.a, 1)}},
		"no such type":     {"2026-12", []string{fmt.Sprintf(`{"employeeID":%d,"attendanceTypeID":999999999,"days":1}`, env.a)}},
		"no such employee": {"2026-12", []string{env.item(999999999, 1)}},
	} {
		if code, body := env.convert(tt.month, tt.items...); code != 400 {
			t.Errorf("%s: %d %s, want 400", name, code, body)
		}
	}
	if code, _ := env.do("GET", "/salary/leave-conversions?month="+next, ""); code != 400 {
		t.Errorf("list future month: %d, want 400", code)
	}
	if env.quota(env.a) != 5 {
		t.Errorf("quota %d, want 5", env.quota(env.a))
	}

	env.exec(`UPDATE employees SET is_active = FALSE WHERE id = $1`, env.a)
	if code, _ := env.convert("2026-12", env.item(env.a, 1)); code != 400 {
		t.Errorf("inactive employee: %d, want 400", code)
	}
}

// Converting, cancelling and snapshotting at the same moment must never
// deduct days that the snapshot doesn't pay.
func TestLeaveConversionAndSnapshotRace(t *testing.T) {
	env := newLeaveEnv(t)

	for i := range 25 {
		month := timex.NewMonth(2020+i/12, 1+i%12)
		env.setQuota(env.a, 3)

		var wg sync.WaitGroup
		var code int
		var snapshot Snapshot
		var snapshotErr error
		wg.Go(func() { code, _ = env.convert(month.String(), env.item(env.a, 3)) })
		wg.Go(func() {
			snapshot, snapshotErr = env.service.CreateSnapshot(context.Background(), "admin@example.com", CreateSnapshotRequest{EmployeeID: env.a, Month: month})
		})
		wg.Wait()

		if snapshotErr != nil {
			t.Fatalf("%s: snapshot: %v", month, snapshotErr)
		}
		paid := false
		for _, c := range snapshot.Salary.Components {
			paid = paid || c.Description == "Cuti diuangkan"
		}
		if converted := code == http.StatusCreated; converted != paid || (env.quota(env.a) == 0) != paid {
			t.Fatalf("%s: convert answered %d, quota %d, paid in the snapshot: %t", month, code, env.quota(env.a), paid)
		}
	}
}

// A snapshot's salary pays the conversions it is compared with, not ones read
// on the way: a conversion made and cancelled meanwhile must not be paid.
func TestLeaveConversionSalaryPaysTheGivenConversions(t *testing.T) {
	env := newLeaveEnv(t)
	env.setQuota(env.a, 4)
	env.mustConvert("2026-12", env.item(env.a, 2))

	salary, err := env.service.getSalary(context.Background(), "admin@example.com", env.a, december, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range salary.Components {
		if c.Description == leaveConversionDescription {
			t.Errorf("pays a conversion it wasn't given: %+v", c)
		}
	}
	if env.convertedLine(env.a, december) == nil {
		t.Error("GetSalary doesn't pay the month's conversion")
	}
}

// Two admins converting the same leave at once deduct it once.
func TestLeaveConversionTwiceAtOnce(t *testing.T) {
	env := newLeaveEnv(t)
	env.setQuota(env.a, 4)

	codes := make([]int, 4)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Go(func() { codes[i], _ = env.convert("2026-12", env.item(env.a, 2)) })
	}
	wg.Wait()

	created := 0
	for _, code := range codes {
		if code == http.StatusCreated {
			created++
		}
	}
	if created != 1 || env.quota(env.a) != 2 {
		t.Errorf("%d created (%v), quota %d; want 1 created, quota 2", created, codes, env.quota(env.a))
	}
}
