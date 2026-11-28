package salary

import (
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/turfaa/apotek-hris/internal/salary/bifast"
	"github.com/turfaa/apotek-hris/internal/salary/payslip"
	"github.com/turfaa/apotek-hris/pkg/httpx"
	"github.com/turfaa/apotek-hris/pkg/timex"
)

// GetBIFASTPreview previews the OCBC BI-FAST transfer file of a month,
// optionally of one employee.
func (h *Handler) GetBIFASTPreview(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()

	month, err := timex.NewMonthFromString(query.Get("month"))
	if err != nil {
		httpx.Error(w, fmt.Errorf("parse month: %w", err), http.StatusBadRequest)
		return
	}

	var employeeID *int64
	if employeeIDStr := query.Get("employeeID"); employeeIDStr != "" {
		id, err := strconv.ParseInt(employeeIDStr, 10, 64)
		if err != nil {
			httpx.Error(w, fmt.Errorf("parse employee ID: %w", err), http.StatusBadRequest)
			return
		}
		employeeID = &id
	}

	preview, err := h.service.PreviewBIFAST(r.Context(), month, employeeID, time.Now())
	if err != nil {
		bifastError(w, err)
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	httpx.Ok(w, preview)
}

// PostBIFASTFile downloads the OCBC BI-FAST transfer file of the employees'
// salaries of a month.
func (h *Handler) PostBIFASTFile(w http.ResponseWriter, r *http.Request) {
	var req RenderBIFASTRequest
	if err := json.UnmarshalRead(r.Body, &req); err != nil {
		httpx.Error(w, fmt.Errorf("parse request: %w", err), http.StatusBadRequest)
		return
	}
	if req.Month.Month < 1 || req.Month.Month > 12 {
		httpx.Error(w, errors.New("month is required"), http.StatusBadRequest)
		return
	}
	if len(req.EmployeeIDs) == 0 {
		httpx.Error(w, errors.New("employeeIDs must not be empty"), http.StatusBadRequest)
		return
	}

	file, err := h.service.RenderBIFAST(r.Context(), req, time.Now())
	if err != nil {
		bifastError(w, err)
		return
	}

	LogBIFASTDownload(r.Context(), strings.TrimSpace(r.Header.Get("X-Email")), req.Month, file)

	w.Header().Set("Content-Type", "text/plain; charset=us-ascii")
	w.Header().Set("Content-Disposition", payslip.ContentDisposition(file.Filename))
	w.Header().Set("Content-Length", strconv.Itoa(len(file.Content)))
	// The file carries salaries and account numbers: never keep it in a cache.
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(file.Content)
}

// GetBIFASTParticipants lists the banks on OCBC's BI-FAST participant list.
func (h *Handler) GetBIFASTParticipants(w http.ResponseWriter, r *http.Request) {
	httpx.Ok(w, bifast.Participants())
}

// GetBankAccounts lists every employee's bank account.
func (h *Handler) GetBankAccounts(w http.ResponseWriter, r *http.Request) {
	accounts, err := h.service.GetBankAccounts(r.Context())
	if err != nil {
		bankAccountError(w, err)
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	httpx.Ok(w, accounts)
}

// GetBankAccount returns an employee's bank account.
func (h *Handler) GetBankAccount(w http.ResponseWriter, r *http.Request) {
	employeeID, err := strconv.ParseInt(chi.URLParam(r, "employeeID"), 10, 64)
	if err != nil {
		httpx.Error(w, err, http.StatusBadRequest)
		return
	}

	account, err := h.service.GetBankAccount(r.Context(), employeeID)
	if err != nil {
		bankAccountError(w, err)
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	httpx.Ok(w, account)
}

// PutBankAccount sets an employee's bank account.
func (h *Handler) PutBankAccount(w http.ResponseWriter, r *http.Request) {
	employeeID, err := strconv.ParseInt(chi.URLParam(r, "employeeID"), 10, 64)
	if err != nil {
		httpx.Error(w, err, http.StatusBadRequest)
		return
	}

	var req PutBankAccountRequest
	if err := json.UnmarshalRead(r.Body, &req); err != nil {
		httpx.Error(w, fmt.Errorf("parse request: %w", err), http.StatusBadRequest)
		return
	}

	account, err := h.service.PutBankAccount(r.Context(), employeeID, req)
	if err != nil {
		bankAccountError(w, err)
		return
	}

	httpx.Ok(w, account)
}

// DeleteBankAccount removes an employee's bank account.
func (h *Handler) DeleteBankAccount(w http.ResponseWriter, r *http.Request) {
	employeeID, err := strconv.ParseInt(chi.URLParam(r, "employeeID"), 10, 64)
	if err != nil {
		httpx.Error(w, err, http.StatusBadRequest)
		return
	}

	if err := h.service.DeleteBankAccount(r.Context(), employeeID); err != nil {
		bankAccountError(w, err)
		return
	}

	httpx.Ok(w, map[string]string{"message": "successfully deleted the bank account"})
}

// bifastSelectionResponse is the 422 body: the message and each employee
// that cannot be paid.
type bifastSelectionResponse struct {
	Message   string          `json:"message"`
	Employees []BIFASTProblem `json:"employees"`
}

func bifastError(w http.ResponseWriter, err error) {
	if selection, ok := errors.AsType[*BIFASTSelectionError](err); ok {
		httpx.Status(w, bifastSelectionResponse{Message: selection.Error(), Employees: selection.Problems}, http.StatusUnprocessableEntity)
		return
	}

	switch {
	case errors.Is(err, bifast.ErrNotConfigured):
		httpx.Error(w, bifast.ErrNotConfigured, http.StatusServiceUnavailable)
	case errors.Is(err, ErrNoSnapshots):
		httpx.Error(w, ErrNoSnapshots, http.StatusNotFound)
	case errors.Is(err, ErrBIFASTDuplicates):
		httpx.Error(w, ErrBIFASTDuplicates, http.StatusConflict)
	default:
		httpx.Error(w, err, http.StatusInternalServerError)
	}
}

func bankAccountError(w http.ResponseWriter, err error) {
	if invalid, ok := errors.AsType[*BankAccountError](err); ok {
		httpx.Error(w, invalid, http.StatusBadRequest)
		return
	}

	switch {
	case errors.Is(err, sql.ErrNoRows):
		httpx.Error(w, errors.New("bank account or employee not found"), http.StatusNotFound)
	default:
		httpx.Error(w, err, http.StatusInternalServerError)
	}
}
