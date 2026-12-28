package hris

import (
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/turfaa/apotek-hris/internal/hris/templates"
	"github.com/turfaa/apotek-hris/pkg/httpx"
	"github.com/turfaa/apotek-hris/pkg/timex"
	"github.com/turfaa/apotek-hris/pkg/validatorx"

	"github.com/go-chi/chi/v5"
)

const (
	headerEmployeeID = "X-Employee-ID"
	headerTotalCount = "X-Total-Count"
)

var (
	ErrMissingEmployeeID = errors.New("missing employee ID in header")
	ErrInvalidEmployeeID = errors.New("invalid employee ID in header")
)

type Handler struct {
	service *Service
}

func NewHandler(service *Service) *Handler {
	return &Handler{service: service}
}

func (h *Handler) GetEmployees(w http.ResponseWriter, r *http.Request) {
	employees, err := h.service.GetEmployees(r.Context())
	if err != nil {
		httpServiceError(w, err)
		return
	}

	httpx.Ok(w, employees)
}

func (h *Handler) CreateEmployee(w http.ResponseWriter, r *http.Request) {
	var req CreateEmployeeRequest
	if err := json.UnmarshalRead(r.Body, &req); err != nil {
		httpx.Error(w, err, http.StatusBadRequest)
		return
	}

	employee, err := h.service.CreateEmployee(r.Context(), req)
	if err != nil {
		httpServiceError(w, err)
		return
	}

	httpx.Ok(w, employee)
}

func (h *Handler) GetEmployee(w http.ResponseWriter, r *http.Request) {
	employeeID, err := employeeIDFromURL(r)
	if err != nil {
		httpx.Error(w, err, http.StatusBadRequest)
		return
	}

	employee, err := h.service.GetEmployee(r.Context(), employeeID)
	if err != nil {
		httpServiceError(w, err)
		return
	}

	httpx.Ok(w, employee)
}

func (h *Handler) UpdateEmployee(w http.ResponseWriter, r *http.Request) {
	employeeID, err := employeeIDFromURL(r)
	if err != nil {
		httpx.Error(w, err, http.StatusBadRequest)
		return
	}

	var req UpdateEmployeeRequest
	if err := json.UnmarshalRead(r.Body, &req); err != nil {
		httpx.Error(w, err, http.StatusBadRequest)
		return
	}

	employee, err := h.service.UpdateEmployee(r.Context(), employeeID, req)
	if err != nil {
		httpServiceError(w, err)
		return
	}

	httpx.Ok(w, employee)
}

func employeeIDFromURL(r *http.Request) (int64, error) {
	employeeIDStr := chi.URLParam(r, "employeeID")
	if employeeIDStr == "" {
		return 0, errors.New("employeeID is required")
	}

	return strconv.ParseInt(employeeIDStr, 10, 64)
}

func (h *Handler) GetWorkTypes(w http.ResponseWriter, r *http.Request) {
	workTypes, err := h.service.GetWorkTypes(r.Context())
	if err != nil {
		httpServiceError(w, err)
		return
	}

	httpx.Ok(w, workTypes)
}

func (h *Handler) CreateWorkType(w http.ResponseWriter, r *http.Request) {
	var req CreateWorkTypeRequest
	if err := json.UnmarshalRead(r.Body, &req); err != nil {
		httpx.Error(w, err, http.StatusBadRequest)
		return
	}

	workType, err := h.service.CreateWorkType(r.Context(), req)
	if err != nil {
		httpServiceError(w, err)
		return
	}

	httpx.Ok(w, workType)
}

func (h *Handler) GetWorkLogs(w http.ResponseWriter, r *http.Request) {
	from, to, err := timex.GetTimeRangeFromQuery(r)
	if err != nil {
		httpx.Error(w, err, http.StatusBadRequest)
		return
	}

	filter := WorkLogFilter{From: from, To: to}
	if filter.EmployeeID, err = parseOptionalInt64Query(r, "employeeID"); err != nil {
		httpx.Error(w, err, http.StatusBadRequest)
		return
	}
	if filter.Page, err = parseWorkLogPage(r); err != nil {
		httpx.Error(w, err, http.StatusBadRequest)
		return
	}

	workLogs, total, err := h.service.ListWorkLogs(r.Context(), filter)
	if err != nil {
		httpServiceError(w, err)
		return
	}

	// The body stays a bare array, as callers without paging expect, so a
	// paged list sends its total in a header.
	if filter.Page != nil {
		w.Header().Set(headerTotalCount, strconv.Itoa(total))
	}
	httpx.Ok(w, workLogs)
}

// parseWorkLogPage returns the page asked for by the page and pageSize query
// parameters, or nil when neither is set.
func parseWorkLogPage(r *http.Request) (*PageRequest, error) {
	query := r.URL.Query()
	pageStr, sizeStr := query.Get("page"), query.Get("pageSize")
	if pageStr == "" && sizeStr == "" {
		return nil, nil
	}

	page := PageRequest{Number: 1, Size: DefaultWorkLogPageSize}
	if pageStr != "" {
		n, err := strconv.Atoi(pageStr)
		if err != nil || n < 1 {
			return nil, fmt.Errorf("page must be a positive integer, got %q", pageStr)
		}
		page.Number = n
	}
	if sizeStr != "" {
		n, err := strconv.Atoi(sizeStr)
		if err != nil || n < 1 || n > MaxWorkLogPageSize {
			return nil, fmt.Errorf("pageSize must be an integer from 1 to %d, got %q", MaxWorkLogPageSize, sizeStr)
		}
		page.Size = n
	}
	return &page, nil
}

func parseOptionalInt64Query(r *http.Request, name string) (*int64, error) {
	str := r.URL.Query().Get(name)
	if str == "" {
		return nil, nil
	}

	n, err := strconv.ParseInt(str, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("%s must be an integer, got %q", name, str)
	}
	return &n, nil
}

func (h *Handler) CreateWorkLog(w http.ResponseWriter, r *http.Request) {
	var req CreateWorkLogRequest
	if err := json.UnmarshalRead(r.Body, &req); err != nil {
		httpx.Error(w, err, http.StatusBadRequest)
		return
	}

	workLog, err := h.service.CreateWorkLog(r.Context(), req)
	if err != nil {
		httpServiceError(w, err)
		return
	}

	httpx.Ok(w, workLog)
}

func (h *Handler) PrintWorkLogForPatient(w http.ResponseWriter, r *http.Request) {
	workLogIDStr := chi.URLParam(r, "workLogID")
	if workLogIDStr == "" {
		httpx.Error(w, errors.New("workLogID is required"), http.StatusBadRequest)
		return
	}

	workLogID, err := strconv.ParseInt(workLogIDStr, 10, 64)
	if err != nil {
		httpx.Error(w, err, http.StatusBadRequest)
		return
	}

	workLog, err := h.service.GetWorkLog(r.Context(), workLogID)
	if err != nil {
		httpServiceError(w, err)
		return
	}

	units := make([]templates.WorkLogUnitForPatientData, len(workLog.Units))
	for i, unit := range workLog.Units {
		units[i] = templates.WorkLogUnitForPatientData{
			WorkType:    unit.WorkType.Name,
			WorkOutcome: unit.WorkOutcome,
			OutcomeUnit: unit.WorkType.OutcomeUnit,
			Notes:       unit.WorkType.Notes,
		}
	}

	httpx.Template(w, templates.WorkLogForPatient, templates.WorkLogForPatientData{
		PatientName:  workLog.PatientName,
		Place:        "Apotek Aulia Farma",
		EmployeeName: workLog.Employee.Name,
		Units:        units,
		Notes:        "Untuk hasil yang lebih akurat, silakan lakukan tes kembali di laboratorium terdekat.",
		Date:         timex.FormatDate(workLog.CreatedAt),
	})
}

func (h *Handler) DeleteWorkLog(w http.ResponseWriter, r *http.Request) {
	workLogIDStr := chi.URLParam(r, "workLogID")
	if workLogIDStr == "" {
		httpx.Error(w, errors.New("workLogID is required"), http.StatusBadRequest)
		return
	}

	workLogID, err := strconv.ParseInt(workLogIDStr, 10, 64)
	if err != nil {
		httpx.Error(w, err, http.StatusBadRequest)
		return
	}

	employeeIDStr := r.Header.Get(headerEmployeeID)
	if employeeIDStr == "" {
		httpx.Error(w, ErrMissingEmployeeID, http.StatusBadRequest)
		return
	}

	employeeID, err := strconv.ParseInt(employeeIDStr, 10, 64)
	if err != nil {
		httpx.Error(w, ErrInvalidEmployeeID, http.StatusBadRequest)
		return
	}

	if err := h.service.DeleteWorkLog(r.Context(), workLogID, employeeID); err != nil {
		httpServiceError(w, err)
		return
	}

	httpx.Ok(w, map[string]string{"message": "successfully deleted the work log"})
}

func httpServiceError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		httpx.Error(w, err, http.StatusNotFound)
	case errors.Is(err, ErrWorkLogNotFound):
		httpx.Error(w, err, http.StatusNotFound)
	case errors.Is(err, ErrVmedisNameTaken):
		httpx.Error(w, ErrVmedisNameTaken, http.StatusConflict)
	case errors.Is(err, ErrInvalidEmail):
		httpx.Error(w, ErrInvalidEmail, http.StatusBadRequest)
	case errors.As(err, &validatorx.ValidationErrors{}):
		httpx.Error(w, err, http.StatusBadRequest)
	default:
		httpx.Error(w, err, http.StatusInternalServerError)
	}
}
