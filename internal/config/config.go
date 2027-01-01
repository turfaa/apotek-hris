package config

import (
	"fmt"

	"github.com/turfaa/apotek-hris/internal/edsale"
	"github.com/turfaa/apotek-hris/internal/salary"
	"github.com/turfaa/apotek-hris/internal/salary/payslip"
	"github.com/turfaa/apotek-hris/pkg/database"
	"github.com/turfaa/apotek-hris/pkg/server"
	"github.com/turfaa/apotek-hris/pkg/validatorx"
	"github.com/turfaa/apotek-hris/pkg/vmedisproxy"
	bifast "github.com/turfaa/ocbc-bifast-generator"

	"github.com/spf13/viper"
)

type Config struct {
	Database database.Config `mapstructure:"database" validate:"required"`
	Server   server.Config   `mapstructure:"server" validate:"required"`

	// Pharmacy is printed on the letterhead of pay slips. It is optional:
	// HRIS starts without it, and pay slip PDFs are refused until it is set.
	Pharmacy payslip.Letterhead `mapstructure:"pharmacy"`

	// VmedisProxy is the vmedis-proxy-api that salary journal entries are
	// posted to Vmedis through.
	VmedisProxy vmedisproxy.Config `mapstructure:"vmedis_proxy"`

	// Journal configures posting salary snapshots to the Vmedis journal.
	Journal salary.JournalConfig `mapstructure:"journal"`

	// BankTransfer configures the OCBC BI-FAST salary transfer file. It is
	// optional: HRIS starts without it, and the file is refused until it is
	// set. Once set, it must be valid.
	BankTransfer bifast.Config `mapstructure:"bank_transfer"`

	// EDSales configures the bonus for near-expired (ED) sales.
	EDSales edsale.Config `mapstructure:"ed_sales"`

	// EmployeeDebt configures deducting employees' debts (kasbon) from their
	// salaries.
	EmployeeDebt salary.EmployeeDebtConfig `mapstructure:"employee_debt"`
}

// defaults are the values of the keys config files don't set.
var defaults = map[string]any{
	"vmedis_proxy.base_url":                "http://backend-server.vmedis/api",
	"journal.accounts.bank":                "111004",  // Bank OCBC
	"journal.accounts.salary_expense":      "610002",  // Gaji Karyawan
	"journal.accounts.employee_receivable": "171001",  // Piutang Pegawai
	"bank_transfer.purpose_code":           "03",      // BI-FAST purpose: Purchase
	"database.log_level":                   "warn",    // pgx: only failed statements
	"employee_debt.start_month":            "2026-12", // zero balances before it
	"ed_sales.bonus_rate":                  "0.1",     // 10% of the discounted sale
}

func Load(configPaths ...string) (Config, error) {
	v := viper.New()
	v.AutomaticEnv()
	for key, value := range defaults {
		v.SetDefault(key, value)
	}

	for _, configPath := range configPaths {
		v.SetConfigFile(configPath)
		if err := v.MergeInConfig(); err != nil {
			return Config{}, fmt.Errorf("error reading config file %s: %w", configPath, err)
		}
	}

	var cfg Config
	if err := v.Unmarshal(&cfg); err != nil {
		return Config{}, fmt.Errorf("error unmarshaling config: %w", err)
	}

	if err := validatorx.Validate(cfg); err != nil {
		return Config{}, fmt.Errorf("error validating config: %w", err)
	}

	if _, err := cfg.EDSales.Rate(); err != nil {
		return Config{}, fmt.Errorf("error validating config: %w", err)
	}

	if _, err := cfg.EmployeeDebt.Month(); err != nil {
		return Config{}, fmt.Errorf("error validating config: %w", err)
	}

	if cfg.BankTransfer.Configured() {
		if err := cfg.BankTransfer.Validate(); err != nil {
			return Config{}, fmt.Errorf("error validating config: %w", err)
		}
	}

	return cfg, nil
}
