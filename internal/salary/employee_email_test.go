package salary

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	bifast "github.com/turfaa/ocbc-bifast-generator"
)

// Invalid addresses are refused before touching the database.
func TestPutEmployeeEmailValidation(t *testing.T) {
	r := chi.NewRouter()
	NewHandler(&Service{}).RegisterRoutes(r)

	bodies := []string{
		`{"email":""}`,
		`{"email":"   "}`,
		`{"email":"bukan email"}`,
		`{"email":"a@example"}`,
		`{"email":"a@example.com, b@example.com"}`,
		`{"email":"` + strings.Repeat("a", 100) + `@example.com"}`,
		`not json`,
	}
	for _, body := range bodies {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/salary/employee-emails/1", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("PUT %s = %d, want 400 (%s)", body, rec.Code, rec.Body.String())
		}
	}
}

func TestEmployeeEmailCRUD(t *testing.T) {
	env := newBIFASTTestEnv(t)
	ctx := context.Background()
	id := env.employees["A"]

	if _, err := env.service.GetEmployeeEmail(ctx, id); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("get before put: err = %v", err)
	}
	for _, address := range []string{" Ani@example.com ", "ani.baru@example.com"} {
		if _, err := env.service.PutEmployeeEmail(ctx, id, PutEmployeeEmailRequest{Email: address}); err != nil {
			t.Fatal(err)
		}
		if got, err := env.service.GetEmployeeEmail(ctx, id); err != nil || got.Email != strings.TrimSpace(address) {
			t.Errorf("email = %+v, %v", got, err)
		}
	}
	if _, err := env.service.PutEmployeeEmail(ctx, 1<<50, PutEmployeeEmailRequest{Email: "x@example.com"}); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("unknown employee: err = %v", err)
	}
	if err := env.service.DeleteEmployeeEmail(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := env.service.DeleteEmployeeEmail(ctx, id); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("second delete: err = %v", err)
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
			if _, err := env.service.PutEmployeeEmail(ctx, env.employees[key], PutEmployeeEmailRequest{Email: emails[key]}); err != nil {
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
