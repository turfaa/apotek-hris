package attendance

import (
	"encoding/json/v2"
	"testing"

	"github.com/turfaa/go-date"
)

// The month's JSON as docs/openapi.yaml and its readers (the dashboard and
// apotek-mcp) expect it: a day without attendance has an empty list.
func TestDailyAttendancesJSON(t *testing.T) {
	from, err := date.New(2026, 12, 1)
	if err != nil {
		t.Fatal(err)
	}
	to, err := date.New(2026, 12, 2)
	if err != nil {
		t.Fatal(err)
	}

	out, err := json.Marshal(CreateListAtDate(from, to, []Attendance{{ID: 1, EmployeeID: 7, Date: from, Type: Type{ID: 3, Name: "Masuk", PayableType: PayableTypeWorking}}}))
	if err != nil {
		t.Fatal(err)
	}
	var days []struct {
		Date        string            `json:"date"`
		Attendances *[]map[string]any `json:"attendances"`
	}
	if err := json.Unmarshal(out, &days); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if len(days) != 2 || days[0].Date != "2026-12-01" || len(*days[0].Attendances) != 1 || days[1].Attendances == nil || len(*days[1].Attendances) != 0 {
		t.Fatalf("got %s", out)
	}
	for _, field := range []string{"id", "employeeID", "date", "type", "overtimeHours", "createdAt", "updatedAt"} {
		if _, ok := (*days[0].Attendances)[0][field]; !ok {
			t.Errorf("field %s missing: %s", field, out)
		}
	}
}
