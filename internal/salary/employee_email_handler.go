package salary

import (
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/turfaa/apotek-hris/pkg/httpx"
)

// GetEmployeeEmail returns an employee's e-mail address.
func (h *Handler) GetEmployeeEmail(w http.ResponseWriter, r *http.Request) {
	employeeID, err := strconv.ParseInt(chi.URLParam(r, "employeeID"), 10, 64)
	if err != nil {
		httpx.Error(w, err, http.StatusBadRequest)
		return
	}

	email, err := h.service.GetEmployeeEmail(r.Context(), employeeID)
	if err != nil {
		employeeEmailError(w, err)
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	httpx.Ok(w, email)
}

// PutEmployeeEmail sets an employee's e-mail address.
func (h *Handler) PutEmployeeEmail(w http.ResponseWriter, r *http.Request) {
	employeeID, err := strconv.ParseInt(chi.URLParam(r, "employeeID"), 10, 64)
	if err != nil {
		httpx.Error(w, err, http.StatusBadRequest)
		return
	}

	var req PutEmployeeEmailRequest
	if err := json.UnmarshalRead(r.Body, &req); err != nil {
		httpx.Error(w, fmt.Errorf("parse request: %w", err), http.StatusBadRequest)
		return
	}

	email, err := h.service.PutEmployeeEmail(r.Context(), employeeID, req)
	if err != nil {
		employeeEmailError(w, err)
		return
	}

	httpx.Ok(w, email)
}

// DeleteEmployeeEmail removes an employee's e-mail address.
func (h *Handler) DeleteEmployeeEmail(w http.ResponseWriter, r *http.Request) {
	employeeID, err := strconv.ParseInt(chi.URLParam(r, "employeeID"), 10, 64)
	if err != nil {
		httpx.Error(w, err, http.StatusBadRequest)
		return
	}

	if err := h.service.DeleteEmployeeEmail(r.Context(), employeeID); err != nil {
		employeeEmailError(w, err)
		return
	}

	httpx.Ok(w, map[string]string{"message": "successfully deleted the email"})
}

func employeeEmailError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrInvalidEmployeeEmail):
		httpx.Error(w, ErrInvalidEmployeeEmail, http.StatusBadRequest)
	case errors.Is(err, sql.ErrNoRows):
		httpx.Error(w, errors.New("email or employee not found"), http.StatusNotFound)
	default:
		httpx.Error(w, err, http.StatusInternalServerError)
	}
}
