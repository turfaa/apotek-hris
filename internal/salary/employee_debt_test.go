package salary

import (
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/turfaa/apotek-hris/internal/hris"
	"github.com/turfaa/apotek-hris/pkg/timex"
	"github.com/turfaa/apotek-hris/pkg/vmedisproxy"
)

func rp(n int64) decimal.Decimal { return decimal.NewFromInt(n) }

func TestSuggestEmployee(t *testing.T) {
	employees := []hris.Employee{
		{ID: 1, Name: "Budi Santoso", IsActive: true},
		{ID: 2, Name: "Citra", IsActive: true},
		{ID: 3, Name: "Dewi Lestari", IsActive: true},
		{ID: 4, Name: "Dewi Anggraini", IsActive: true},
		{ID: 5, Name: "Eka", IsActive: false},
		{ID: 6, Name: "M. Di Fajar", IsActive: true},
	}
	for description, want := range map[string]int64{
		"kasbon Budi":                  1,
		"KASBON BUDI 17 DESEMBER 2026": 1,
		"kas bon budi500rb":            1,
		"Kasbon budi santoso":          1,
		"(citra) bayar kasbon":         2,
		"Kasbon Budiman":               0, // not a whole word
		"kasbon Budi dan Citra":        0, // two employees
		"kasbon Dewi":                  0, // shared first name
		"kasbon Lestari":               3,
		"kasbon Eka":                   0, // no longer works here
		"kasbon m di toko":             0, // too short to mean a name
		"kasbon Fajar":                 6,
		"kasbon":                       0,
		"":                             0,
	} {
		got := suggestEmployee(description, employees)
		if (got == nil) != (want == 0) || (got != nil && *got != want) {
			t.Errorf("suggestEmployee(%q) = %v, want %d", description, got, want)
		}
	}
}

func ledgerEntry(voucher string, month, day int, description string, debit, credit int64) vmedisproxy.LedgerEntry {
	year := 2026
	if month < 12 {
		year = 2027
	}
	return vmedisproxy.LedgerEntry{
		VoucherNo:   voucher,
		Time:        time.Date(year, time.Month(month), day, 12, 0, 0, 0, time.Local),
		Description: description,
		Username:    "kasir",
		Debit:       rp(debit),
		Credit:      rp(credit),
	}
}

func TestDebtJournals(t *testing.T) {
	journals, posted := debtJournals([]vmedisproxy.LedgerEntry{
		ledgerEntry("K1", 12, 8, "Kasbon Budi", 500, 0),
		ledgerEntry("P1", 12, 9, "Budi bayar", 0, 200),
		ledgerEntry("H1", 12, 31, "Pelunasan Utang kasbon - Budi", 0, 300),
		ledgerEntry("H2", 12, 31, "Pelunasan Utang kasbon - Citra", 0, 50),
		// A kasbon with the keterangan of an unfinished Pelunasan is a kasbon.
		ledgerEntry("K2", 12, 31, "Pelunasan Utang kasbon - Citra", 70, 0),
		// One entry with two lines on the account.
		ledgerEntry("K3", 12, 10, "Kasbon dikoreksi", 500, 0),
		ledgerEntry("K3", 12, 10, "Kasbon dikoreksi", 0, 100),
		ledgerEntry("K4", 12, 11, "Batal", 500, 500),
	}, postedRepayments{voucherNos: map[string]bool{"H1": true}, unknownDescriptions: map[string]bool{"Pelunasan Utang kasbon - Citra": true}})

	want := []struct {
		voucher, kind string
		amount        int64
	}{{"K1", "debt", 500}, {"P1", "payment", 200}, {"K3", "debt", 400}, {"K2", "debt", 70}}
	if len(journals) != len(want) {
		t.Fatalf("got %+v", journals)
	}
	for i, w := range want {
		if j := journals[i]; j.VoucherNo != w.voucher || j.Kind != w.kind || !j.Amount.Equal(rp(w.amount)) {
			t.Errorf("journal %d = %+v, want %+v", i, j, w)
		}
	}
	if !posted.Equal(rp(350)) {
		t.Errorf("posted repayments = %s, want 350", posted)
	}
}

func TestEmployeeBalances(t *testing.T) {
	dec, jan, feb := timex.NewMonth(2026, 12), timex.NewMonth(2027, 1), timex.NewMonth(2027, 2)
	one := int64(1)
	journals, _ := debtJournals([]vmedisproxy.LedgerEntry{
		ledgerEntry("K1", 12, 8, "", 500, 0),
		ledgerEntry("K2", 12, 20, "", 300, 0),
		ledgerEntry("P1", 12, 21, "", 0, 100),
		ledgerEntry("K3", 1, 5, "", 250, 0),
		ledgerEntry("P2", 1, 6, "", 0, 50),
		ledgerEntry("X1", 1, 7, "", 999, 0), // ignored
		ledgerEntry("X2", 1, 8, "", 999, 0), // not matched yet
	}, postedRepayments{})
	assignments := map[string]debtAssignment{"X1": {Ignored: true}}
	for _, v := range []string{"K1", "K2", "P1", "K3", "P2"} {
		assignments[v] = debtAssignment{EmployeeID: &one}
	}

	type want struct{ carriedOver, newDebt, paid, debt int64 }
	for name, tc := range map[string]struct {
		month      timex.Month
		deductions []debtDeduction
		want       want
	}{
		// January's payment already lowers December's debt; its kasbon doesn't.
		"december":                          {dec, nil, want{0, 800, 150, 650}},
		"december, deducted in december":    {dec, []debtDeduction{{EmployeeID: 1, Month: dec, Amount: rp(400)}}, want{0, 800, 150, 250}},
		"january, nothing deducted":         {jan, nil, want{700, 250, 50, 900}},
		"january, after december's part":    {jan, []debtDeduction{{EmployeeID: 1, Month: dec, Amount: rp(400)}}, want{300, 250, 50, 500}},
		"december, after january's":         {dec, []debtDeduction{{EmployeeID: 1, Month: jan, Amount: rp(600)}}, want{0, 800, 750, 50}},
		"february carries over without new": {feb, []debtDeduction{{EmployeeID: 1, Month: dec, Amount: rp(400)}, {EmployeeID: 1, Month: jan, Amount: rp(450)}}, want{50, 0, 0, 50}},
		"overpaid":                          {feb, []debtDeduction{{EmployeeID: 1, Month: dec, Amount: rp(1000)}}, want{-100, 0, 0, -100}},
	} {
		t.Run(name, func(t *testing.T) {
			balances := employeeBalances(journals, assignments, tc.deductions, tc.month)
			if len(balances) != 1 {
				t.Fatalf("got balances of %d employees", len(balances))
			}
			b := balances[1]
			if !b.CarriedOver.Equal(rp(tc.want.carriedOver)) || !b.NewDebt.Equal(rp(tc.want.newDebt)) || !b.Paid.Equal(rp(tc.want.paid)) || !b.Debt.Equal(rp(tc.want.debt)) {
				t.Errorf("got %+v, want %+v", b, tc.want)
			}
		})
	}
}

func TestListedInMonth(t *testing.T) {
	dec, jan := timex.NewMonth(2026, 12), timex.NewMonth(2027, 1)
	journal := func(kind string, month int) EmployeeDebtJournal {
		e := ledgerEntry("J", month, 5, "", 1, 0)
		return EmployeeDebtJournal{Kind: kind, Time: e.Time}
	}
	for name, tc := range map[string]struct {
		journal EmployeeDebtJournal
		saved   bool
		month   timex.Month
		want    bool
	}{
		"kasbon of the month":              {journal(DebtJournalDebt, 12), true, dec, true},
		"saved kasbon of an earlier month": {journal(DebtJournalDebt, 12), true, jan, false},
		"unsaved one stays listed":         {journal(DebtJournalDebt, 12), false, jan, true},
		"kasbon of a later month":          {journal(DebtJournalDebt, 1), false, dec, false},
		"later payment":                    {journal(DebtJournalPayment, 1), true, dec, true},
		"saved earlier payment":            {journal(DebtJournalPayment, 12), true, jan, false},
		"unsaved earlier payment":          {journal(DebtJournalPayment, 12), false, jan, true},
	} {
		if got := listedInMonth(tc.journal, tc.saved, tc.month); got != tc.want {
			t.Errorf("%s: got %v", name, got)
		}
	}
}

func TestEmployeeDebtConfig(t *testing.T) {
	if m, err := (EmployeeDebtConfig{StartMonth: "2026-12"}).Month(); err != nil || m != timex.NewMonth(2026, 12) {
		t.Errorf("got %v, %v", m, err)
	}
	for _, bad := range []string{"", "2026", "2026-13", "Desember"} {
		if m, err := (EmployeeDebtConfig{StartMonth: bad}).Month(); err == nil {
			t.Errorf("Month of %q = %v, want an error", bad, m)
		}
	}
}
