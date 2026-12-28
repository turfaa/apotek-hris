package edsale

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/turfaa/apotek-hris/pkg/vmedisproxy"
)

// recordingSaleLines records the searches it gets and finds no lines on the
// page asked for, out of 230.
type recordingSaleLines struct {
	SaleLines
	requests []vmedisproxy.SearchSaleLinesRequest
}

func (f *recordingSaleLines) SearchSaleLines(_ context.Context, _ string, req vmedisproxy.SearchSaleLinesRequest) ([]vmedisproxy.SaleLine, int, error) {
	f.requests = append(f.requests, req)
	return nil, 230, nil
}

// The dashboard sends no limit and must keep getting the first 50; others can
// page through the rest, and total says how many there are.
func TestSearchCandidatesPaging(t *testing.T) {
	saleLines := &recordingSaleLines{}
	h := NewHandler(&Service{rate: decimal.NewFromInt(0), saleLines: saleLines})

	for _, tc := range []struct {
		query         string
		code          int
		limit, offset int
	}{
		{"", http.StatusOK, 50, 0},
		{"&limit=200&offset=200", http.StatusOK, 200, 200},
		{"&limit=0", http.StatusBadRequest, 0, 0},
		{"&limit=201", http.StatusBadRequest, 0, 0},
		{"&offset=-1", http.StatusBadRequest, 0, 0},
		{"&offset=x", http.StatusBadRequest, 0, 0},
	} {
		saleLines.requests = nil
		rec := httptest.NewRecorder()
		h.SearchCandidates(rec, httptest.NewRequest(http.MethodGet, "/ed-sales/candidates?from=2026-12-01&until=2026-12-31"+tc.query, nil))
		if rec.Code != tc.code {
			t.Errorf("%q: got code %d, want %d: %s", tc.query, rec.Code, tc.code, rec.Body)
			continue
		}
		if tc.code != http.StatusOK {
			if len(saleLines.requests) != 0 {
				t.Errorf("%q: searched anyway", tc.query)
			}
			continue
		}
		if got := saleLines.requests[0]; got.Limit != tc.limit || got.Offset != tc.offset {
			t.Errorf("%q: got limit %d offset %d, want %d and %d", tc.query, got.Limit, got.Offset, tc.limit, tc.offset)
		}
		var res CandidatesResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || res.Total != 230 {
			t.Errorf("%q: got total %d, %v, want 230", tc.query, res.Total, err)
		}
	}
}
