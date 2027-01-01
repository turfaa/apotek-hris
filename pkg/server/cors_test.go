package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/turfaa/apotek-hris/internal/salary"
	"github.com/turfaa/apotek-hris/internal/salary/payslip"
	bifast "github.com/turfaa/ocbc-bifast-generator"
)

func TestCORSAllowsOnlyTheDashboard(t *testing.T) {
	router := New(Config{}, payslip.Letterhead{}, salary.JournalConfig{}, nil, bifast.Config{}, EDSalesConfig{}, salary.EmployeeDebtConfig{}, nil).Router()

	tests := []struct {
		name   string
		origin string
		want   string
	}{
		{name: "dashboard", origin: "https://auliafarma.co.id", want: "https://auliafarma.co.id"},
		{name: "other site", origin: "https://example.com", want: ""},
		{name: "dashboard over http", origin: "http://auliafarma.co.id", want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, method := range []string{http.MethodGet, http.MethodOptions} {
				req := httptest.NewRequest(method, "/docs/openapi.yaml", nil)
				req.Header.Set("Origin", tt.origin)
				if method == http.MethodOptions {
					req.Header.Set("Access-Control-Request-Method", http.MethodGet)
				}
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)

				if got := rec.Header().Get("Access-Control-Allow-Origin"); got != tt.want {
					t.Errorf("%s: Access-Control-Allow-Origin = %q, want %q", method, got, tt.want)
				}
				if tt.want == "" && rec.Header().Get("Access-Control-Allow-Credentials") != "" {
					t.Errorf("%s: Access-Control-Allow-Credentials set for %s", method, tt.origin)
				}
			}
		})
	}
}
