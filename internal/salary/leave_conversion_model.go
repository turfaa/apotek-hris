package salary

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/turfaa/apotek-hris/pkg/timex"
)

// leaveConversionDescription is the description of the converted leave
// component. The dashboard links the component to the leave conversions page
// by it. Like any component, it must never contain "utang", which would make
// it a debt (Salary.TotalWithoutDebt).
const leaveConversionDescription = "Cuti diuangkan"

// errLeaveConversionsChanged is returned when the converted leave of a salary
// month changed while its salary was calculated.
var errLeaveConversionsChanged = errors.New("leave conversions changed while the salary was calculated")

// LeaveConversion is an employee's leave converted into a month's salary.
type LeaveConversion struct {
	ID               int64     `db:"id" json:"id"`
	EmployeeID       int64     `db:"employee_id" json:"employeeID"`
	AttendanceTypeID int64     `db:"attendance_type_id" json:"attendanceTypeID"`
	Days             int       `db:"days" json:"days"`
	SnapshotID       *int64    `db:"snapshot_id" json:"snapshotID"`
	CreatedByName    string    `db:"created_by_name" json:"createdByName"`
	CreatedAt        time.Time `db:"created_at" json:"createdAt"`

	AttendanceTypeName string `db:"attendance_type_name" json:"-"`
}

// LeaveConversionType names an attendance type.
type LeaveConversionType struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// LeaveConversionCandidate is an active employee's leave that may be
// converted into a month's salary.
type LeaveConversionCandidate struct {
	EmployeeID     int64               `json:"employeeID"`
	AttendanceType LeaveConversionType `json:"attendanceType"`
	RemainingDays  int                 `json:"remainingDays"`
	// CreditedAfterMonth is how many days the monthly credit added after the
	// month: they can't be converted into its salary.
	CreditedAfterMonth int             `json:"creditedAfterMonth"`
	ConvertibleDays    int             `json:"convertibleDays"`
	ShiftFee           decimal.Decimal `json:"shiftFee"`
	// SnapshotID is the snapshot of the employee's salary of the month, which
	// locks it. Nil without one.
	SnapshotID *int64 `json:"snapshotID"`
}

// LeaveConversionsMonth is what can be and was converted into a month's salary.
type LeaveConversionsMonth struct {
	Month       timex.Month                `json:"month"`
	Candidates  []LeaveConversionCandidate `json:"candidates"`
	Conversions []LeaveConversion          `json:"conversions"`
}

// LeaveConversions is the answer to a CreateLeaveConversionsRequest.
type LeaveConversions struct {
	Conversions []LeaveConversion `json:"conversions"`
}

type CreateLeaveConversionsRequest struct {
	Month timex.Month           `json:"month" validate:"required"`
	Items []LeaveConversionItem `json:"items" validate:"required,min=1,dive"`
}

type LeaveConversionItem struct {
	EmployeeID       int64 `json:"employeeID" validate:"required,gt=0"`
	AttendanceTypeID int64 `json:"attendanceTypeID" validate:"required,gt=0"`
	Days             int   `json:"days" validate:"required,gt=0"`
}

// LeaveConversionError is a refused leave conversion request.
type LeaveConversionError struct {
	Status int `json:"-"`
	// Code is invalid_request, missing_email, not_found, snapshot_exists,
	// balance_changed or already_converted.
	Code    string `json:"error"`
	Message string `json:"message"`
	// EmployeeID is the employee whose conversion is refused, if it is one's.
	EmployeeID int64 `json:"employeeID,omitzero"`
}

func (e *LeaveConversionError) Error() string {
	return e.Message
}

func invalidLeaveConversion(message string) *LeaveConversionError {
	return &LeaveConversionError{Status: http.StatusBadRequest, Code: "invalid_request", Message: message}
}

func leaveConversionConflict(code string, message string, employeeID int64) *LeaveConversionError {
	return &LeaveConversionError{Status: http.StatusConflict, Code: code, Message: message, EmployeeID: employeeID}
}

func leaveConversionSnapshotExists(employeeID int64, month timex.Month) *LeaveConversionError {
	return leaveConversionConflict("snapshot_exists", fmt.Sprintf("gaji %s sudah di-snapshot", month), employeeID)
}

// leaveConversionComponents returns the converted leave, paid one shift fee a
// day. Conversions of several attendance types are told apart by the type's
// name.
func leaveConversionComponents(shiftFee decimal.Decimal, conversions []LeaveConversion) []Component {
	components := make([]Component, 0, len(conversions))
	for _, conversion := range conversions {
		description := leaveConversionDescription
		if len(conversions) > 1 && !strings.Contains(strings.ToLower(conversion.AttendanceTypeName), "utang") {
			description += ": " + conversion.AttendanceTypeName
		}

		components = append(components, Component{
			Description: description,
			Amount:      shiftFee,
			Multiplier:  decimal.NewFromInt(int64(conversion.Days)),
		})
	}

	return components
}
