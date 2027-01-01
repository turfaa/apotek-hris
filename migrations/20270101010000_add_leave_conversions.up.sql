-- Remaining leave converted into salary: 1 day = 1 shift fee. days were taken
-- from the employee's quota, and are paid in salary_month.
CREATE TABLE leave_conversions (
    id BIGSERIAL PRIMARY KEY,
    employee_id BIGINT NOT NULL REFERENCES employees(id),
    attendance_type_id BIGINT NOT NULL REFERENCES attendance_types(id),
    salary_month VARCHAR(7) NOT NULL, -- Format: YYYY-MM
    days INT NOT NULL CHECK (days > 0),
    created_by_email TEXT NOT NULL,
    created_by_name TEXT NOT NULL,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    -- Set when the conversion is cancelled and its days returned.
    deleted_at TIMESTAMP WITH TIME ZONE NULL,
    deleted_by_email TEXT NULL,
    deleted_by_name TEXT NULL
);

CREATE UNIQUE INDEX idx_leave_conversions_employee_type_month
    ON leave_conversions (employee_id, attendance_type_id, salary_month) WHERE deleted_at IS NULL;
CREATE INDEX idx_leave_conversions_salary_month
    ON leave_conversions (salary_month) WHERE deleted_at IS NULL;

-- The monthly credit (CronJob increase-cuti-berbayar-quota, 01:00 WIB on the
-- 2nd) used to be recorded as manual_set.
UPDATE attendance_quota_audit_logs
SET reason = 'monthly_accrual'
WHERE reason = 'manual_set'
    AND new_quota = previous_quota + 1
    AND to_char(created_at AT TIME ZONE 'Asia/Jakarta', 'DD HH24:MI') = '02 01:00';
