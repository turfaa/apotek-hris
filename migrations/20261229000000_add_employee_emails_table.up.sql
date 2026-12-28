-- The e-mail address of each employee. OCBC notifies it of their salary
-- transfer. It is kept out of employees so /v1/employees, which STAFF can
-- read, never returns it: it is only served under /v1/salary, which is
-- ADMIN-only.
CREATE TABLE IF NOT EXISTS employee_emails (
    employee_id BIGINT PRIMARY KEY REFERENCES employees(id) ON DELETE CASCADE,
    -- At most what the transfer file holds.
    email VARCHAR(100) NOT NULL CHECK (email <> ''),
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP
);
