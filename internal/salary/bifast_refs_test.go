package salary

import (
	"testing"
	"time"
)

func TestBIFASTRefs(t *testing.T) {
	if got := bifastRemarks(2026, 10); got != "GAJI OKTOBER 2026" {
		t.Errorf("bifastRemarks = %q", got)
	}
	if got := bifastCustomerRef(2026, 10, 12); got != "GJ202610-12" {
		t.Errorf("bifastCustomerRef = %q", got)
	}
	// The longest possible ref still fits in 20 characters.
	if got := bifastCustomerRef(2026, 10, 9_999_999_999); len(got) > 20 {
		t.Errorf("bifastCustomerRef = %q is longer than 20", got)
	}
	if got := bifastFilename(2026, 10, time.Date(2026, 11, 27, 18, 0, 0, 0, time.UTC)); got != "OCBC_BIFAST_GAJI_2026-10_20261128.txt" {
		t.Errorf("bifastFilename = %q", got)
	}
}
