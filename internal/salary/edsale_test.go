package salary

import (
	"testing"

	"github.com/shopspring/decimal"

	"github.com/turfaa/apotek-hris/internal/edsale"
)

func TestEDSalesComponents(t *testing.T) {
	d := decimal.RequireFromString

	if got := edSalesComponents(nil); len(got) != 0 {
		t.Errorf("no sales: got %+v", got)
	}

	one := edSalesComponents([]edsale.Record{{Base: d("10005"), BonusRate: d("0.1")}, {Base: d("5000"), BonusRate: d("0.1")}})
	if len(one) != 1 || one[0].Description != "Bonus penjualan ED" || !one[0].Amount.Equal(d("15005")) || !one[0].Total().Equal(d("1501")) {
		t.Errorf("one rate: got %+v", one)
	}

	two := edSalesComponents([]edsale.Record{{Base: d("1000"), BonusRate: d("0.15")}, {Base: d("1000"), BonusRate: d("0.1")}})
	if len(two) != 2 || two[0].Description != "Bonus penjualan ED (10%)" || two[1].Description != "Bonus penjualan ED (15%)" {
		t.Errorf("two rates: got %+v", two)
	}
}
