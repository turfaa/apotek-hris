package salary

import (
	"encoding/json/v2"
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/turfaa/apotek-hris/pkg/httpx"
	"github.com/turfaa/apotek-hris/pkg/timex"
)

// GetLeaveConversions answers GET /salary/leave-conversions?month=YYYY-MM.
func (h *Handler) GetLeaveConversions(w http.ResponseWriter, r *http.Request) {
	month, err := timex.NewMonthFromString(r.URL.Query().Get("month"))
	if err != nil {
		leaveConversionError(w, invalidLeaveConversion("month must be YYYY-MM"))
		return
	}

	res, err := h.service.GetLeaveConversions(r.Context(), month)
	if err != nil {
		leaveConversionError(w, err)
		return
	}

	httpx.Ok(w, res)
}

// CreateLeaveConversions answers POST /salary/leave-conversions.
func (h *Handler) CreateLeaveConversions(w http.ResponseWriter, r *http.Request) {
	actor, err := leaveConversionActor(r)
	if err != nil {
		leaveConversionError(w, err)
		return
	}

	var req CreateLeaveConversionsRequest
	if err := json.UnmarshalRead(r.Body, &req); err != nil {
		leaveConversionError(w, invalidLeaveConversion(err.Error()))
		return
	}

	conversions, err := h.service.CreateLeaveConversions(r.Context(), req, actor)
	if err != nil {
		leaveConversionError(w, err)
		return
	}

	httpx.Status(w, LeaveConversions{Conversions: conversions}, http.StatusCreated)
}

// DeleteLeaveConversion answers DELETE /salary/leave-conversions/{id}.
func (h *Handler) DeleteLeaveConversion(w http.ResponseWriter, r *http.Request) {
	actor, err := leaveConversionActor(r)
	if err != nil {
		leaveConversionError(w, err)
		return
	}

	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		leaveConversionError(w, invalidLeaveConversion("id must be a number"))
		return
	}

	if err := h.service.DeleteLeaveConversion(r.Context(), id, actor); err != nil {
		leaveConversionError(w, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// leaveConversionActor returns the dashboard user making the request. The
// name defaults to the email.
func leaveConversionActor(r *http.Request) (JournalPoster, error) {
	actor := journalPosterFrom(r)
	if actor.Email == "" {
		return JournalPoster{}, &LeaveConversionError{Status: http.StatusBadRequest, Code: "missing_email", Message: "missing X-Email header"}
	}
	if actor.Name == "" {
		actor.Name = actor.Email
	}
	return actor, nil
}

func leaveConversionError(w http.ResponseWriter, err error) {
	var conversionErr *LeaveConversionError
	if errors.As(err, &conversionErr) {
		httpx.Status(w, conversionErr, conversionErr.Status)
		return
	}

	httpx.Error(w, err, http.StatusInternalServerError)
}
