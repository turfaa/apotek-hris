package edsale

import (
	"testing"

	"github.com/shopspring/decimal"

	"github.com/turfaa/apotek-hris/internal/hris"
	"github.com/turfaa/apotek-hris/pkg/timex"
	"github.com/turfaa/apotek-hris/pkg/vmedisproxy"
)

func d(s string) decimal.Decimal {
	return decimal.RequireFromString(s)
}

func TestConfigRate(t *testing.T) {
	for raw, ok := range map[string]bool{"0.1": true, "0": true, "1": true, "1.5": false, "-0.1": false, "": false, "sepuluh": false} {
		_, err := Config{BonusRate: raw}.Rate()
		if (err == nil) != ok {
			t.Errorf("Rate(%q) error = %v, want ok %v", raw, err, ok)
		}
	}
}

func TestSalaryMonthRollsForwardPastLockedMonths(t *testing.T) {
	nov, dec, jan, feb := timex.NewMonth(2026, 11), timex.NewMonth(2026, 12), timex.NewMonth(2027, 1), timex.NewMonth(2027, 2)

	if got := salaryMonth(dec, nil); got != dec {
		t.Errorf("no snapshots: got %s, want %s", got, dec)
	}
	if got := salaryMonth(nov, map[timex.Month]bool{dec: true}); got != nov {
		t.Errorf("only a later month locked: got %s, want %s", got, nov)
	}
	if got := salaryMonth(dec, map[timex.Month]bool{dec: true, jan: true}); got != feb {
		t.Errorf("Dec and Jan locked: got %s, want %s", got, feb)
	}
}

func TestBaseExcludesTuslahAndEmbalase(t *testing.T) {
	line := vmedisproxy.SaleLine{Amount: d("3"), UnitPrice: d("12500"), Discount: d("7500"), Tuslah: d("2000"), Embalase: d("1000")}
	if got := base(line); !got.Equal(d("30000")) {
		t.Errorf("base = %s, want 30000", got)
	}
}

func TestBonusLinesGroupByRateAndRoundUp(t *testing.T) {
	records := []Record{
		{Base: d("10005"), BonusRate: d("0.1")},
		{Base: d("20000"), BonusRate: d("0.15")},
		{Base: d("5000"), BonusRate: d("0.1")},
	}

	lines := BonusLines(records)
	if len(lines) != 2 || !lines[0].Rate.Equal(d("0.1")) || !lines[0].Base.Equal(d("15005")) || !lines[1].Base.Equal(d("20000")) {
		t.Fatalf("BonusLines = %+v", lines)
	}
	// 1500.5 rounds up to 1501; 3000 stays.
	if got := TotalBonus(records); !got.Equal(d("4501")) {
		t.Errorf("TotalBonus = %s, want 4501", got)
	}
	if got := TotalBonus(nil); !got.IsZero() {
		t.Errorf("TotalBonus(nil) = %s, want 0", got)
	}
}

func TestResolveRecipient(t *testing.T) {
	ptr := func(s string) *string { return &s }
	r := newRecipients([]hris.Employee{
		{ID: 1, Name: "Karyawan Satu", VmedisSalesmanName: ptr("Sales Satu")},
		{ID: 2, Name: "Karyawan Dua", VmedisCashierUsername: ptr("kasir2")},
		{ID: 3, Name: "Karyawan Tiga", VmedisSalesmanName: ptr("  "), VmedisCashierUsername: ptr("")},
	})

	for name, tc := range map[string]struct {
		line   vmedisproxy.SaleLine
		id     int64
		source string
		ok     bool
	}{
		"salesman, any case":                {vmedisproxy.SaleLine{Salesman: " sales SATU ", Cashier: "kasir2"}, 1, SourceSalesman, true},
		"no salesman: cashier":              {vmedisproxy.SaleLine{Cashier: "KASIR2"}, 2, SourceCashier, true},
		"unlinked salesman: no fallback":    {vmedisproxy.SaleLine{Salesman: "Sales Lain", Cashier: "kasir2"}, 0, SourceSalesman, false},
		"unlinked cashier":                  {vmedisproxy.SaleLine{Cashier: "kasir9"}, 0, SourceCashier, false},
		"blank links are not linked at all": {vmedisproxy.SaleLine{Cashier: ""}, 0, SourceCashier, false},
	} {
		t.Run(name, func(t *testing.T) {
			ref, source, ok := r.resolve(tc.line)
			if ok != tc.ok || source != tc.source || (ok && ref.ID != tc.id) {
				t.Errorf("resolve = %+v, %q, %v; want id %d, %q, %v", ref, source, ok, tc.id, tc.source, tc.ok)
			}
		})
	}
}
