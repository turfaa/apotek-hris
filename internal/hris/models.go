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

	// Email is where OCBC notifies the employee of their salary transfer. Nil
	// when they have none.
	Email *string `db:"email" json:"email"`

	// VmedisSalesmanName and VmedisCashierUsername are the employee's names
	// in Vmedis sales: the salesman's full name and the cashier's username.
	// ED sale bonuses go to the employee they name. Nil when not linked.
	VmedisSalesmanName    *string `db:"vmedis_salesman_name" json:"vmedisSalesmanName"`
	VmedisCashierUsername *string `db:"vmedis_cashier_username" json:"vmedisCashierUsername"`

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

	// Email is optional; an empty (or blank) string is the same as none.
	Email *string `json:"email" validate:"omitnil,max=100"`
}

type UpdateEmployeeRequest struct {
	Name     string          `json:"name" validate:"required"`
	ShiftFee decimal.Decimal `json:"shiftFee" validate:"dgt=0"`

	// ShowInAttendances keeps its current value if not provided.
	ShowInAttendances *bool `json:"showInAttendances"`

	// IsActive keeps its current value if not provided.
	IsActive *bool `json:"isActive"`

	// Email keeps its current value if not provided; an empty (or blank)
	// string removes it.
	Email *string `json:"email" validate:"omitnil,max=100"`

	// VmedisSalesmanName and VmedisCashierUsername keep their current values
	// if not provided; an empty (or blank) string unlinks.
	VmedisSalesmanName    *string `json:"vmedisSalesmanName" validate:"omitnil,max=200"`
	VmedisCashierUsername *string `json:"vmedisCashierUsername" validate:"omitnil,max=200"`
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

// Page sizes of a paged work log list.
const (
	DefaultWorkLogPageSize = 50
	MaxWorkLogPageSize     = 200
)

// WorkLogFilter selects work logs created between From and To, optionally of
// one employee and one page.
type WorkLogFilter struct {
	From       time.Time
	To         time.Time
	EmployeeID *int64
	// Page is nil for an unpaged list, which returns every match.
	Page *PageRequest
}

// PageRequest is a 1-based page of Size rows.
type PageRequest struct {
	Number int
	Size   int
}

func (p PageRequest) Offset() int {
	return (p.Number - 1) * p.Size
}
