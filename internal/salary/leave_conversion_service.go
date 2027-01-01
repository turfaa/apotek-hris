package salary

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/turfaa/apotek-hris/internal/attendance"
	"github.com/turfaa/apotek-hris/internal/hris"
	"github.com/turfaa/apotek-hris/pkg/timex"
	"github.com/turfaa/apotek-hris/pkg/validatorx"
)

// GetLeaveConversions returns the leave that can be converted into the
// month's salary, for every active employee, and the month's conversions.
func (s *Service) GetLeaveConversions(ctx context.Context, month timex.Month) (LeaveConversionsMonth, error) {
	monthEnd, err := leaveConversionMonthEnd(month)
	if err != nil {
		return LeaveConversionsMonth{}, err
	}

	employees, err := s.hrisService.GetEmployees(ctx)
	if err != nil {
		return LeaveConversionsMonth{}, fmt.Errorf("get employees: %w", err)
	}

	types, err := s.attendanceService.GetConvertibleAttendanceTypes(ctx)
	if err != nil {
		return LeaveConversionsMonth{}, fmt.Errorf("get convertible attendance types: %w", err)
	}

	quotas, err := s.attendanceService.GetAllQuotas(ctx)
	if err != nil {
		return LeaveConversionsMonth{}, fmt.Errorf("get quotas: %w", err)
	}

	credits, err := s.attendanceService.GetMonthlyCreditsSince(ctx, monthEnd)
	if err != nil {
		return LeaveConversionsMonth{}, fmt.Errorf("get monthly credits: %w", err)
	}

	snapshotIDs, err := s.db.GetSnapshotIDs(ctx, month)
	if err != nil {
		return LeaveConversionsMonth{}, err
	}

	conversions, err := s.db.GetLeaveConversions(ctx, month)
	if err != nil {
		return LeaveConversionsMonth{}, err
	}

	type key struct{ employeeID, typeID int64 }
	remaining := make(map[key]int, len(quotas))
	for _, q := range quotas {
		remaining[key{q.EmployeeID, q.AttendanceType.ID}] = q.RemainingQuota
	}
	credited := make(map[key]int, len(credits))
	for _, c := range credits {
		credited[key{c.EmployeeID, c.AttendanceTypeID}] = c.Days
	}

	candidates := []LeaveConversionCandidate{}
	for _, t := range types {
		for _, e := range employees {
			if !e.IsActive {
				continue
			}

			k := key{e.ID, t.ID}
			candidate := LeaveConversionCandidate{
				EmployeeID:         e.ID,
				AttendanceType:     LeaveConversionType{ID: t.ID, Name: t.Name},
				RemainingDays:      remaining[k],
				CreditedAfterMonth: credited[k],
				ConvertibleDays:    attendance.ConvertibleDays(remaining[k], credited[k]),
				ShiftFee:           e.ShiftFee,
			}
			if id, ok := snapshotIDs[e.ID]; ok {
				candidate.SnapshotID = &id
			}
			candidates = append(candidates, candidate)
		}
	}

	return LeaveConversionsMonth{Month: month, Candidates: candidates, Conversions: conversions}, nil
}

// CreateLeaveConversions converts leave into the month's salary: it takes the
// days from the employees' quotas, and GetSalary pays them. Either every item
// is saved or none.
func (s *Service) CreateLeaveConversions(ctx context.Context, request CreateLeaveConversionsRequest, actor JournalPoster) ([]LeaveConversion, error) {
	if err := validatorx.Validate(request); err != nil {
		return nil, invalidLeaveConversion(err.Error())
	}

	monthEnd, err := leaveConversionMonthEnd(request.Month)
	if err != nil {
		return nil, err
	}

	items := slices.SortedFunc(slices.Values(request.Items), func(a, b LeaveConversionItem) int {
		return cmp.Or(cmp.Compare(a.EmployeeID, b.EmployeeID), cmp.Compare(a.AttendanceTypeID, b.AttendanceTypeID))
	})
	if err := s.checkLeaveConversionItems(ctx, items); err != nil {
		return nil, err
	}

	return s.db.CreateLeaveConversions(ctx, request.Month, items, actor, func(tx *sqlx.Tx, item LeaveConversionItem) error {
		err := s.attendanceService.DeductConvertedQuota(ctx, tx, item.EmployeeID, item.AttendanceTypeID, item.Days, monthEnd)
		if errors.Is(err, attendance.ErrQuotaExhausted) {
			return leaveConversionConflict("balance_changed", "sisa cuti tidak cukup atau sudah berubah", item.EmployeeID)
		}
		if err != nil {
			return fmt.Errorf("deduct converted quota: %w", err)
		}
		return nil
	})
}

// checkLeaveConversionItems refuses sorted items with duplicates, employees
// who aren't active, or attendance types that can't be converted.
func (s *Service) checkLeaveConversionItems(ctx context.Context, items []LeaveConversionItem) error {
	employees, err := s.hrisService.GetEmployees(ctx)
	if err != nil {
		return fmt.Errorf("get employees: %w", err)
	}

	types, err := s.attendanceService.GetConvertibleAttendanceTypes(ctx)
	if err != nil {
		return fmt.Errorf("get convertible attendance types: %w", err)
	}

	for i, item := range items {
		if i > 0 && items[i-1].EmployeeID == item.EmployeeID && items[i-1].AttendanceTypeID == item.AttendanceTypeID {
			return invalidLeaveConversion(fmt.Sprintf("employee %d is listed twice", item.EmployeeID))
		}
		if !slices.ContainsFunc(employees, func(e hris.Employee) bool { return e.ID == item.EmployeeID && e.IsActive }) {
			return invalidLeaveConversion(fmt.Sprintf("employee %d is not an active employee", item.EmployeeID))
		}
		if !slices.ContainsFunc(types, func(t attendance.Type) bool { return t.ID == item.AttendanceTypeID }) {
			return invalidLeaveConversion(fmt.Sprintf("attendance type %d can't be converted into salary", item.AttendanceTypeID))
		}
	}

	return nil
}

// DeleteLeaveConversion cancels a conversion: its days return to the
// employee's quota, and its salary line disappears.
func (s *Service) DeleteLeaveConversion(ctx context.Context, id int64, actor JournalPoster) error {
	err := s.db.DeleteLeaveConversion(ctx, id, actor, func(tx *sqlx.Tx, conversion LeaveConversion) error {
		if err := s.attendanceService.ReturnConvertedQuota(ctx, tx, conversion.EmployeeID, conversion.AttendanceTypeID, conversion.Days); err != nil {
			return fmt.Errorf("return converted quota: %v", err)
		}
		return nil
	})
	if errors.Is(err, sql.ErrNoRows) {
		return &LeaveConversionError{Status: http.StatusNotFound, Code: "not_found", Message: "penguangan cuti tidak ditemukan"}
	}
	return err
}

// leaveConversionMonthEnd returns the end of the salary month (exclusive),
// refusing months that haven't started.
func leaveConversionMonthEnd(month timex.Month) (time.Time, error) {
	if timex.MonthOf(time.Now()).Before(month) {
		return time.Time{}, invalidLeaveConversion("month must not be after the current month")
	}

	return time.Date(month.Year, time.Month(month.Month)+1, 1, 0, 0, 0, 0, time.Local), nil
}
