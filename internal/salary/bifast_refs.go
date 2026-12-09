package salary

import (
	"fmt"
	"time"

	bifast "github.com/turfaa/ocbc-bifast-generator"
)

var monthNames = [...]string{
	"JANUARI", "FEBRUARI", "MARET", "APRIL", "MEI", "JUNI",
	"JULI", "AGUSTUS", "SEPTEMBER", "OKTOBER", "NOVEMBER", "DESEMBER",
}

// bifastRemarks returns the remarks of a month's salary transfer, e.g. "GAJI
// OKTOBER 2026".
func bifastRemarks(year, month int) string {
	if month < 1 || month > 12 {
		return fmt.Sprintf("GAJI %04d-%02d", year, month)
	}

	return fmt.Sprintf("GAJI %s %d", monthNames[month-1], year)
}

// bifastCustomerRef returns the customer ref of an employee's salary for a
// month, e.g. "GJ202610-12". The same employee and month always get the same
// ref, so OCBC refuses a second upload of the same salary.
func bifastCustomerRef(year, month int, employeeID int64) string {
	return fmt.Sprintf("GJ%04d%02d-%d", year, month, employeeID)
}

// bifastFilename returns the file name of a month's transfers generated on
// valueDate, e.g. "OCBC_BIFAST_GAJI_2026-10_20261128.txt".
func bifastFilename(year, month int, valueDate time.Time) string {
	return fmt.Sprintf("OCBC_BIFAST_GAJI_%04d-%02d_%s.txt", year, month, valueDate.In(bifast.Jakarta).Format("20060102"))
}
