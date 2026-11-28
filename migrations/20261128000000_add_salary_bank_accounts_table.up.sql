-- The bank account each employee's salary is transferred to (BI-FAST). It is
-- kept out of employees so /v1/employees, which STAFF can read, never returns
-- it: it is only served under /v1/salary, which is ADMIN-only.
CREATE TABLE IF NOT EXISTS salary_bank_accounts (
    employee_id BIGINT PRIMARY KEY REFERENCES employees(id) ON DELETE CASCADE,
    -- The bank's BIC, from OCBC's BI-FAST participant list.
    bank_bic VARCHAR(11) NOT NULL,
    account_number VARCHAR(19) NOT NULL CHECK (account_number ~ '^[0-9]+$'),
    account_name VARCHAR(100) NOT NULL CHECK (account_name <> ''),
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP
);
