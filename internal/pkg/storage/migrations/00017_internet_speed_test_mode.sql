-- +goose Up
ALTER TABLE internet_speed_tests
    ADD COLUMN mode TEXT NOT NULL DEFAULT 'single' CHECK (mode IN ('single', 'multi'));
