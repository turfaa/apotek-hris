package server

import (
	"maps"
	"net/http"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/turfaa/apotek-hris/docs"
	"github.com/turfaa/apotek-hris/internal/apicontract"
	"github.com/turfaa/apotek-hris/internal/salary"
	"github.com/turfaa/apotek-hris/internal/salary/payslip"
	bifast "github.com/turfaa/ocbc-bifast-generator"
)

var (
	analyzedOnce   sync.Once
	analyzedRoutes []apicontract.Route
	analyzeErr     error
)

// analyzed is every route of the real router with its handler's facts.
func analyzed(t *testing.T) []apicontract.Route {
	t.Helper()
	analyzedOnce.Do(func() {
		a, err := apicontract.NewAnalyzer("../..")
		if err != nil {
			analyzeErr = err
			return
		}
		s := New(Config{}, payslip.Letterhead{}, salary.JournalConfig{}, nil, bifast.Config{}, EDSalesConfig{}, salary.EmployeeDebtConfig{}, nil)
		analyzeErr = chi.Walk(s.Router(), func(method, route string, handler http.Handler, _ ...func(http.Handler) http.Handler) error {
			if route != "/" {
				route = strings.TrimSuffix(route, "/")
			}
			name := runtime.FuncForPC(reflect.ValueOf(handler).Pointer()).Name()
			facts, err := a.Analyze(name)
			if err != nil {
				return err
			}
			analyzedRoutes = append(analyzedRoutes, apicontract.Route{Method: method, Path: withoutRegexps(route), Facts: facts})
			return nil
		})
	})
	if analyzeErr != nil {
		t.Fatal(analyzeErr)
	}
	return analyzedRoutes
}

func mismatches(t *testing.T, specYAML []byte) []string {
	t.Helper()
	spec, err := apicontract.LoadSpec(specYAML)
	if err != nil {
		t.Fatal(err)
	}
	byOp := spec.Compare(analyzed(t))
	var out []string
	for _, op := range slices.Sorted(maps.Keys(byOp)) {
		for _, m := range byOp[op] {
			out = append(out, op+": "+m)
		}
	}
	return out
}

// TestSpecMatchesHandlers checks docs/openapi.yaml against what every
// handler really reads and writes: routes, path, query and header
// parameters, request and response fields with their types, status codes
// and response headers, in both directions. See internal/apicontract.
func TestSpecMatchesHandlers(t *testing.T) {
	for _, m := range mismatches(t, docs.OpenAPISpec) {
		t.Error(m)
	}
}

// The check fails on the spec errors it is there to catch: each case puts
// one back.
func TestSpecCheckCatchesOldErrors(t *testing.T) {
	cases := []struct {
		name string
		old  []string // replacements: old, new, ...
		want []string // each must be among the mismatches
	}{
		{
			// get_attendance never worked: the spec asked for a date range
			// and promised a list.
			name: "attendance month and response",
			old: []string{
				`      summary: Get a month's attendances
      description: The attendances of every day of the month, and each employee's summary of it
      parameters:
        - name: month
          in: query
          required: true
          description: YYYY-MM
          schema:
            type: string
      responses:
        '200':
          description: Successful response
          content:
            application/json:
              schema:
                $ref: '#/components/schemas/MonthAttendances'`,
				`      summary: Get attendances between dates
      parameters:
        - name: startDate
          in: query
          required: true
          schema:
            type: string
            format: date
        - name: endDate
          in: query
          required: true
          schema:
            type: string
            format: date
      responses:
        '200':
          description: Successful response
          content:
            application/json:
              schema:
                type: array
                items:
                  $ref: '#/components/schemas/Attendance'`,
			},
			want: []string{
				`GET /api/v1/attendances: the handler reads query parameter "month", but the spec doesn't name it`,
				`GET /api/v1/attendances: the spec names query parameter "startDate", but the handler never reads it`,
				`GET /api/v1/attendances: 200 response: $: the handler uses object (map literal), but the spec says array`,
			},
		},
		{
			// set_attendance sent attendanceTypeID, which the handler
			// ignores.
			name: "attendance typeID",
			old: []string{
				`    UpsertAttendanceRequest:
      type: object
      properties:
        typeID:`, `    UpsertAttendanceRequest:
      type: object
      properties:
        attendanceTypeID:`,
				`      required:
        - typeID
`, `      required:
        - attendanceTypeID
`,
			},
			want: []string{
				`PUT /api/v1/attendances/{employeeID}/{date}: request body: $: the handler reads field "typeID", but the spec doesn't name it`,
				`PUT /api/v1/attendances/{employeeID}/{date}: request body: $: the spec names field "attendanceTypeID", but the handler never reads it`,
				`PUT /api/v1/attendances/{employeeID}/{date}: request body: $: the handler requires "typeID", but the spec doesn't mark it required`,
			},
		},
		{
			name: "a response field renamed",
			old: []string{`        type:
          $ref: '#/components/schemas/AttendanceType'`, `        attendanceType:
          $ref: '#/components/schemas/AttendanceType'`},
			want: []string{
				`PUT /api/v1/attendances/{employeeID}/{date}: 200 response: $: the handler writes field "type", but the spec doesn't name it`,
				`PUT /api/v1/attendances/{employeeID}/{date}: 200 response: $: the spec names field "attendanceType", but the handler never writes it`,
			},
		},
		{
			name: "a request header left out",
			old: []string{`        - name: X-Employee-ID
          in: header
          required: true
          description: The employee deleting the log, recorded as its deleter.
          schema:
            type: integer
            format: int64
`, ``},
			want: []string{`DELETE /api/v1/work-logs/{workLogID}: the handler reads request header "x-employee-id", but the spec doesn't name it`},
		},
		{
			name: "the error body's field",
			old: []string{`    Error:
      type: object
      properties:
        message:`, `    Error:
      type: object
      properties:
        error:`},
			want: []string{`POST /api/v1/employees: 400 response: $: the handler writes field "message", but the spec doesn't name it`},
		},
		{
			name: "a wrong status",
			old:  []string{"        '200':\n          description: Work type created", "        '201':\n          description: Work type created"},
			want: []string{
				`POST /api/v1/work-types: the spec documents a 201 response, but the handler never writes one`,
			},
		},
		{
			name: "a field of the wrong type",
			old: []string{`    UpsertAttendanceRequest:
      type: object
      properties:
        typeID:
          type: integer`, `    UpsertAttendanceRequest:
      type: object
      properties:
        typeID:
          type: string`},
			want: []string{`PUT /api/v1/attendances/{employeeID}/{date}: request body: $.typeID: the handler uses integer (int64), but the spec says string`},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			spec := string(docs.OpenAPISpec)
			for i := 0; i < len(c.old); i += 2 {
				if !strings.Contains(spec, c.old[i]) {
					t.Fatalf("the spec no longer has %q", c.old[i])
				}
				spec = strings.Replace(spec, c.old[i], c.old[i+1], 1)
			}
			got := mismatches(t, []byte(spec))
			for _, w := range c.want {
				if !slices.Contains(got, w) {
					t.Errorf("missing %q among:\n%s", w, strings.Join(got, "\n"))
				}
			}
		})
	}
}

// withoutRegexps turns chi's {id:^\d+} into the spec's {id}.
func withoutRegexps(route string) string {
	var b strings.Builder
	depth := 0
	skipping := false
	for _, c := range route {
		switch {
		case c == '{':
			depth++
			if depth == 1 {
				b.WriteRune(c)
				continue
			}
		case c == '}':
			depth--
			if depth == 0 {
				skipping = false
				b.WriteRune(c)
				continue
			}
		case c == ':' && depth == 1:
			skipping = true
		}
		if !skipping {
			b.WriteRune(c)
		}
	}
	return b.String()
}
