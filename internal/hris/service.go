package hris

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/turfaa/apotek-hris/pkg/validatorx"

	"github.com/jmoiron/sqlx"
	bifast "github.com/turfaa/ocbc-bifast-generator"
)

var (
	ErrWorkLogNotFound = errors.New("work log not found")

	// ErrVmedisNameTaken is returned when a Vmedis salesman name or cashier
	// username is already linked to another employee.
	ErrVmedisNameTaken = errors.New("nama Sales atau username Kasir Vmedis ini sudah dipakai karyawan lain")
)

type Service struct {
	db *DB
}

func NewService(db *sqlx.DB) *Service {
	return &Service{db: &DB{db: db}}
}

func (s *Service) GetEmployee(ctx context.Context, employeeID int64) (Employee, error) {
	employee, err := s.db.GetEmployee(ctx, employeeID)
	if err != nil {
		return Employee{}, fmt.Errorf("get employee from db: %w", err)
	}

	return employee, nil
}

func (s *Service) GetEmployees(ctx context.Context) ([]Employee, error) {
	employees, err := s.db.GetEmployees(ctx)
	if err != nil {
		return []Employee{}, fmt.Errorf("get employees from db: %w", err)
	}

	return employees, nil
}

func (s *Service) GetEmployeesByIDs(ctx context.Context, ids []int64) ([]Employee, error) {
	employees, err := s.db.GetEmployeesByIDs(ctx, ids)
	if err != nil {
		return []Employee{}, fmt.Errorf("get employees by ids from db: %w", err)
	}

	return employees, nil
}

// ErrInvalidEmail is returned for an e-mail address that is not valid.
var ErrInvalidEmail = errors.New("alamat email tidak valid")

// normalizeEmail trims an address, unless it is nil, and checks it, unless it
// is empty. It uses the rule of OCBC's transfer file, so that a saved address
// can never make a month's file fail.
func normalizeEmail(email *string) (*string, error) {
	if email == nil {
		return nil, nil
	}

	address := strings.TrimSpace(*email)
	if address != "" && !bifast.ValidEmail(address) {
		return nil, ErrInvalidEmail
	}

	return &address, nil
}

func (s *Service) CreateEmployee(ctx context.Context, request CreateEmployeeRequest) (Employee, error) {
	if err := validatorx.Validate(request); err != nil {
		return Employee{}, fmt.Errorf("invalid request: %w", err)
	}
	email, err := normalizeEmail(request.Email)
	if err != nil {
		return Employee{}, err
	}
	request.Email = email

	employee, err := s.db.CreateEmployee(ctx, request)
	if err != nil {
		return Employee{}, fmt.Errorf("create employee in db: %w", err)
	}

	return employee, nil
}

func (s *Service) UpdateEmployee(ctx context.Context, employeeID int64, request UpdateEmployeeRequest) (Employee, error) {
	if err := validatorx.Validate(request); err != nil {
		return Employee{}, fmt.Errorf("invalid request: %w", err)
	}
	email, err := normalizeEmail(request.Email)
	if err != nil {
		return Employee{}, err
	}
	request.Email = email

	employee, err := s.db.UpdateEmployee(ctx, employeeID, request)
	if err != nil {
		return Employee{}, fmt.Errorf("update employee in db: %w", err)
	}

	return employee, nil
}

func (s *Service) GetWorkTypes(ctx context.Context) ([]WorkType, error) {
	workTypes, err := s.db.GetWorkTypes(ctx)
	if err != nil {
		return []WorkType{}, fmt.Errorf("get work types from db: %w", err)
	}

	return workTypes, nil
}

func (s *Service) CreateWorkType(ctx context.Context, request CreateWorkTypeRequest) (WorkType, error) {
	if err := validatorx.Validate(request); err != nil {
		return WorkType{}, fmt.Errorf("invalid request: %w", err)
	}

	workType, err := s.db.CreateWorkType(ctx, request)
	if err != nil {
		return WorkType{}, fmt.Errorf("create work type in db: %w", err)
	}

	return workType, nil
}

func (s *Service) GetWorkLogsBetween(ctx context.Context, startDate time.Time, endDate time.Time) ([]WorkLog, error) {
	workLogs, err := s.db.GetWorkLogsBetween(ctx, startDate, endDate)
	if err != nil {
		return []WorkLog{}, fmt.Errorf("get work logs from db: %w", err)
	}

	return workLogs, nil
}

// ListWorkLogs returns the work logs matching filter and how many match.
func (s *Service) ListWorkLogs(ctx context.Context, filter WorkLogFilter) ([]WorkLog, int, error) {
	workLogs, total, err := s.db.ListWorkLogs(ctx, filter)
	if err != nil {
		return []WorkLog{}, 0, fmt.Errorf("list work logs from db: %w", err)
	}

	return workLogs, total, nil
}

func (s *Service) GetEmployeeWorkLogsBetween(ctx context.Context, employeeID int64, startDate time.Time, endDate time.Time) ([]WorkLog, error) {
	workLogs, err := s.db.GetEmployeeWorkLogsBetween(ctx, employeeID, startDate, endDate)
	if err != nil {
		return []WorkLog{}, fmt.Errorf("get employee work logs from db: %w", err)
	}

	return workLogs, nil
}

func (s *Service) GetWorkLog(ctx context.Context, workLogID int64) (WorkLog, error) {
	workLog, err := s.db.GetWorkLog(ctx, workLogID)
	if err != nil {
		return WorkLog{}, fmt.Errorf("get work log from db: %w", err)
	}

	return workLog, nil
}

func (s *Service) CreateWorkLog(ctx context.Context, request CreateWorkLogRequest) (WorkLog, error) {
	if err := validatorx.Validate(request); err != nil {
		return WorkLog{}, fmt.Errorf("invalid request: %w", err)
	}

	workLog, err := s.db.CreateWorkLog(ctx, request)
	if err != nil {
		return WorkLog{}, fmt.Errorf("create work log in db: %w", err)
	}

	return workLog, nil
}

func (s *Service) DeleteWorkLog(ctx context.Context, workLogID, employeeID int64) error {
	// Verify that the work log exists and is not deleted
	_, err := s.db.GetWorkLog(ctx, workLogID)
	if err != nil {
		return fmt.Errorf("get work log: %w", err)
	}

	if err := s.db.DeleteWorkLog(ctx, workLogID, employeeID); err != nil {
		return fmt.Errorf("delete work log: %w", err)
	}

	return nil
}
