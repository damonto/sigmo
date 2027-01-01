-- name: SIMProfileNumbers :many
SELECT profile_id, number FROM sim_profiles
WHERE profile_id IN (SELECT value FROM json_each(CAST(sqlc.arg(profile_ids) AS TEXT)));

-- name: SIMProfileRegion :one
SELECT CAST(COALESCE((SELECT region FROM sim_profiles WHERE profile_id = ?), '') AS TEXT) AS region;

-- name: RecordSIMProfile :exec
INSERT INTO sim_profiles (profile_id, modem_id, label, number, region, kind, se_id, icon, display_known)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(profile_id) DO UPDATE SET
    modem_id = excluded.modem_id,
    label = CASE
        WHEN excluded.display_known = 1 THEN excluded.label
        WHEN sim_profiles.display_known = 0 AND excluded.label <> '' THEN excluded.label
        ELSE sim_profiles.label
    END,
    icon = CASE WHEN excluded.display_known = 1 THEN excluded.icon ELSE sim_profiles.icon END,
    display_known = MAX(sim_profiles.display_known, excluded.display_known),
    number = CASE WHEN sim_profiles.number = '' THEN excluded.number ELSE sim_profiles.number END,
    region = CASE WHEN excluded.region <> '' THEN excluded.region ELSE sim_profiles.region END,
    kind = CASE WHEN excluded.kind <> '' THEN excluded.kind ELSE sim_profiles.kind END,
    se_id = CASE WHEN excluded.se_id <> '' THEN excluded.se_id ELSE sim_profiles.se_id END;

-- name: SaveSIMProfileNumber :exec
INSERT INTO sim_profiles (profile_id, modem_id, number)
VALUES (?, ?, ?)
ON CONFLICT(profile_id) DO UPDATE SET number = excluded.number
WHERE sim_profiles.number <> excluded.number;

-- name: ReadSIMDisplay :one
SELECT label, icon FROM sim_profiles WHERE profile_id = ? AND display_known = 1;

-- name: InvalidateSIMDisplay :exec
UPDATE sim_profiles SET display_known = 0 WHERE profile_id = ?;

-- name: BackfillMessageModem :exec
UPDATE messages SET modem_id = ? WHERE profile_id = ? AND modem_id = '';

-- name: ProfileConversationParticipants :many
SELECT c.id, c.participant, CAST(COALESCE(p.region, '') AS TEXT) AS region
FROM conversations c LEFT JOIN sim_profiles p ON p.profile_id = c.profile_id
WHERE c.profile_id = ?;

-- name: UpdateConversationParticipantKey :exec
UPDATE conversations SET participant_key = ? WHERE id = ?;

-- name: SIMProfileSummaries :many
SELECT profile_id, number, label, icon, display_known FROM sim_profiles
WHERE profile_id IN (SELECT value FROM json_each(CAST(sqlc.arg(profile_ids) AS TEXT)));
