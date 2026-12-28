package apicontract

import (
	"bytes"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// Checker checks real requests and responses against the spec, in tests
// that run the router: parameters, request bodies with no undeclared field,
// statuses, response bodies with no undeclared field, and documented
// response headers. A request the handler refused with a 4xx may break the
// spec on purpose, so only its response is checked.
type Checker struct {
	t      testing.TB
	spec   *Spec
	prefix string

	mu   sync.Mutex
	seen map[string]bool
}

// NewChecker checks requests to a router mounted at prefix (e.g. "/api/v1"
// for a domain's routes; "" for the server's).
func NewChecker(t testing.TB, spec *Spec, prefix string) *Checker {
	return &Checker{t: t, spec: spec, prefix: prefix, seen: map[string]bool{}}
}

// Wrap checks every request to h.
func (c *Checker) Wrap(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.t.Helper()
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))

		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		res := rec.Result()
		maps.Copy(w.Header(), res.Header)
		w.WriteHeader(res.StatusCode)
		_, _ = w.Write(rec.Body.Bytes())

		op, vars, ok := c.spec.Match(r.Method, c.prefix+r.URL.Path)
		if !ok {
			c.t.Errorf("%s %s isn't in the spec", r.Method, c.prefix+r.URL.Path)
			return
		}
		c.mu.Lock()
		c.seen[op.String()] = true
		c.mu.Unlock()

		var errs []string
		if res.StatusCode < 400 || res.StatusCode >= 500 {
			errs = append(errs, c.spec.CheckRequest(op, vars, r.URL.Query(), r.Header)...)
			if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") || len(body) > 0 {
				errs = append(errs, c.spec.CheckRequestBody(op, body)...)
			}
		}
		errs = append(errs, c.spec.CheckResponse(op, res.StatusCode, res.Header, rec.Body.Bytes())...)
		for _, e := range errs {
			c.t.Errorf("%s", e)
		}
	})
}

// Seen lists the operations requested so far.
func (c *Checker) Seen() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Sorted(maps.Keys(c.seen))
}
