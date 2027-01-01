package server

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/postgres"
	_ "github.com/golang-migrate/migrate/v4/source/file"
	"github.com/jmoiron/sqlx"
	"github.com/shopspring/decimal"

	"github.com/turfaa/apotek-hris/docs"
	"github.com/turfaa/apotek-hris/internal/apicontract"
	"github.com/turfaa/apotek-hris/internal/salary"
	"github.com/turfaa/apotek-hris/internal/salary/payslip"
	"github.com/turfaa/apotek-hris/pkg/database"
	bifast "github.com/turfaa/ocbc-bifast-generator"
)

// openTestDB connects to the migrated database of HRIS_TEST_POSTGRES_URL,
// skipping the test when it isn't set.
func openTestDB(t *testing.T) *sqlx.DB {
	t.Helper()
	dbURL := os.Getenv("HRIS_TEST_POSTGRES_URL")
	if dbURL == "" {
		t.Skip("HRIS_TEST_POSTGRES_URL is not set")
	}
	m, err := migrate.New("file://../../migrations", dbURL)
	if err != nil {
		t.Fatalf("migrate.New: %v", err)
	}
	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("migrate up: %v", err)
	}

	rest := strings.TrimPrefix(dbURL, "postgres://")
	userinfo, rest, _ := strings.Cut(rest, "@")
	user, password, _ := strings.Cut(userinfo, ":")
	hostport, rest, _ := strings.Cut(rest, "/")
	host, portStr, _ := strings.Cut(hostport, ":")
	dbName, query, _ := strings.Cut(rest, "?")
	port, _ := strconv.Atoi(portStr)
	db, err := database.NewPostgresConnection(context.Background(), database.Config{
		Host: host, Port: port, User: user, Password: password, DBName: dbName, SSLMode: strings.TrimPrefix(query, "sslmode="),
	})
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

type contractClient struct {
	t       *testing.T
	handler http.Handler
}

// do sends a request and decodes the answer into a JSON value. Every request
// and response is checked against the spec by the Checker around handler.
func (c *contractClient) do(method, path string, body any, header map[string]string, wantStatus int) any {
	c.t.Helper()
	var reader *bytes.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			c.t.Fatal(err)
		}
		reader = bytes.NewReader(data)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("X-Email", "admin@example.com")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	c.handler.ServeHTTP(rec, req)
	if rec.Code != wantStatus {
		c.t.Fatalf("%s %s: status %d, want %d: %s", method, path, rec.Code, wantStatus, rec.Body.String())
	}
	if !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		return nil
	}
	var out any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		c.t.Fatalf("%s %s: %v", method, path, err)
	}
	return out
}

func obj(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("not an object: %v", v)
	}
	return m
}

func list(t *testing.T, v any) []any {
	t.Helper()
	l, ok := v.([]any)
	if !ok {
		t.Fatalf("not a list: %v", v)
	}
	return l
}

func id(t *testing.T, v any) int64 {
	t.Helper()
	f, ok := obj(t, v)["id"].(float64)
	if !ok {
		t.Fatalf("no id: %v", v)
	}
	return int64(f)
}

// find returns the object of a list whose key has value.
func find(t *testing.T, items any, key string, value any) map[string]any {
	t.Helper()
	for _, it := range list(t, items) {
		m := obj(t, it)
		if fmt.Sprint(m[key]) == fmt.Sprint(value) {
			return m
		}
	}
	t.Fatalf("no %s=%v in %v", key, value, items)
	return nil
}

// readBack checks that every field sent was saved: the record read back
// has each with the same value. Decimals compare by value.
func readBack(t *testing.T, what string, sent map[string]any, got map[string]any) {
	t.Helper()
	for k, want := range sent {
		have, ok := got[k]
		if !ok {
			t.Errorf("%s: field %q sent, but not read back: %v", what, k, got)
			continue
		}
		if ws, ok := want.(string); ok {
			if hs, ok := have.(string); ok {
				wd, err1 := decimal.NewFromString(ws)
				hd, err2 := decimal.NewFromString(hs)
				if err1 == nil && err2 == nil && wd.Equal(hd) {
					continue
				}
			}
		}
		if fmt.Sprint(have) != fmt.Sprint(want) {
			t.Errorf("%s: field %q sent as %v, read back as %v", what, k, want, have)
		}
	}
}

// TestWritesFollowSpec drives the write endpoints apotek-mcp calls through
// the real router on a database, with every field the spec names, and
// reads each record back: a field the handler ignores (as attendanceTypeID
// was) fails here. Every request and response is checked against the spec.
func TestWritesFollowSpec(t *testing.T) {
	db := openTestDB(t)
	spec, err := apicontract.LoadSpec(docs.OpenAPISpec)
	if err != nil {
		t.Fatal(err)
	}
	checker := apicontract.NewChecker(t, spec, "")
	s := New(Config{}, payslip.Letterhead{}, salary.JournalConfig{}, nil, bifast.Config{}, EDSalesConfig{}, salary.EmployeeDebtConfig{}, db)
	c := &contractClient{t: t, handler: checker.Wrap(s.Router())}

	suffix := strconv.Itoa(rand.IntN(1_000_000_000))
	month := fmt.Sprintf("20%02d-%02d", 40+rand.IntN(50), 1+rand.IntN(12))
	day := month + "-15"

	// Employees.
	newEmployee := map[string]any{"name": "Contoh Karyawan " + suffix, "shiftFee": "12500", "showInAttendances": true, "isActive": true,
		"email": "karyawan.contoh@example.com"}
	emp := id(t, c.do("POST", "/api/v1/employees", newEmployee, nil, 200))
	empPath := strconv.FormatInt(emp, 10)
	readBack(t, "new employee", newEmployee, obj(t, c.do("GET", "/api/v1/employees/"+empPath, nil, nil, 200)))
	update := map[string]any{"name": "Contoh Karyawan Baru " + suffix, "shiftFee": "13500", "showInAttendances": false, "isActive": true, "email": "karyawan.baru@example.com",
		"vmedisSalesmanName": "Sales " + suffix, "vmedisCashierUsername": "kasir" + suffix}
	c.do("PUT", "/api/v1/employees/"+empPath, update, nil, 200)
	readBack(t, "updated employee", update, obj(t, c.do("GET", "/api/v1/employees/"+empPath, nil, nil, 200)))
	find(t, c.do("GET", "/api/v1/employees", nil, nil, 200), "id", emp)

	// An update without the email keeps it, an empty one removes it, and an
	// invalid one is refused.
	putEmail := func(email any, want int) {
		body := map[string]any{"name": update["name"], "shiftFee": update["shiftFee"]}
		if email != nil {
			body["email"] = email
		}
		c.do("PUT", "/api/v1/employees/"+empPath, body, nil, want)
	}
	getEmail := func() any { return obj(t, c.do("GET", "/api/v1/employees/"+empPath, nil, nil, 200))["email"] }
	putEmail(nil, 200)
	putEmail("bukan email", 400)
	if got := getEmail(); got != update["email"] {
		t.Errorf("email = %v, want it kept", got)
	}
	putEmail("\t spasi@example.com ", 200)
	if got := getEmail(); got != "spasi@example.com" {
		t.Errorf("email = %v, want it trimmed", got)
	}
	putEmail("", 200)
	if got := getEmail(); got != nil {
		t.Errorf("email = %v, want null", got)
	}

	// Work types and logs.
	workType := map[string]any{"name": "Cek Contoh " + suffix, "outcomeUnit": "kali", "multiplier": "2.5", "notes": "Catatan contoh"}
	wt := id(t, c.do("POST", "/api/v1/work-types", workType, nil, 200))
	readBack(t, "work type", workType, find(t, c.do("GET", "/api/v1/work-types", nil, nil, 200), "id", wt))
	workLog := map[string]any{"employeeID": emp, "patientName": "Pasien Contoh", "units": []any{map[string]any{"workTypeID": wt, "workOutcome": "3"}}}
	wl := id(t, c.do("POST", "/api/v1/work-logs", workLog, nil, 200))
	today := time.Now().Format(time.DateOnly)
	logs := c.do("GET", "/api/v1/work-logs?employeeID="+empPath+"&date="+today, nil, nil, 200)
	gotLog := find(t, logs, "id", wl)
	readBack(t, "work log", map[string]any{"patientName": "Pasien Contoh"}, gotLog)
	if e := obj(t, gotLog["employee"]); fmt.Sprint(e["id"]) != fmt.Sprint(emp) {
		t.Errorf("work log employee %v, want %d", e["id"], emp)
	}
	unit := obj(t, list(t, gotLog["units"])[0])
	readBack(t, "work log unit", map[string]any{"workOutcome": "3"}, unit)
	if w := obj(t, unit["workType"]); fmt.Sprint(w["id"]) != fmt.Sprint(wt) {
		t.Errorf("work log unit type %v, want %d", w["id"], wt)
	}
	c.do("GET", "/api/v1/work-logs?employeeID="+empPath+"&from="+today+"&to="+today+"&page=1&pageSize=10", nil, nil, 200)
	c.do("DELETE", fmt.Sprintf("/api/v1/work-logs/%d", wl), nil, map[string]string{"X-Employee-ID": empPath}, 200)
	var deletedBy int64
	if err := db.Get(&deletedBy, "SELECT deleted_by FROM work_logs WHERE id = $1", wl); err != nil || deletedBy != emp {
		t.Errorf("work log deleted by %d (%v), want %d", deletedBy, err, emp)
	}

	// Attendance types, quotas and attendances.
	attType := map[string]any{"name": "Izin Contoh " + suffix, "payableType": "benefit", "hasQuota": false}
	at := id(t, c.do("POST", "/api/v1/attendances/types", attType, nil, 200))
	atPath := strconv.FormatInt(at, 10)
	readBack(t, "attendance type", attType, find(t, c.do("GET", "/api/v1/attendances/types", nil, nil, 200), "id", at))
	c.do("POST", "/api/v1/attendances/types/"+atPath+"/enable-quota", nil, nil, 200)
	readBack(t, "quota enabled", map[string]any{"hasQuota": true}, find(t, c.do("GET", "/api/v1/attendances/types", nil, nil, 200), "id", at))
	quota := map[string]any{"remainingQuota": 7}
	c.do("PUT", "/api/v1/attendances/quotas/"+empPath+"/"+atPath, quota, nil, 200)
	gotQuota := obj(t, list(t, c.do("GET", "/api/v1/attendances/quotas/"+empPath, nil, nil, 200))[0])
	readBack(t, "quota", quota, gotQuota)
	if ty := obj(t, gotQuota["attendanceType"]); fmt.Sprint(ty["id"]) != fmt.Sprint(at) {
		t.Errorf("quota type %v, want %d", ty["id"], at)
	}
	c.do("GET", "/api/v1/attendances/quotas", nil, nil, 200)
	c.do("GET", "/api/v1/attendances/quotas/audit-logs", nil, nil, 200)
	c.do("GET", "/api/v1/attendances/quotas/audit-logs/"+empPath, nil, nil, 200)

	working := id(t, c.do("POST", "/api/v1/attendances/types", map[string]any{"name": "Masuk Contoh " + suffix, "payableType": "working"}, nil, 200))
	c.do("PUT", "/api/v1/attendances/"+empPath+"/"+day, map[string]any{"typeID": working, "overtimeHours": "1.5"}, nil, 200)
	month1 := obj(t, c.do("GET", "/api/v1/attendances?month="+month, nil, nil, 200))
	gotDay := find(t, month1["dailyAttendances"], "date", day)
	gotAtt := find(t, gotDay["attendances"], "employeeID", emp)
	readBack(t, "attendance", map[string]any{"overtimeHours": "1.5"}, gotAtt)
	if ty := obj(t, gotAtt["type"]); fmt.Sprint(ty["id"]) != fmt.Sprint(working) {
		t.Errorf("attendance type %v, want %d (typeID ignored?)", ty["id"], working)
	}

	// Salary components and extra infos.
	component := map[string]any{"description": "Gaji pokok contoh", "amount": "1000", "multiplier": "3"}
	sc := id(t, c.do("POST", "/api/v1/salary/"+empPath+"/static-components", component, nil, 200))
	readBack(t, "static component", component, find(t, c.do("GET", "/api/v1/salary/"+empPath+"/static-components", nil, nil, 200), "id", sc))
	additional := map[string]any{"description": "Bonus contoh", "amount": "500", "multiplier": "2"}
	ac := id(t, c.do("POST", "/api/v1/salary/"+month+"/"+empPath+"/additional-components", additional, nil, 200))
	readBack(t, "additional component", additional, find(t, c.do("GET", "/api/v1/salary/"+month+"/"+empPath+"/additional-components", nil, nil, 200), "id", ac))
	bulk := map[string]any{"description": "Bonus bersama contoh", "amount": "250", "multiplier": "1"}
	created := list(t, c.do("POST", "/api/v1/salary/"+month+"/additional-components/bulk", map[string]any{"employeeIDs": []any{emp}, "component": bulk}, nil, 200))
	readBack(t, "bulk component", bulk, find(t, c.do("GET", "/api/v1/salary/"+month+"/"+empPath+"/additional-components", nil, nil, 200), "id", id(t, created[0])))
	extra := map[string]any{"title": "Catatan", "description": "Isi catatan contoh"}
	ei := id(t, c.do("POST", "/api/v1/salary/"+month+"/"+empPath+"/extra-infos", extra, nil, 200))
	readBack(t, "extra info", extra, find(t, c.do("GET", "/api/v1/salary/"+month+"/"+empPath+"/extra-infos", nil, nil, 200), "id", ei))
	c.do("GET", "/api/v1/salary/"+month+"/"+empPath, nil, nil, 200)

	// Snapshots.
	snapshot := map[string]any{"employeeID": emp, "month": month}
	sn := id(t, c.do("POST", "/api/v1/salary/snapshots", snapshot, nil, 200))
	snPath := strconv.FormatInt(sn, 10)
	readBack(t, "snapshot", snapshot, obj(t, c.do("GET", "/api/v1/salary/snapshots/"+snPath, nil, nil, 200)))
	find(t, c.do("GET", "/api/v1/salary/snapshots?employeeID="+empPath+"&month="+month, nil, nil, 200), "id", sn)
	c.do("DELETE", "/api/v1/salary/snapshots/"+snPath, nil, nil, 200)

	// Bank accounts.
	participant := obj(t, list(t, c.do("GET", "/api/v1/salary/bifast/participants", nil, nil, 200))[0])
	account := map[string]any{"bankBIC": participant["bic"], "accountNumber": "1234567890", "accountName": "PENERIMA CONTOH"}
	c.do("PUT", "/api/v1/salary/bank-accounts/"+empPath, account, nil, 200)
	readBack(t, "bank account", account, obj(t, c.do("GET", "/api/v1/salary/bank-accounts/"+empPath, nil, nil, 200)))
	find(t, c.do("GET", "/api/v1/salary/bank-accounts", nil, nil, 200), "employeeID", emp)
	c.do("DELETE", "/api/v1/salary/bank-accounts/"+empPath, nil, nil, 200)
	c.do("GET", "/api/v1/salary/bank-accounts/"+empPath, nil, nil, 404)

	// Deletes.
	c.do("DELETE", fmt.Sprintf("/api/v1/salary/%s/extra-infos/%d", month+"/"+empPath, ei), nil, nil, 200)
	c.do("DELETE", fmt.Sprintf("/api/v1/salary/%s/additional-components/%d", month+"/"+empPath, ac), nil, nil, 200)
	c.do("DELETE", fmt.Sprintf("/api/v1/salary/%s/static-components/%d", empPath, sc), nil, nil, 200)
	for _, path := range []string{"/api/v1/salary/" + month + "/" + empPath + "/extra-infos", "/api/v1/salary/" + month + "/" + empPath + "/additional-components", "/api/v1/salary/" + empPath + "/static-components"} {
		for _, it := range list(t, c.do("GET", path, nil, nil, 200)) {
			if i := obj(t, it)["id"]; fmt.Sprint(i) == fmt.Sprint(ei) && strings.Contains(path, "extra") || fmt.Sprint(i) == fmt.Sprint(ac) && strings.Contains(path, "additional") || fmt.Sprint(i) == fmt.Sprint(sc) && strings.Contains(path, "static") {
				t.Errorf("%s still has %v after deleting it", path, i)
			}
		}
	}

	// Refusals answer as the spec says.
	c.do("GET", "/api/v1/employees/999999999", nil, nil, 404)
	c.do("DELETE", fmt.Sprintf("/api/v1/work-logs/%d", wl), nil, nil, 400)
	c.do("POST", "/api/v1/employees", map[string]any{"name": ""}, nil, 400)

	// Every HRIS write apotek-mcp uses that needs no other service ran.
	for _, op := range []string{
		"POST /api/v1/employees", "PUT /api/v1/employees/{employeeID}",
		"POST /api/v1/work-types", "POST /api/v1/work-logs", "DELETE /api/v1/work-logs/{workLogID}",
		"POST /api/v1/attendances/types", "POST /api/v1/attendances/types/{typeID}/enable-quota",
		"PUT /api/v1/attendances/quotas/{employeeID}/{typeID}", "PUT /api/v1/attendances/{employeeID}/{date}",
		"POST /api/v1/salary/{employeeID}/static-components", "POST /api/v1/salary/{month}/{employeeID}/additional-components",
		"POST /api/v1/salary/{month}/additional-components/bulk", "POST /api/v1/salary/{month}/{employeeID}/extra-infos",
		"POST /api/v1/salary/snapshots", "DELETE /api/v1/salary/snapshots/{id}",
		"PUT /api/v1/salary/bank-accounts/{employeeID}", "DELETE /api/v1/salary/bank-accounts/{employeeID}",
		"DELETE /api/v1/salary/{employeeID}/static-components/{id}", "DELETE /api/v1/salary/{month}/{employeeID}/additional-components/{id}",
		"DELETE /api/v1/salary/{month}/{employeeID}/extra-infos/{id}",
	} {
		if !slices.Contains(checker.Seen(), op) {
			t.Errorf("%s was never requested", op)
		}
	}
}
