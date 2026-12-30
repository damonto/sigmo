-- name: SaveESIMDownloadRecord :exec
INSERT INTO esim_download_records (iccid, name, smdp, matching_id, confirmation_code, downloaded_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (iccid) DO UPDATE SET
    name = excluded.name,
    smdp = excluded.smdp,
    matching_id = excluded.matching_id,
    confirmation_code = excluded.confirmation_code,
    downloaded_at = excluded.downloaded_at
WHERE excluded.downloaded_at >= esim_download_records.downloaded_at;

-- name: GetESIMDownloadRecord :one
SELECT iccid, name, smdp, matching_id, confirmation_code, downloaded_at
FROM esim_download_records
WHERE iccid = ?;
