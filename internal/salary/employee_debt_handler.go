package salary

import (
	"encoding/json/v2"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/turfaa/apotek-hris/pkg/httpx"
	"github.com/turfaa/apotek-hris/pkg/timex"
)

// employeeDebtsWriteTimeout outlasts the server's default write timeout: the
// journals are read from Vmedis first, behind the proxy's rate limit.
const employeeDebtsWriteTimeout = 65 * time.Second

// GetEmployeeDebts returns the employees' debts as of a salary month.
func (h *Handler) GetEmployeeDebts(w http.ResponseWriter, r *http.Request) {
	month, err := timex.NewMonthFromString(chi.URLParam(r, "month"))
	if err != nil {
		httpx.Error(w, err, http.StatusBadRequest)
		return
	}

	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(employeeDebtsWriteTimeout))

	debts, err := h.service.GetEmployeeDebts(r.Context(), strings.TrimSpace(r.Header.Get("X-Email")), month)
	if err != nil {
		employeeDebtError(w, r, err)
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	httpx.Ok(w, debts)
}

// SaveEmployeeDebts saves whose the journals are, and adds deductions.
func (h *Handler) SaveEmployeeDebts(w http.ResponseWriter, r *http.Request) {
	month, err := timex.NewMonthFromString(chi.URLParam(r, "month"))
	if err != nil {
		httpx.Error(w, err, http.StatusBadRequest)
		return
	}

	var req SaveEmployeeDebtsRequest
	if err := json.UnmarshalRead(r.Body, &req); err != nil {
		httpx.Error(w, err, http.StatusBadRequest)
		return
	}

	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(employeeDebtsWriteTimeout))

	debts, err := h.service.SaveEmployeeDebts(r.Context(), strings.TrimSpace(r.Header.Get("X-Email")), month, req)
	if err != nil {
		employeeDebtError(w, r, err)
		return
	}

	httpx.Ok(w, debts)
}

type employeeDebtConflictResponse struct {
	Message string               `json:"message"`
	Changes []EmployeeDebtChange `json:"changes,omitempty"`
}

func employeeDebtError(w http.ResponseWriter, r *http.Request, err error) {
	var requestErr *EmployeeDebtRequestError
	var conflictErr *EmployeeDebtConflictError

	switch {
	case errors.As(err, &requestErr):
		httpx.Error(w, requestErr, http.StatusBadRequest)
	case errors.As(err, &conflictErr):
		httpx.Status(w, employeeDebtConflictResponse{Message: conflictErr.Message, Changes: conflictErr.Changes}, http.StatusConflict)
	case errors.Is(err, ErrEmployeeDebtLedger):
		slog.WarnContext(r.Context(), "Reading employee debts from Vmedis", "error", err)
		httpx.Error(w, ErrEmployeeDebtLedger, http.StatusBadGateway)
	default:
		httpx.Error(w, err, http.StatusInternalServerError)
	}
}
