-- Names longer than 20 characters are cut to 20.
ALTER TABLE work_logs
ALTER COLUMN patient_name TYPE VARCHAR(20) USING left(patient_name, 20);
