-- Returns of an ED sale's line, copied from vmedis-proxy-api. The bonus is
-- paid on base - returned_base (never below 0); base stays as recorded.
-- A record whose salary month has a snapshot keeps its returned values, and
-- only gets returned_after_snapshot when more of it came back later.
ALTER TABLE ed_sales
    ADD COLUMN returned_amount NUMERIC NOT NULL DEFAULT 0,
    ADD COLUMN returned_base NUMERIC NOT NULL DEFAULT 0,
    ADD COLUMN returns_checked_at TIMESTAMPTZ,
    ADD COLUMN returned_after_snapshot BOOLEAN NOT NULL DEFAULT FALSE;
