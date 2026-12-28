-- Keep each employee's e-mail address with the employee instead of in a table
-- of its own.
ALTER TABLE employees ADD COLUMN IF NOT EXISTS email VARCHAR(100) CHECK (email <> '');

UPDATE employees SET email = employee_emails.email
FROM employee_emails
WHERE employee_emails.employee_id = employees.id;

DROP TABLE employee_emails;
