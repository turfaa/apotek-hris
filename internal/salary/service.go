package salary

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/shopspring/decimal"
	"github.com/turfaa/apotek-hris/internal/attendance"
	"github.com/turfaa/apotek-hris/internal/edsale"
	"github.com/turfaa/apotek-hris/internal/hris"
	"github.com/turfaa/apotek-hris/internal/salary/payslip"
	"github.com/turfaa/apotek-hris/pkg/timex"
	"github.com/turfaa/apotek-hris/pkg/validatorx"
	bifast "github.com/turfaa/ocbc-bifast-generator"
	"golang.org/x/sync/errgroup"
)

var (
	workUnitFee = decimal.NewFromInt(1_000)
	fixedBonus  = decimal.NewFromInt(200_000)
)

// createSnapshotAttempts is how many times a snapshot's salary is calculated
// before giving up because its converted leave or debt deduction keeps
// changing.
const createSnapshotAttempts = 5

type Service struct {
	db                *DB
	hrisService       *hris.Service
	attendanceService *attendance.Service

	// letterhead is printed on pay slips.
	letterhead payslip.Letterhead

	// journal and journalProxy post snapshots to the Vmedis journal. Posting
	// is refused while either is not configured.
	journal      JournalConfig
	journalProxy JournalProxy

	// bankTransfer configures the OCBC BI-FAST transfer file. Files are
	// refused while it is not configured.
	bankTransfer bifast.Config

	// edSales gives the ED sales whose bonus is paid in a month. Nil leaves
	// the ED sales bonus out.
	edSales EDSales

	// employeeDebt configures deducting employees' debts.
	employeeDebt EmployeeDebtConfig

	// now is time.Now, except in tests.
	now func() time.Time
}

// EDSales gives an employee's ED sales whose bonus is paid in a month,
// after checking their returns with vmedis-proxy-api as email. checked is
// false when that failed; with requireChecked it is an error instead.
type EDSales interface {
	EmployeeMonthRecords(ctx context.Context, email string, employeeID int64, month timex.Month, requireChecked bool) (records []edsale.Record, checked bool, err error)
}

func NewService(
	db *sqlx.DB,
	hrisService *hris.Service,
	attendanceService *attendance.Service,
	letterhead payslip.Letterhead,
	journal JournalConfig,
	journalProxy JournalProxy,
	bankTransfer bifast.Config,
	edSales EDSales,
	employeeDebt EmployeeDebtConfig,
) *Service {
	return &Service{
		db:                NewDB(db),
		hrisService:       hrisService,
		attendanceService: attendanceService,
		letterhead:        letterhead,
		journal:           journal,
		journalProxy:      journalProxy,
		bankTransfer:      bankTransfer,
		edSales:           edSales,
		employeeDebt:      employeeDebt,
		now:               time.Now,
	}
}

// GetSalary calculates the employee's salary of the month. email is the
// logged-in user, as whom the ED sales' returns are checked; when they
// can't be checked, the last checked values are used and an extra info
// says so.
func (s *Service) GetSalary(ctx context.Context, email string, employeeID int64, month timex.Month) (Salary, error) {
	conversions, err := s.db.GetEmployeeLeaveConversions(ctx, employeeID, month)
	if err != nil {
		return Salary{}, fmt.Errorf("get employee leave conversions from db: %w", err)
	}

	return s.getSalary(ctx, email, employeeID, month, conversions, false)
}

// getSalary is GetSalary, paying exactly leaveConversions: CreateSnapshot
// compares them with the month's when it saves. With requireChecked, ED sales
// whose returns can't be checked fail it (edsale.ErrReturnsUnchecked).
func (s *Service) getSalary(ctx context.Context, email string, employeeID int64, month timex.Month, leaveConversions []LeaveConversion, requireChecked bool) (Salary, error) {
	monthDateFrom, monthDateTo, err := month.DateRange()
	if err != nil {
		return Salary{}, fmt.Errorf("get month date range: %w", err)
	}

	monthTimeFrom, err := timex.BeginningOfDate(monthDateFrom.String())
	if err != nil {
		return Salary{}, fmt.Errorf("get month time from: %w", err)
	}

	monthTimeTo, err := timex.EndOfDate(monthDateTo.String())
	if err != nil {
		return Salary{}, fmt.Errorf("get month time to: %w", err)
	}

	var (
		employee             hris.Employee
		attendances          []attendance.Attendance
		workLogs             []hris.WorkLog
		staticComponents     []StaticComponent
		additionalComponents []AdditionalComponent
		extraInfos           []ExtraInfo
		quotas               []attendance.EmployeeAttendanceQuota
		edSales              []edsale.Record
		edSalesChecked       = true
	)

	eg, gCtx := errgroup.WithContext(ctx)

	eg.Go(func() error {
		var err error
		employee, err = s.hrisService.GetEmployee(gCtx, employeeID)
		if err != nil {
			return fmt.Errorf("get employee from hris service: %w", err)
		}

		return nil
	})

	eg.Go(func() error {
		var err error
		attendances, err = s.attendanceService.GetEmployeeAttendancesBetweenDates(gCtx, employeeID, monthDateFrom, monthDateTo)
		if err != nil {
			return fmt.Errorf("get employee attendances between dates from attendance service: %w", err)
		}

		return nil
	})

	eg.Go(func() error {
		var err error
		workLogs, err = s.hrisService.GetEmployeeWorkLogsBetween(gCtx, employeeID, monthTimeFrom, monthTimeTo)
		if err != nil {
			return fmt.Errorf("get employee work logs between dates from hris service: %w", err)
		}

		return nil
	})

	eg.Go(func() error {
		var err error
		staticComponents, err = s.GetEmployeeStaticComponents(gCtx, employeeID)
		if err != nil {
			return fmt.Errorf("get employee static components from db: %w", err)
		}

		return nil
	})

	eg.Go(func() error {
		var err error
		additionalComponents, err = s.GetEmployeeAdditionalComponents(gCtx, employeeID, month)
		if err != nil {
			return fmt.Errorf("get employee additional components from db: %w", err)
		}

		return nil
	})

	eg.Go(func() error {
		var err error
		extraInfos, err = s.GetEmployeeExtraInfos(gCtx, employeeID, month)
		if err != nil {
			return fmt.Errorf("get employee extra infos from db: %w", err)
		}

		return nil
	})

	eg.Go(func() error {
		var err error
		quotas, err = s.attendanceService.GetEmployeeQuotas(gCtx, employeeID)
		if err != nil {
			return fmt.Errorf("get employee attendance quotas from attendance service: %w", err)
		}

		return nil
	})

	if s.edSales != nil {
		eg.Go(func() error {
			var err error
			edSales, edSalesChecked, err = s.edSales.EmployeeMonthRecords(gCtx, email, employeeID, month, requireChecked)
			if err != nil {
				return fmt.Errorf("get employee ED sales: %w", err)
			}

			return nil
		})
	}

	if err := eg.Wait(); err != nil {
		return Salary{}, fmt.Errorf("wait for get salary: %w", err)
	}

	monthStartTime, _ := timex.BeginningOfDate(monthDateFrom.String())

	quotaExtraInfos := make([]ExtraInfo, 0, len(quotas))
	for _, q := range quotas {
		quotaExtraInfos = append(quotaExtraInfos, ExtraInfo{
			EmployeeID:  employeeID,
			Month:       month,
			Title:       fmt.Sprintf("Sisa %s", q.AttendanceType.Name),
			Description: fmt.Sprintf("%d hari", q.RemainingQuota),
			CreatedAt:   monthStartTime,
		})
	}
	extraInfos = append(quotaExtraInfos, extraInfos...)
	if !edSalesChecked {
		extraInfos = append(extraInfos, ExtraInfo{
			EmployeeID:  employeeID,
			Month:       month,
			Title:       edSalesUncheckedTitle,
			Description: "Retur penjualan belum bisa dicek ke Vmedis; bonus dihitung dari data retur terakhir.",
			CreatedAt:   monthStartTime,
		})
	}

	attendanceSummary := attendance.CreateEmployeeSummary(attendances)

	return s.calculateSalary(
		employee,
		attendanceSummary,
		leaveConversions,
		workLogs,
		edSales,
		staticComponents,
		additionalComponents,
		extraInfos,
	), nil
}

func (s *Service) calculateSalary(
	employee hris.Employee,
	attendanceSummary attendance.EmployeeSummary,
	leaveConversions []LeaveConversion,
	workLogs []hris.WorkLog,
	edSales []edsale.Record,
	staticComponents []StaticComponent,
	additionalComponents []AdditionalComponent,
	extraInfos []ExtraInfo,
) Salary {
	components := []Component{
		{
			Description: "Banyak shift jaga",
			Amount:      employee.ShiftFee,
			Multiplier:  decimal.NewFromInt(int64(attendanceSummary.WorkingDays)),
		},
		{
			Description: "Banyak jam lembur",
			Amount:      s.calculateHourlyOvertimeFee(employee.ShiftFee),
			Multiplier:  attendanceSummary.OvertimeHours,
		},
	}

	benefits := maps.Keys(attendanceSummary.DaysByBenefit)
	for _, benefit := range slices.Sorted(benefits) {
		components = append(components, Component{
			Description: benefit,
			Amount:      employee.ShiftFee,
			Multiplier:  decimal.NewFromInt(int64(attendanceSummary.DaysByBenefit[benefit])),
		})
	}

	components = append(components, leaveConversionComponents(employee.ShiftFee, leaveConversions)...)

	totalWorkUnits := decimal.Zero
	for _, workLog := range workLogs {
		for _, unit := range workLog.Units {
			totalWorkUnits = totalWorkUnits.Add(unit.WorkMultiplier)
		}
	}

	components = append(components, Component{
		Description: "Tes dan resep",
		Amount:      totalWorkUnits.Mul(workUnitFee),
		Multiplier:  decimal.NewFromInt(1),
	})

	components = append(components, edSalesComponents(edSales)...)

	for _, staticComponent := range staticComponents {
		components = append(components, staticComponent.ToComponent())
	}

	for _, additionalComponent := range additionalComponents {
		components = append(components, additionalComponent.ToComponent())
	}

	return Salary{
		Components: components,
		ExtraInfos: extraInfos,
	}
}

// edSalesUncheckedTitle is the title of the extra info added when the ED
// sales' returns couldn't be checked.
const edSalesUncheckedTitle = "Bonus penjualan ED"

// edSalesDescription is the description of the ED sales bonus component.
// The dashboard links the component to the ED sales page by it.
const edSalesDescription = "Bonus penjualan ED"

// edSalesComponents returns the ED sales bonus: the sum of the sales' bases
// times the bonus rate. Sales with different rates (the rate changed during
// the month) get a component each. None without sales.
func edSalesComponents(records []edsale.Record) []Component {
	lines := edsale.BonusLines(records)

	components := make([]Component, 0, len(lines))
	for _, line := range lines {
		if !line.Base.IsPositive() {
			continue
		}

		description := edSalesDescription
		if len(lines) > 1 {
			description = fmt.Sprintf("%s (%s%%)", edSalesDescription, line.Rate.Mul(decimal.NewFromInt(100)).String())
		}

		components = append(components, Component{
			Description: description,
			Amount:      line.Base,
			Multiplier:  line.Rate,
		})
	}

	return components
}

// calculateHourlyOvertimeFee returns (shiftFee + 10.000) / 7.
// This is an existing formula.
func (*Service) calculateHourlyOvertimeFee(shiftFee decimal.Decimal) decimal.Decimal {
	return shiftFee.Add(decimal.NewFromInt(10_000)).Div(decimal.NewFromInt(7)).RoundUp(0)
}

func (s *Service) GetEmployeeStaticComponents(ctx context.Context, employeeID int64) ([]StaticComponent, error) {
	return s.db.GetEmployeeStaticComponents(ctx, employeeID)
}

func (s *Service) CreateStaticComponent(ctx context.Context, employeeID int64, component Component) (StaticComponent, error) {
	return s.db.CreateStaticComponent(ctx, employeeID, component)
}

func (s *Service) DeleteStaticComponent(ctx context.Context, employeeID int64, id int64) error {
	return s.db.DeleteStaticComponent(ctx, employeeID, id)
}

func (s *Service) GetEmployeeAdditionalComponents(ctx context.Context, employeeID int64, month timex.Month) ([]AdditionalComponent, error) {
	return s.db.GetEmployeeAdditionalComponents(ctx, employeeID, month)
}

func (s *Service) CreateAdditionalComponent(ctx context.Context, employeeID int64, month timex.Month, component Component) (AdditionalComponent, error) {
	return s.db.CreateAdditionalComponent(ctx, employeeID, month, component)
}

func (s *Service) BulkCreateAdditionalComponents(ctx context.Context, request BulkCreateAdditionalComponentRequest) ([]AdditionalComponent, error) {
	if err := validatorx.Validate(request); err != nil {
		return nil, fmt.Errorf("invalid request: %w", err)
	}

	component := Component{
		Description: request.Component.Description,
		Amount:      request.Component.Amount,
		Multiplier:  request.Component.Multiplier,
	}

	// Validate the component
	if err := validatorx.Validate(component); err != nil {
		return nil, fmt.Errorf("invalid component: %w", err)
	}

	// Get only the requested employees to validate they exist
	employees, err := s.hrisService.GetEmployeesByIDs(ctx, request.EmployeeIDs)
	if err != nil {
		return nil, fmt.Errorf("get employees by ids: %w", err)
	}

	// Verify all requested employee IDs were found
	if len(employees) != len(request.EmployeeIDs) {
		// Create a map of found employee IDs
		foundIDs := make(map[int64]bool)
		for _, emp := range employees {
			foundIDs[emp.ID] = true
		}

		// Find which IDs are missing
		var missingIDs []int64
		for _, empID := range request.EmployeeIDs {
			if !foundIDs[empID] {
				missingIDs = append(missingIDs, empID)
			}
		}

		return nil, fmt.Errorf("employee IDs not found: %v", missingIDs)
	}

	// All employees exist, proceed with bulk creation
	created, err := s.db.BulkCreateAdditionalComponents(ctx, request.EmployeeIDs, request.Month, component)
	if err != nil {
		return nil, fmt.Errorf("bulk create additional components: %w", err)
	}

	return created, nil
}

func (s *Service) GetEmployeeExtraInfos(ctx context.Context, employeeID int64, month timex.Month) ([]ExtraInfo, error) {
	return s.db.GetEmployeeExtraInfos(ctx, employeeID, month)
}

func (s *Service) CreateExtraInfo(ctx context.Context, employeeID int64, month timex.Month, request CreateExtraInfoRequest) (ExtraInfo, error) {
	if err := validatorx.Validate(request); err != nil {
		return ExtraInfo{}, fmt.Errorf("invalid request: %w", err)
	}

	return s.db.CreateExtraInfo(ctx, employeeID, month, request.Title, request.Description)
}

func (s *Service) DeleteExtraInfo(ctx context.Context, employeeID int64, month timex.Month, id int64) error {
	return s.db.DeleteExtraInfo(ctx, employeeID, month, id)
}

func (s *Service) GetSnapshots(ctx context.Context, request GetSnapshotsRequest) ([]Snapshot, error) {
	return s.db.GetSnapshots(ctx, request)
}

func (s *Service) GetSnapshot(ctx context.Context, id int64) (Snapshot, error) {
	return s.db.GetSnapshot(ctx, id)
}

// CreateSnapshot freezes the employee's salary of the month. It is refused
// (edsale.ErrReturnsUnchecked) when the ED sales' returns can't be checked
// with vmedis-proxy-api as email, so a bonus is never frozen on unchecked
// data. Leave converted or cancelled while the salary is calculated makes it
// start over, so the days deducted always equal the days paid. So does a debt
// deduction added or deleted meanwhile.
func (s *Service) CreateSnapshot(ctx context.Context, email string, request CreateSnapshotRequest) (Snapshot, error) {
	if err := validatorx.Validate(request); err != nil {
		return Snapshot{}, fmt.Errorf("invalid request: %w", err)
	}

	var changed error
	for range createSnapshotAttempts {
		deductionID, err := s.db.getDebtDeductionID(ctx, s.db.db, request.EmployeeID, request.Month)
		if err != nil {
			return Snapshot{}, err
		}

		conversions, err := s.db.GetEmployeeLeaveConversions(ctx, request.EmployeeID, request.Month)
		if err != nil {
			return Snapshot{}, fmt.Errorf("get employee leave conversions from db: %w", err)
		}

		salary, err := s.getSalary(ctx, email, request.EmployeeID, request.Month, conversions, true)
		if err != nil {
			return Snapshot{}, fmt.Errorf("get salary: %w", err)
		}

		snapshot, err := s.db.CreateSnapshot(ctx, request.EmployeeID, request.Month, salary, conversions, deductionID)
		if errors.Is(err, errLeaveConversionsChanged) || errors.Is(err, ErrEmployeeDebtChanging) {
			changed = err
			continue
		}
		if err != nil {
			return Snapshot{}, fmt.Errorf("create salary snapshot in db: %w", err)
		}

		return snapshot, nil
	}

	return Snapshot{}, fmt.Errorf("create salary snapshot: %w", changed)
}

func (s *Service) DeleteSnapshot(ctx context.Context, id int64) error {
	return s.db.DeleteSnapshot(ctx, id)
}
