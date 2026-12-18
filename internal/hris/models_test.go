package hris

import (
	"errors"
	"strings"
	"testing"

	"github.com/turfaa/apotek-hris/pkg/validatorx"
)

func TestCreateWorkLogRequestPatientNameLength(t *testing.T) {
	units := []CreateWorkLogUnitRequest{{WorkTypeID: 1, WorkOutcome: "120"}}

	tests := []struct {
		name        string
		patientName string
		wantErr     bool
	}{
		{name: "empty", patientName: "", wantErr: true},
		{name: "100 characters", patientName: strings.Repeat("a", 100)},
		// Counted in characters, like the VARCHAR(100) column, not bytes.
		{name: "100 characters, not ASCII", patientName: strings.Repeat("é", 100)},
		{name: "101 characters", patientName: strings.Repeat("a", 101), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validatorx.Validate(CreateWorkLogRequest{EmployeeID: 1, PatientName: tt.patientName, Units: units})
			if tt.wantErr != (err != nil) {
				t.Fatalf("Validate() error = %v, want error: %v", err, tt.wantErr)
			}
			if err != nil && !errors.As(err, &validatorx.ValidationErrors{}) {
				t.Fatalf("Validate() error = %v, want ValidationErrors, which the handler answers with 400", err)
			}
		})
	}
}
