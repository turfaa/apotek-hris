package edsale

import (
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/turfaa/apotek-hris/pkg/httpx"
	"github.com/turfaa/apotek-hris/pkg/timex"
)

const (
	// headerEmail is the logged-in user's email, set by the dashboard.
	headerEmail = "X-Email"
	// headerName is the logged-in user's name, URL-encoded, set by the
	// dashboard.
	headerName = "X-Name"
)

// Handler serves the ED sales API.
type Handler struct {
	service *Service
}

func NewHandler(service *Service) *Handler {
	return &Handler{service: service}
}

func (h *Handler) RegisterRoutes(r chi.Router) {
	r.Route("/ed-sales", func(r chi.Router) {
		r.Get("/", h.GetMonth)
		r.Post("/", h.Create)
		r.Get("/candidates", h.SearchCandidates)
		r.Get("/vmedis-accounts", h.GetSalesAccounts)
		r.Delete("/{id}", h.Delete)
		r.Put("/{id}/recipient", h.ChangeRecipient)
	})
}

// GetMonth answers GET /ed-sales?month=YYYY-MM[&employeeID=].
func (h *Handler) GetMonth(w http.ResponseWriter, r *http.Request) {
	month, err := timex.NewMonthFromString(r.URL.Query().Get("month"))
	if err != nil {
		writeError(w, badRequest("invalid_request", "month must be YYYY-MM"))
		return
	}

	var employeeID *int64
	if raw := r.URL.Query().Get("employeeID"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			writeError(w, badRequest("invalid_request", "employeeID must be a number"))
			return
		}
		employeeID = &id
	}

	report, err := h.service.GetMonth(r.Context(), r.Header.Get(headerEmail), month, employeeID)
	if err != nil {
		writeError(w, err)
		return
	}

	httpx.Ok(w, report)
}

// SearchCandidates answers GET /ed-sales/candidates?q=&from=&until=[&discounted=false][&limit=&offset=].
// Only discounted lines unless discounted is false.
func (h *Handler) SearchCandidates(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("from") == "" || q.Get("until") == "" {
		writeError(w, badRequest("invalid_request", "from and until (YYYY-MM-DD) are required"))
		return
	}

	discountedOnly := true
	if raw := q.Get("discounted"); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			writeError(w, badRequest("invalid_request", "discounted must be true or false"))
			return
		}
		discountedOnly = v
	}

	limit := candidateDefaultLimit
	if raw := q.Get("limit"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > candidateMaxLimit {
			writeError(w, badRequest("invalid_request", "limit must be 1 to "+strconv.Itoa(candidateMaxLimit)))
			return
		}
		limit = v
	}

	offset := 0
	if raw := q.Get("offset"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 0 {
			writeError(w, badRequest("invalid_request", "offset must be 0 or more"))
			return
		}
		offset = v
	}

	res, err := h.service.SearchCandidates(r.Context(), r.Header.Get(headerEmail), strings.TrimSpace(q.Get("q")), q.Get("from"), q.Get("until"), discountedOnly, limit, offset)
	if err != nil {
		writeError(w, err)
		return
	}

	httpx.Ok(w, res)
}

// Create answers POST /ed-sales.
func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	actor, err := actorFrom(r)
	if err != nil {
		writeError(w, err)
		return
	}

	var req CreateRequest
	if err := json.UnmarshalRead(r.Body, &req); err != nil {
		writeError(w, badRequest("invalid_request", err.Error()))
		return
	}

	records, err := h.service.Create(r.Context(), actor, req)
	if err != nil {
		writeError(w, err)
		return
	}

	httpx.Status(w, map[string][]Record{"records": records}, http.StatusCreated)
}

// Delete answers DELETE /ed-sales/{id}.
func (h *Handler) Delete(w http.ResponseWriter, r *http.Request) {
	actor, err := actorFrom(r)
	if err != nil {
		writeError(w, err)
		return
	}

	id, err := idFrom(r)
	if err != nil {
		writeError(w, err)
		return
	}

	if err := h.service.Delete(r.Context(), actor, id); err != nil {
		writeError(w, err)
		return
	}

	httpx.Ok(w, map[string]string{"message": "penjualan ED dihapus"})
}

// ChangeRecipient answers PUT /ed-sales/{id}/recipient.
func (h *Handler) ChangeRecipient(w http.ResponseWriter, r *http.Request) {
	actor, err := actorFrom(r)
	if err != nil {
		writeError(w, err)
		return
	}

	id, err := idFrom(r)
	if err != nil {
		writeError(w, err)
		return
	}

	var req ChangeRecipientRequest
	if err := json.UnmarshalRead(r.Body, &req); err != nil {
		writeError(w, badRequest("invalid_request", err.Error()))
		return
	}

	record, err := h.service.ChangeRecipient(r.Context(), actor, id, req)
	if err != nil {
		writeError(w, err)
		return
	}

	httpx.Ok(w, record)
}

// GetSalesAccounts answers GET /ed-sales/vmedis-accounts.
func (h *Handler) GetSalesAccounts(w http.ResponseWriter, r *http.Request) {
	accounts, err := h.service.GetSalesAccounts(r.Context(), r.Header.Get(headerEmail))
	if err != nil {
		writeError(w, err)
		return
	}

	httpx.Ok(w, accounts)
}

func actorFrom(r *http.Request) (Actor, error) {
	email := strings.TrimSpace(r.Header.Get(headerEmail))
	if email == "" {
		return Actor{}, badRequest("missing_email", "missing X-Email header")
	}

	name := email
	if raw := r.Header.Get(headerName); raw != "" {
		if decoded, err := url.QueryUnescape(raw); err == nil && strings.TrimSpace(decoded) != "" {
			name = strings.TrimSpace(decoded)
		}
	}

	return Actor{Email: email, Name: name}, nil
}

func idFrom(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, badRequest("invalid_request", "id must be a positive number")
	}
	return id, nil
}

func writeError(w http.ResponseWriter, err error) {
	var apiErr *Error
	if errors.As(err, &apiErr) {
		httpx.Status(w, apiErr, apiErr.Status)
		return
	}

	httpx.Error(w, err, http.StatusInternalServerError)
}
