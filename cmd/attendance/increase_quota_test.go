package attendance

import (
	"slices"
	"testing"

	"github.com/turfaa/apotek-hris/internal/hris"
)

func TestActiveEmployeeIDs(t *testing.T) {
	tests := []struct {
		name      string
		employees []hris.Employee
		want      []int64
	}{
		{name: "no employees"},
		{
			name: "skips inactive employees",
			employees: []hris.Employee{
				{ID: 1, IsActive: true},
				{ID: 2, IsActive: false},
				{ID: 3, IsActive: true},
			},
			want: []int64{1, 3},
		},
		{
			// An employee hidden from Kehadiran still earns leave.
			name:      "keeps active employees hidden from attendances",
			employees: []hris.Employee{{ID: 1, IsActive: true, ShowInAttendances: false}},
			want:      []int64{1},
		},
		{
			name:      "only inactive employees",
			employees: []hris.Employee{{ID: 1}, {ID: 2}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := activeEmployeeIDs(tt.employees); !slices.Equal(got, tt.want) {
				t.Errorf("activeEmployeeIDs() = %v, want %v", got, tt.want)
			}
		})
	}
}
