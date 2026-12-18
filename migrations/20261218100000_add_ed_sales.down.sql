DROP TABLE IF EXISTS ed_sales;

DROP INDEX IF EXISTS idx_employees_vmedis_cashier_username;
DROP INDEX IF EXISTS idx_employees_vmedis_salesman_name;

ALTER TABLE employees
    DROP COLUMN IF EXISTS vmedis_cashier_username,
    DROP COLUMN IF EXISTS vmedis_salesman_name;
