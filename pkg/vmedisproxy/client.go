// Package vmedisproxy calls vmedis-proxy-api, the service in front of Vmedis.
package vmedisproxy

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

const defaultTimeout = 2 * time.Minute

// Config configures the Client.
type Config struct {
	// BaseURL is the proxy's API root, e.g. http://backend-server.vmedis/api.
	BaseURL string `mapstructure:"base_url"`
}

// Client calls vmedis-proxy-api. Writes are sent once, never retried: the
// caller retries with the same idempotency key instead.
type Client struct {
	baseURL    string
	httpClient *http.Client
}

func New(config Config) *Client {
	return &Client{
		baseURL: strings.TrimRight(config.BaseURL, "/"),
		httpClient: &http.Client{
			Timeout: defaultTimeout,
			// Client spans, and the trace context, so the proxy's spans join
			// the trace of the HRIS request.
			Transport: otelhttp.NewTransport(http.DefaultTransport),
		},
	}
}

// Error is a response with a non-2xx status.
type Error struct {
	Status  int
	Message string
	// OutcomeUnknown is set when the proxy says Vmedis may have saved the
	// entry anyway (e.g. its save timed out).
	OutcomeUnknown bool
}

func (e *Error) Error() string {
	return fmt.Sprintf("vmedis-proxy responded %d: %s", e.Status, e.Message)
}

// OutcomeKnown reports whether err, from CreateJournalEntry, means for sure
// that nothing was saved: the proxy refused the request, or said Vmedis
// rejected it. Any other failure (a timeout, a lost connection, a 5xx without
// a known outcome) may have saved the entry.
func OutcomeKnown(err error) bool {
	var proxyErr *Error
	if !errors.As(err, &proxyErr) {
		return false
	}

	switch {
	case proxyErr.Status >= 400 && proxyErr.Status < 500:
		return true
	case proxyErr.Status == http.StatusBadGateway:
		return !proxyErr.OutcomeUnknown
	default:
		return false
	}
}

// IsStatus reports whether err is an Error with the status.
func IsStatus(err error, status int) bool {
	var proxyErr *Error
	return errors.As(err, &proxyErr) && proxyErr.Status == status
}

// CreateJournalEntryRequest is a journal entry to create in Vmedis: Amount
// moves from the credit account to the debit account.
type CreateJournalEntryRequest struct {
	// Date is YYYY-MM-DD.
	Date              string `json:"date"`
	Description       string `json:"description"`
	CreditAccountCode string `json:"creditAccountCode"`
	DebitAccountCode  string `json:"debitAccountCode"`
	// Amount is a decimal string of whole Rupiah.
	Amount string `json:"amount"`
}

// CreatedJournalEntry identifies a journal entry in Vmedis.
type CreatedJournalEntry struct {
	VoucherNo string `json:"voucherNo"`
	VmedisID  int64  `json:"vmedisId"`
	Replayed  bool   `json:"replayed"`
}

// CreateJournalEntry creates a journal entry in Vmedis, once per
// idempotencyKey. email is the X-Email the proxy authorises (as admin) and
// records.
func (c *Client) CreateJournalEntry(ctx context.Context, idempotencyKey, email string, req CreateJournalEntryRequest) (CreatedJournalEntry, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return CreatedJournalEntry{}, fmt.Errorf("marshal request: %w", err)
	}

	var res CreatedJournalEntry
	err = c.do(ctx, http.MethodPost, "/v1/vmedis/journal-entries", nil, map[string]string{
		"Idempotency-Key": idempotencyKey,
		"X-Email":         email,
		"Content-Type":    "application/json",
	}, body, &res)
	if err != nil {
		return CreatedJournalEntry{}, fmt.Errorf("create journal entry: %w", err)
	}

	return res, nil
}

// JournalEntry is a journal entry listed by Vmedis.
type JournalEntry struct {
	VmedisID    int64     `json:"vmedisId"`
	VoucherNo   string    `json:"voucherNo"`
	Time        time.Time `json:"time"`
	Description string    `json:"description"`
	// Amount is a decimal string.
	Amount   string `json:"amount"`
	Username string `json:"username"`
}

// FindJournalEntries lists the active journal entries dated date (YYYY-MM-DD)
// whose description contains query.
func (c *Client) FindJournalEntries(ctx context.Context, email, date, query string) ([]JournalEntry, error) {
	var res struct {
		Entries []JournalEntry `json:"entries"`
	}
	err := c.do(ctx, http.MethodGet, "/v1/vmedis/journal-entries", url.Values{"date": {date}, "q": {query}}, map[string]string{
		"X-Email": email,
	}, nil, &res)
	if err != nil {
		return nil, fmt.Errorf("find journal entries: %w", err)
	}

	return res.Entries, nil
}

// LedgerEntry is a journal entry's side on one account.
type LedgerEntry struct {
	VoucherNo   string          `json:"voucherNo"`
	Time        time.Time       `json:"time"`
	Description string          `json:"description"`
	Username    string          `json:"username"`
	Debit       decimal.Decimal `json:"debit"`
	Credit      decimal.Decimal `json:"credit"`
}

// maxLedgerDays is the longest period the proxy lists ledger entries of.
const maxLedgerDays = 366

// ListLedgerEntries lists the active journal entries of the account from the
// date from to until (YYYY-MM-DD), inclusive, oldest first. email is the
// X-Email the proxy authorises (as admin).
func (c *Client) ListLedgerEntries(ctx context.Context, email, accountCode, from, until string) ([]LedgerEntry, error) {
	start, err := time.Parse(time.DateOnly, from)
	if err != nil {
		return nil, fmt.Errorf("list ledger entries: %w", err)
	}
	last, err := time.Parse(time.DateOnly, until)
	if err != nil {
		return nil, fmt.Errorf("list ledger entries: %w", err)
	}

	var entries []LedgerEntry
	for !start.After(last) {
		end := start.AddDate(0, 0, maxLedgerDays-1)
		if end.After(last) {
			end = last
		}

		var res struct {
			Entries []LedgerEntry `json:"entries"`
		}
		if err := c.do(ctx, http.MethodGet, "/v1/vmedis/ledger-entries", url.Values{
			"accountCode": {accountCode},
			"from":        {start.Format(time.DateOnly)},
			"until":       {end.Format(time.DateOnly)},
		}, map[string]string{"X-Email": email}, nil, &res); err != nil {
			return nil, fmt.Errorf("list ledger entries: %w", err)
		}
		entries = append(entries, res.Entries...)

		start = end.AddDate(0, 0, 1)
	}

	return entries, nil
}

// SaleLine is one line of a Vmedis sale, as dumped by the proxy. Discount is
// in rupiah. Salesman is the salesman's full name (empty when none) and
// Cashier the cashier's username.
type SaleLine struct {
	InvoiceNumber string          `json:"invoiceNumber"`
	IDInSale      int             `json:"idInSale"`
	SoldAt        time.Time       `json:"soldAt"`
	Salesman      string          `json:"salesman"`
	Cashier       string          `json:"cashier"`
	DrugCode      string          `json:"drugCode"`
	DrugName      string          `json:"drugName"`
	Batch         string          `json:"batch"`
	Amount        decimal.Decimal `json:"amount"`
	Unit          string          `json:"unit"`
	UnitPrice     decimal.Decimal `json:"unitPrice"`
	Discount      decimal.Decimal `json:"discount"`
	Tuslah        decimal.Decimal `json:"tuslah"`
	Embalase      decimal.Decimal `json:"embalase"`
	Total         decimal.Decimal `json:"total"`
	// ReturnedAmount is how much of the line was returned so far, in its
	// unit, and ReturnedTotal the returned lines' quantity × price −
	// discount. Nil when the proxy doesn't know the sale's returns (a sale
	// before the first date whose returns it copies, or an older proxy).
	ReturnedAmount *decimal.Decimal `json:"returnedAmount"`
	ReturnedTotal  *decimal.Decimal `json:"returnedTotal"`
}

// SaleLineKey identifies one line of a sale.
type SaleLineKey struct {
	InvoiceNumber string
	IDInSale      int
}

// SearchSaleLinesRequest searches the sale lines sold from From to Until
// (YYYY-MM-DD, at most 31 days) by invoice number or drug name.
type SearchSaleLinesRequest struct {
	Query          string
	From           string
	Until          string
	DiscountedOnly bool
	// Limit is the most lines to return, after skipping Offset of them.
	Limit  int
	Offset int
}

// SearchSaleLines returns the matching sale lines, most recent first, and how
// many match in all. email is the X-Email the proxy authorises (as admin or
// staff).
func (c *Client) SearchSaleLines(ctx context.Context, email string, req SearchSaleLinesRequest) ([]SaleLine, int, error) {
	query := url.Values{
		"q":          {req.Query},
		"from":       {req.From},
		"until":      {req.Until},
		"discounted": {strconv.FormatBool(req.DiscountedOnly)},
	}
	if req.Limit > 0 {
		query.Set("limit", strconv.Itoa(req.Limit))
	}
	if req.Offset > 0 {
		query.Set("offset", strconv.Itoa(req.Offset))
	}

	var res struct {
		Lines []SaleLine `json:"lines"`
		Total int        `json:"total"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/sales/units", query, map[string]string{"X-Email": email}, nil, &res); err != nil {
		return nil, 0, fmt.Errorf("search sale lines: %w", err)
	}

	return res.Lines, res.Total, nil
}

// LookupSaleLines returns the sale lines with the given keys that exist (at
// most 100 keys).
func (c *Client) LookupSaleLines(ctx context.Context, email string, keys []SaleLineKey) ([]SaleLine, error) {
	if len(keys) == 0 {
		return nil, nil
	}

	query := url.Values{}
	for _, key := range keys {
		query.Add("line", fmt.Sprintf("%d:%s", key.IDInSale, key.InvoiceNumber))
	}

	var res struct {
		Lines []SaleLine `json:"lines"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/sales/units/lookup", query, map[string]string{"X-Email": email}, nil, &res); err != nil {
		return nil, fmt.Errorf("look up sale lines: %w", err)
	}

	return res.Lines, nil
}

// SalesAccounts are the distinct salesman names and cashier usernames that
// recent sales were recorded with.
type SalesAccounts struct {
	Salesmen []string `json:"salesmen"`
	Cashiers []string `json:"cashiers"`
}

// GetSalesAccounts returns the salesmen and cashiers of the last 180 days of
// sales.
func (c *Client) GetSalesAccounts(ctx context.Context, email string) (SalesAccounts, error) {
	var res SalesAccounts
	if err := c.do(ctx, http.MethodGet, "/v1/sales/accounts", nil, map[string]string{"X-Email": email}, nil, &res); err != nil {
		return SalesAccounts{}, fmt.Errorf("get sales accounts: %w", err)
	}

	return res, nil
}

func (c *Client) do(ctx context.Context, method, path string, query url.Values, headers map[string]string, body []byte, target any) error {
	if c.baseURL == "" {
		return errors.New("vmedis_proxy.base_url is not configured")
	}

	u := c.baseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}

	var bodyReader io.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	}

	req, err := http.NewRequestWithContext(ctx, method, u, bodyReader)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	res, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer res.Body.Close()

	resBody, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}

	if res.StatusCode < 200 || res.StatusCode > 299 {
		var errBody struct {
			Error          string `json:"error"`
			OutcomeUnknown bool   `json:"outcomeUnknown"`
		}
		message := strings.TrimSpace(string(resBody))
		if json.Unmarshal(resBody, &errBody) == nil && errBody.Error != "" {
			message = errBody.Error
		}
		if len(message) > 500 {
			message = message[:500]
		}

		return &Error{Status: res.StatusCode, Message: message, OutcomeUnknown: errBody.OutcomeUnknown}
	}

	if err := json.Unmarshal(resBody, target); err != nil {
		return fmt.Errorf("parse response %.200s: %w", resBody, err)
	}

	return nil
}
