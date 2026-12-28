package hris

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
	"github.com/turfaa/apotek-hris/pkg/database"
)

func TestParseWorkLogPage(t *testing.T) {
	tests := []struct {
		query   string
		want    *PageRequest
		wantErr bool
	}{
		{query: "", want: nil},
		{query: "from=2026-12-01", want: nil},
		{query: "page=2", want: &PageRequest{Number: 2, Size: DefaultWorkLogPageSize}},
		{query: "pageSize=10", want: &PageRequest{Number: 1, Size: 10}},
		{query: "page=3&pageSize=200", want: &PageRequest{Number: 3, Size: 200}},
		{query: "page=0", wantErr: true},
		{query: "page=x", wantErr: true},
		{query: "pageSize=0", wantErr: true},
		{query: "pageSize=201", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.query, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/?"+tt.query, nil)
			got, err := parseWorkLogPage(r)
			if tt.wantErr != (err != nil) {
				t.Fatalf("parseWorkLogPage() error = %v, want error: %v", err, tt.wantErr)
			}
			if (got == nil) != (tt.want == nil) || (got != nil && *got != *tt.want) {
				t.Fatalf("parseWorkLogPage() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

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

// legacyWorkLogsBetween is GET /work-logs's query before employeeID and paging
// were added, to check that calls without them still return the same.
func legacyWorkLogsBetween(ctx context.Context, d *DB, startDate, endDate time.Time) ([]WorkLog, error) {
	query := d.db.Rebind(`
	SELECT
		wl.id, wl.patient_name, wl.created_at, wl.deleted_at, wl.deleted_by,
		e.id AS "employee.id",
		e.name AS "employee.name",
		e.shift_fee AS "employee.shift_fee",
		e.created_at AS "employee.created_at",
		e.updated_at AS "employee.updated_at"
	FROM work_logs wl
	JOIN employees e ON wl.employee_id = e.id
	WHERE wl.deleted_at IS NULL
	AND wl.created_at BETWEEN ? AND ?`)

	var workLogs []WorkLog
	if err := d.db.SelectContext(ctx, &workLogs, query, startDate, endDate); err != nil {
		return nil, err
	}
	if len(workLogs) == 0 {
		return nil, nil
	}

	ids := make([]int64, len(workLogs))
	for i, wl := range workLogs {
		ids[i] = wl.ID
	}
	units, err := d.GetWorkLogUnitsByWorkLogIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range workLogs {
		workLogs[i].Units = units[workLogs[i].ID]
	}
	return workLogs, nil
}

func TestGetWorkLogsFilters(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	service := NewService(db)

	suffix := strconv.FormatUint(rand.Uint64(), 36)
	workType, err := service.CreateWorkType(ctx, CreateWorkTypeRequest{Name: "Test " + suffix, Multiplier: decimal.NewFromInt(1)})
	if err != nil {
		t.Fatalf("CreateWorkType: %v", err)
	}
	var employees [2]Employee
	for i := range employees {
		employees[i], err = service.CreateEmployee(ctx, CreateEmployeeRequest{Name: fmt.Sprintf("Pegawai %d %s", i, suffix), ShiftFee: decimal.NewFromInt(1)})
		if err != nil {
			t.Fatalf("CreateEmployee: %v", err)
		}
	}

	// Employee 0 gets 5 work logs, employee 1 gets 2, one of them deleted.
	var created []WorkLog
	for i, employee := range []int{0, 0, 0, 0, 0, 1, 1} {
		wl, err := service.CreateWorkLog(ctx, CreateWorkLogRequest{
			EmployeeID:  employees[employee].ID,
			PatientName: fmt.Sprintf("Pasien %d", i),
			Units:       []CreateWorkLogUnitRequest{{WorkTypeID: workType.ID, WorkOutcome: "1"}},
		})
		if err != nil {
			t.Fatalf("CreateWorkLog: %v", err)
		}
		created = append(created, wl)
	}
	if err := service.DeleteWorkLog(ctx, created[6].ID, employees[1].ID); err != nil {
		t.Fatalf("DeleteWorkLog: %v", err)
	}

	mux := chi.NewRouter()
	NewHandler(service).RegisterRoutes(mux)
	spec, err := apicontract.LoadSpec(docs.OpenAPISpec)
	if err != nil {
		t.Fatal(err)
	}
	router := apicontract.NewChecker(t, spec, "/api/v1").Wrap(mux)
	get := func(t *testing.T, query string) ([]WorkLog, http.Header) {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/work-logs/?"+query, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /work-logs?%s = %d: %s", query, rec.Code, rec.Body)
		}
		var got []WorkLog
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return got, rec.Header()
	}
	ids := func(wls []WorkLog) []int64 {
		out := make([]int64, len(wls))
		for i, wl := range wls {
			out[i] = wl.ID
		}
		return out
	}
	today := time.Now().Format(time.DateOnly)

	t.Run("without new parameters, same as before", func(t *testing.T) {
		for _, query := range []string{"", "date=" + today, "from=" + today, "from=" + today + "&to=" + today} {
			got, header := get(t, query)
			if header.Get(headerTotalCount) != "" {
				t.Errorf("%q: unexpected %s header", query, headerTotalCount)
			}

			start, end := time.Now(), time.Now()
			start = time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.Local)
			end = start.AddDate(0, 0, 1).Add(-time.Nanosecond)
			want, err := legacyWorkLogsBetween(ctx, New(db), start, end)
			if err != nil {
				t.Fatalf("legacy query: %v", err)
			}
			wantJSON, _ := json.Marshal(want)
			gotJSON, _ := json.Marshal(got)
			if string(wantJSON) != string(gotJSON) {
				t.Errorf("%q: response differs from the old query\n got %s\nwant %s", query, gotJSON, wantJSON)
			}
		}
	})

	t.Run("employeeID without paging returns all of theirs", func(t *testing.T) {
		got, header := get(t, fmt.Sprintf("employeeID=%d", employees[1].ID))
		if fmt.Sprint(ids(got)) != fmt.Sprint([]int64{created[5].ID}) {
			t.Errorf("ids = %v, want [%d]", ids(got), created[5].ID)
		}
		if header.Get(headerTotalCount) != "" {
			t.Errorf("unexpected %s header", headerTotalCount)
		}
		if len(got[0].Units) != 1 {
			t.Errorf("units = %d, want 1", len(got[0].Units))
		}
	})

	t.Run("paged, newest first, with the total", func(t *testing.T) {
		page1, header := get(t, fmt.Sprintf("employeeID=%d&pageSize=2", employees[0].ID))
		if header.Get(headerTotalCount) != "5" {
			t.Errorf("%s = %q, want 5", headerTotalCount, header.Get(headerTotalCount))
		}
		if fmt.Sprint(ids(page1)) != fmt.Sprint([]int64{created[4].ID, created[3].ID}) {
			t.Errorf("page 1 = %v", ids(page1))
		}

		page3, header := get(t, fmt.Sprintf("employeeID=%d&pageSize=2&page=3", employees[0].ID))
		if header.Get(headerTotalCount) != "5" || fmt.Sprint(ids(page3)) != fmt.Sprint([]int64{created[0].ID}) {
			t.Errorf("page 3 = %v, total %q", ids(page3), header.Get(headerTotalCount))
		}

		page4, header := get(t, fmt.Sprintf("employeeID=%d&pageSize=2&page=4", employees[0].ID))
		if len(page4) != 0 || header.Get(headerTotalCount) != "5" {
			t.Errorf("page 4 = %v, total %q", ids(page4), header.Get(headerTotalCount))
		}
	})

	t.Run("invalid parameters", func(t *testing.T) {
		for _, query := range []string{"employeeID=x", "page=0", "pageSize=500"} {
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/work-logs/?"+query, nil))
			if rec.Code != http.StatusBadRequest {
				t.Errorf("GET /work-logs?%s = %d, want 400", query, rec.Code)
			}
		}
	})
}
