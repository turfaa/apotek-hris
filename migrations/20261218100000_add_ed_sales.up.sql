-- Each employee's names in Vmedis, so an ED sale's bonus goes to the employee
-- named on the invoice: the salesman's full name, or else the cashier's
-- username. Matched case-insensitively; each name belongs to one employee.
ALTER TABLE employees
    ADD COLUMN vmedis_salesman_name TEXT NULL,
    ADD COLUMN vmedis_cashier_username TEXT NULL;

CREATE UNIQUE INDEX idx_employees_vmedis_salesman_name
    ON employees (LOWER(vmedis_salesman_name)) WHERE vmedis_salesman_name IS NOT NULL;
CREATE UNIQUE INDEX idx_employees_vmedis_cashier_username
    ON employees (LOWER(vmedis_cashier_username)) WHERE vmedis_cashier_username IS NOT NULL;

-- Near-expired (ED) drugs sold at a discount. Each row is one Vmedis sale line,
-- copied when recorded; its bonus (base x bonus_rate) is paid in salary_month.
CREATE TABLE ed_sales (
    id BIGSERIAL PRIMARY KEY,
    employee_id BIGINT NOT NULL REFERENCES employees(id),
    -- salesman, cashier or manual: how employee_id was chosen.
    recipient_source VARCHAR(10) NOT NULL CHECK (recipient_source IN ('salesman', 'cashier', 'manual')),
    invoice_number TEXT NOT NULL,
    id_in_sale INT NOT NULL,
    sold_at TIMESTAMP WITH TIME ZONE NOT NULL,
    -- The month the bonus is paid in, YYYY-MM: the sale's month, or the first
    -- later month the employee's salary has no snapshot for.
    salary_month VARCHAR(7) NOT NULL,
    drug_code TEXT NOT NULL,
    drug_name TEXT NOT NULL,
    batch TEXT NOT NULL,
    amount NUMERIC NOT NULL,
    unit TEXT NOT NULL,
    unit_price NUMERIC NOT NULL,
    discount NUMERIC NOT NULL,
    -- unit_price x amount - discount (tuslah and embalase excluded).
    base NUMERIC NOT NULL,
    bonus_rate NUMERIC NOT NULL,
    vmedis_salesman TEXT NOT NULL,
    vmedis_cashier TEXT NOT NULL,
    created_by_email TEXT NOT NULL,
    created_by_name TEXT NOT NULL,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    recipient_changed_by_email TEXT NULL,
    recipient_changed_at TIMESTAMP WITH TIME ZONE NULL,
    deleted_at TIMESTAMP WITH TIME ZONE NULL,
    deleted_by_email TEXT NULL
);

-- A sale line is recorded at most once.
CREATE UNIQUE INDEX idx_ed_sales_sale_line
    ON ed_sales (invoice_number, id_in_sale) WHERE deleted_at IS NULL;
CREATE INDEX idx_ed_sales_employee_salary_month
    ON ed_sales (employee_id, salary_month) WHERE deleted_at IS NULL;
CREATE INDEX idx_ed_sales_salary_month
    ON ed_sales (salary_month) WHERE deleted_at IS NULL;
