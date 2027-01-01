package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const secret = "../../config/secret.example.yaml"

func TestLoadBankTransfer(t *testing.T) {
	cfg, err := Load("../../config/config.example.yaml", secret)
	if err != nil {
		t.Fatalf("Load example config: %v", err)
	}
	if !cfg.BankTransfer.Configured() || cfg.BankTransfer.OrgID != "ORGID" || cfg.BankTransfer.PurposeCode != "03" {
		t.Errorf("bank_transfer = %+v", cfg.BankTransfer)
	}

	// Without the section, HRIS starts and the purpose code has its default.
	example, err := os.ReadFile("../../config/config.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	without, _, _ := strings.Cut(string(example), "\n# OCBC Business settings")
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(without), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load(path, secret)
	if err != nil {
		t.Fatalf("Load without bank_transfer: %v", err)
	}
	if cfg.BankTransfer.Configured() || cfg.BankTransfer.PurposeCode != "03" {
		t.Errorf("bank_transfer = %+v", cfg.BankTransfer)
	}

	// An invalid section stops HRIS from starting.
	invalid := without + "\nbank_transfer:\n  org_id: ORGID\n  debit_account_no: 12-34\n  sender_name: X\n"
	if err := os.WriteFile(path, []byte(invalid), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path, secret); err == nil {
		t.Error("Load with an invalid debit account: want an error")
	}
}

func TestLoadEmployeeDebt(t *testing.T) {
	cfg, err := Load("../../config/config.example.yaml", secret)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.EmployeeDebt.StartMonth != "2026-12" {
		t.Errorf("start month = %q", cfg.EmployeeDebt.StartMonth)
	}

	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("employee_debt:\n  start_month: Desember\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load("../../config/config.example.yaml", secret, path); err == nil {
		t.Error("Load with an invalid start month: want an error")
	}
}
