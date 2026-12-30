-- +goose Up
CREATE TABLE esim_download_records (
    iccid TEXT PRIMARY KEY NOT NULL,
    name TEXT NOT NULL,
    smdp TEXT NOT NULL,
    matching_id TEXT NOT NULL,
    confirmation_code TEXT NOT NULL,
    downloaded_at INTEGER NOT NULL
);
