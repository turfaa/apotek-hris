-- Who each journal entry on the employee receivable account (Piutang Pegawai)
-- belongs to, by its Vmedis No. Bukti. Amounts stay in Vmedis.
CREATE TABLE salary_employee_debt_journals (
    voucher_no TEXT PRIMARY KEY,
    employee_id BIGINT REFERENCES employees(id),
    ignored BOOLEAN NOT NULL DEFAULT FALSE,
    assigned_by TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    -- It belongs to an employee, or is ignored.
    CONSTRAINT salary_employee_debt_journals_employee_or_ignored CHECK ((employee_id IS NULL) = ignored)
);

CREATE INDEX idx_salary_employee_debt_journals_employee_id ON salary_employee_debt_journals(employee_id);

-- Which additional components deduct an employee's debt. The amount is the
-- component's. Deleting the component gives the debt back.
CREATE TABLE salary_employee_debt_deductions (
    id BIGSERIAL PRIMARY KEY,
    employee_id BIGINT NOT NULL REFERENCES employees(id),
    month VARCHAR(7) NOT NULL,
    component_id BIGINT NOT NULL UNIQUE REFERENCES salary_additional_components(id) ON DELETE CASCADE,
    created_by TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (employee_id, month)
);
