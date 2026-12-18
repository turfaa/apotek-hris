package hris

import (
	"time"

	"github.com/shopspring/decimal"
)

type Employee struct {
	ID                int64           `db:"id" json:"id"`
	Name              string          `db:"name" json:"name"`
	ShiftFee          decimal.Decimal `db:"shift_fee" json:"shiftFee"`
	ShowInAttendances bool            `db:"show_in_attendances" json:"showInAttendances"`
	IsActive          bool            `db:"is_active" json:"isActive"`

	CreatedAt time.Time `db:"created_at" json:"createdAt"`
	UpdatedAt time.Time `db:"updated_at" json:"updatedAt"`
}

type CreateEmployeeRequest struct {
	Name     string          `json:"name" validate:"required"`
	ShiftFee decimal.Decimal `json:"shiftFee" validate:"dgt=0"`

	// ShowInAttendances will be true if not provided.
	ShowInAttendances *bool `json:"showInAttendances"`

	// IsActive will be true if not provided.
	IsActive *bool `json:"isActive"`
}

type UpdateEmployeeRequest struct {
	Name     string          `json:"name" validate:"required"`
	ShiftFee decimal.Decimal `json:"shiftFee" validate:"dgt=0"`

	// ShowInAttendances keeps its current value if not provided.
	ShowInAttendances *bool `json:"showInAttendances"`

	// IsActive keeps its current value if not provided.
	IsActive *bool `json:"isActive"`
}

type WorkType struct {
	ID          int64           `db:"id" json:"id"`
	Name        string          `db:"name" json:"name"`
	OutcomeUnit string          `db:"outcome_unit" json:"outcomeUnit"`
	Multiplier  decimal.Decimal `db:"multiplier" json:"multiplier"`
	Notes       string          `db:"notes" json:"notes"`
}

type CreateWorkTypeRequest struct {
	Name        string          `json:"name" validate:"required"`
	OutcomeUnit string          `json:"outcomeUnit"`
	Multiplier  decimal.Decimal `json:"multiplier" validate:"dgte=0"`
	Notes       string          `json:"notes"`
}

type WorkLog struct {
	ID          int64         `db:"id" json:"id"`
	Employee    Employee      `db:"employee" json:"employee"`
	PatientName string        `db:"patient_name" json:"patientName"`
	Units       []WorkLogUnit `db:"-" json:"units"`
	CreatedAt   time.Time     `db:"created_at" json:"createdAt"`
	DeletedAt   *time.Time    `db:"deleted_at" json:"deletedAt,omitempty"`
	DeletedBy   *int64        `db:"deleted_by" json:"deletedBy,omitempty"`
}

type WorkLogUnit struct {
	ID             int64           `json:"id" db:"id"`
	WorkType       WorkType        `json:"workType" db:"work_type"`
	WorkOutcome    string          `json:"workOutcome" db:"work_outcome"`
	WorkMultiplier decimal.Decimal `json:"workMultiplier" db:"work_multiplier"`
	DeletedAt      *time.Time      `db:"deleted_at" json:"deletedAt,omitempty"`
	DeletedBy      *int64          `db:"deleted_by" json:"deletedBy,omitempty"`
}

type CreateWorkLogRequest struct {
	EmployeeID  int64                      `json:"employeeID" validate:"required"`
	PatientName string                     `json:"patientName" validate:"required,max=100"`
	Units       []CreateWorkLogUnitRequest `json:"units" validate:"min=1,dive"`
}

type CreateWorkLogUnitRequest struct {
	WorkTypeID  int64  `json:"workTypeID" validate:"required"`
	WorkOutcome string `json:"workOutcome" validate:"required"`
}
