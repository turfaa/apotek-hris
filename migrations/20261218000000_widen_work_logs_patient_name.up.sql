-- Patient names up to 100 characters. Widening a VARCHAR needs no table rewrite.
ALTER TABLE work_logs
ALTER COLUMN patient_name TYPE VARCHAR(100);
