package server

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/turfaa/apotek-hris/docs"
	"github.com/turfaa/apotek-hris/internal/attendance"
	"github.com/turfaa/apotek-hris/internal/edsale"
	"github.com/turfaa/apotek-hris/internal/hris"
	"github.com/turfaa/apotek-hris/internal/salary"
	"github.com/turfaa/apotek-hris/internal/salary/payslip"
	"github.com/turfaa/apotek-hris/pkg/httpx"
	"github.com/turfaa/apotek-hris/pkg/telemetry"
	bifast "github.com/turfaa/ocbc-bifast-generator"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	"github.com/jmoiron/sqlx"
	"github.com/shopspring/decimal"
)

type Server struct {
	config       Config
	letterhead   payslip.Letterhead
	journal      salary.JournalConfig
	journalProxy salary.JournalProxy
	bankTransfer bifast.Config
	edSales      EDSalesConfig
	employeeDebt salary.EmployeeDebtConfig
	db           *sqlx.DB
	server       *http.Server
}

// EDSalesConfig configures ED sales: the bonus rate of new records, and the
// sale lines they are picked from.
type EDSalesConfig struct {
	Rate      decimal.Decimal
	SaleLines edsale.SaleLines
}

// New returns a server. letterhead is printed on pay slips; when it is not
// configured, pay slip PDFs are refused. journal and journalProxy post salary
// snapshots to the Vmedis journal. bankTransfer makes the OCBC BI-FAST salary
// transfer file; when it is not configured, the file is refused. edSales
// configures ED sales, and employeeDebt deducting employees' debts.
func New(config Config, letterhead payslip.Letterhead, journal salary.JournalConfig, journalProxy salary.JournalProxy, bankTransfer bifast.Config, edSales EDSalesConfig, employeeDebt salary.EmployeeDebtConfig, db *sqlx.DB) *Server {
	return &Server{
		config:       config,
		letterhead:   letterhead,
		journal:      journal,
		journalProxy: journalProxy,
		bankTransfer: bankTransfer,
		edSales:      edSales,
		employeeDebt: employeeDebt,
		db:           db,
	}
}

func (s *Server) Start() error {
	s.server = &http.Server{
		Addr:         fmt.Sprintf("%s:%d", s.config.Host, s.config.Port),
		Handler:      telemetry.HTTPHandler(s.Router()),
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
	}

	return s.server.ListenAndServe()
}

// Router returns every route with the server's middleware. The contract test
// walks it to check docs/openapi.yaml.
func (s *Server) Router() *chi.Mux {
	r := chi.NewRouter()
	s.setupMiddleware(r)
	s.setupRoutes(r)
	return r
}

func (s *Server) Shutdown(ctx context.Context) error {
	return s.server.Shutdown(ctx)
}

// DashboardOrigins are the only origins whose pages may read HRIS responses
// in a browser.
var DashboardOrigins = []string{"https://auliafarma.co.id"}

func (s *Server) setupMiddleware(r *chi.Mux) {
	// Browsers may only read responses on behalf of the dashboard. The
	// dashboard itself calls HRIS from its server, which sends no Origin, so
	// this only stops other web pages that can reach HRIS's address (for
	// example on the home network) from reading it with the user's browser.
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins:   DashboardOrigins,
		AllowedMethods:   []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"*"},
		ExposedHeaders:   []string{"Link", telemetry.TraceIDHeader},
		AllowCredentials: true,
		MaxAge:           300, // Maximum value not ignored by any of major browsers
	}))

	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(telemetry.Middleware)
	r.Use(telemetry.Recoverer)
	r.Use(middleware.Compress(5))
	r.Use(middleware.Timeout(60 * time.Second))
}

func (s *Server) setupRoutes(r *chi.Mux) {
	r.Get("/health", s.handleHealth())
	r.Get("/docs", docs.RedocHandler)
	r.Get("/docs/openapi.yaml", docs.SpecHandler)

	hrisService := hris.NewService(s.db)
	attendanceService := attendance.NewService(s.db)
	edSaleService := edsale.NewService(s.db, s.edSales.Rate, s.edSales.SaleLines, hrisService)
	salaryService := salary.NewService(s.db, hrisService, attendanceService, s.letterhead, s.journal, s.journalProxy, s.bankTransfer, edSaleService, s.employeeDebt)

	hrisHandler := hris.NewHandler(hrisService)
	attendanceHandler := attendance.NewHandler(attendanceService, hrisService)
	salaryHandler := salary.NewHandler(salaryService)
	edSaleHandler := edsale.NewHandler(edSaleService)

	r.Group(func(r chi.Router) {
		r.Route("/api/v1", func(r chi.Router) {
			hrisHandler.RegisterRoutes(r)
			attendanceHandler.RegisterRoutes(r)
			salaryHandler.RegisterRoutes(r)
			edSaleHandler.RegisterRoutes(r)
		})
	})
}

func (s *Server) handleHealth() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := s.db.Ping(); err != nil {
			httpx.Error(w, err, http.StatusServiceUnavailable)
			return
		}

		httpx.Ok(w, map[string]string{"status": "ok"})
	}
}
