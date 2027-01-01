package vmedisproxy

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestCreateJournalEntry(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/vmedis/journal-entries" ||
			r.Header.Get("Idempotency-Key") != "hris-snapshot-1-salary-0" || r.Header.Get("X-Email") != "admin@example.com" ||
			!strings.Contains(string(body), `"amount":"3200000"`) {
			t.Errorf("got %s %s %v %s", r.Method, r.URL, r.Header, body)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"voucherNo":"JRLM2610310001","vmedisId":1000001,"replayed":false}`))
	}))
	defer srv.Close()

	c := New(Config{BaseURL: srv.URL + "/api/"})
	got, err := c.CreateJournalEntry(context.Background(), "hris-snapshot-1-salary-0", "admin@example.com", CreateJournalEntryRequest{Date: "2026-10-31", Amount: "3200000"})
	if err != nil {
		t.Fatalf("CreateJournalEntry: %v", err)
	}
	if got != (CreatedJournalEntry{VoucherNo: "JRLM2610310001", VmedisID: 1000001}) {
		t.Errorf("got %+v", got)
	}
}

func TestCreateJournalEntry_Errors(t *testing.T) {
	for name, tc := range map[string]struct {
		status       int
		body         string
		outcomeKnown bool
	}{
		"bad request":      {400, `{"error":"nominal harus lebih dari 0"}`, true},
		"forbidden":        {403, `{"error":"unauthorized"}`, true},
		"in progress":      {409, `{"error":"sedang diproses"}`, true},
		"vmedis rejected":  {502, `{"error":"vmedis rejected","outcomeUnknown":false}`, true},
		"vmedis timed out": {502, `{"error":"timeout","outcomeUnknown":true}`, false},
		"proxy broke":      {500, `{"error":"db down"}`, false},
		"gateway not json": {504, `upstream timed out`, false},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			_, err := New(Config{BaseURL: srv.URL}).CreateJournalEntry(context.Background(), "k", "e", CreateJournalEntryRequest{})
			var proxyErr *Error
			if !errors.As(err, &proxyErr) || proxyErr.Status != tc.status {
				t.Fatalf("got %v", err)
			}
			if OutcomeKnown(err) != tc.outcomeKnown {
				t.Errorf("OutcomeKnown = %v, want %v", OutcomeKnown(err), tc.outcomeKnown)
			}
		})
	}

	// A connection failure has an unknown outcome.
	_, err := New(Config{BaseURL: "http://127.0.0.1:1"}).CreateJournalEntry(context.Background(), "k", "e", CreateJournalEntryRequest{})
	if err == nil || OutcomeKnown(err) {
		t.Errorf("got %v, want an error with an unknown outcome", err)
	}
}

func TestFindJournalEntries(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("date") != "2026-10-31" || r.URL.Query().Get("q") != "(Snapshot #1," {
			t.Errorf("got query %v", r.URL.Query())
		}
		_, _ = w.Write([]byte(`{"entries":[{"vmedisId":1,"voucherNo":"A","time":"2026-10-31T10:00:00+07:00","description":"Gaji","amount":"10","username":"bot"}]}`))
	}))
	defer srv.Close()

	got, err := New(Config{BaseURL: srv.URL}).FindJournalEntries(context.Background(), "e", "2026-10-31", "(Snapshot #1,")
	if err != nil || len(got) != 1 || got[0].VoucherNo != "A" || got[0].Amount != "10" {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestSaleLines(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Email") != "staff@example.com" {
			t.Errorf("got X-Email %q", r.Header.Get("X-Email"))
		}
		switch r.URL.Path {
		case "/api/v1/sales/units":
			q := r.URL.Query()
			if q.Get("q") != "PJ1" || q.Get("from") != "2026-12-01" || q.Get("until") != "2026-12-07" || q.Get("discounted") != "true" || q.Get("limit") != "50" || q.Get("offset") != "100" {
				t.Errorf("got query %v", q)
			}
		case "/api/v1/sales/units/lookup":
			if got := r.URL.Query()["line"]; len(got) != 2 || got[0] != "1:PJ/1" || got[1] != "2:PJ2" {
				t.Errorf("got lines %v", got)
			}
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"lines":[{"invoiceNumber":"PJ/1","idInSale":1,"soldAt":"2026-12-03T10:00:00+07:00","salesman":"","cashier":"kasir1","drugCode":"A","drugName":"Obat A","batch":"B","amount":2.5,"unit":"Strip","unitPrice":12500,"discount":7500.5,"tuslah":0,"embalase":0,"total":23750}],"total":101}`))
	}))
	defer srv.Close()

	c := New(Config{BaseURL: srv.URL + "/api"})
	lines, total, err := c.SearchSaleLines(context.Background(), "staff@example.com", SearchSaleLinesRequest{Query: "PJ1", From: "2026-12-01", Until: "2026-12-07", DiscountedOnly: true, Limit: 50, Offset: 100})
	if err != nil || total != 101 || len(lines) != 1 || lines[0].Amount.String() != "2.5" || lines[0].Discount.String() != "7500.5" || lines[0].UnitPrice.String() != "12500" {
		t.Fatalf("SearchSaleLines: %+v, %v", lines, err)
	}

	lines, err = c.LookupSaleLines(context.Background(), "staff@example.com", []SaleLineKey{{InvoiceNumber: "PJ/1", IDInSale: 1}, {InvoiceNumber: "PJ2", IDInSale: 2}})
	if err != nil || len(lines) != 1 || lines[0].InvoiceNumber != "PJ/1" {
		t.Fatalf("LookupSaleLines: %+v, %v", lines, err)
	}
}

func TestListLedgerEntries(t *testing.T) {
	var periods []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/api/v1/vmedis/ledger-entries" || q.Get("accountCode") != "171001" || r.Header.Get("X-Email") != "admin@example.com" {
			t.Errorf("got %s as %q", r.URL, r.Header.Get("X-Email"))
		}
		periods = append(periods, q.Get("from")+" "+q.Get("until"))
		_, _ = w.Write([]byte(`{"entries":[{"voucherNo":"J` + q.Get("from") + `","time":"2026-12-08T14:46:09+07:00","description":"Kasbon","username":"kasir","debit":"500000","credit":"0"}]}`))
	}))
	defer srv.Close()
	c := New(Config{BaseURL: srv.URL + "/api"})

	// The proxy takes at most 366 days: longer periods are split, without a
	// gap or an overlap.
	got, err := c.ListLedgerEntries(context.Background(), "admin@example.com", "171001", "2026-12-01", "2028-12-31")
	if err != nil || len(got) != 3 || got[0].VoucherNo != "J2026-12-01" || got[0].Debit.String() != "500000" || !got[0].Credit.IsZero() {
		t.Errorf("got %+v, %v", got, err)
	}
	if want := []string{"2026-12-01 2027-12-01", "2027-12-02 2028-12-01", "2028-12-02 2028-12-31"}; !slices.Equal(periods, want) {
		t.Errorf("asked for %v, want %v", periods, want)
	}

	periods = nil
	if _, err := c.ListLedgerEntries(context.Background(), "admin@example.com", "171001", "2026-12-01", "2027-12-01"); err != nil || len(periods) != 1 {
		t.Errorf("366 days took %v, %v", periods, err)
	}
	if _, err := c.ListLedgerEntries(context.Background(), "admin@example.com", "171001", "x", "2027-12-01"); err == nil {
		t.Error("want an error for a bad date")
	}
}
