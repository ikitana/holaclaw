-- INSERT OR IGNORE leaves a recorded key and its first time alone.

-- name: ClaimInbound :execrows
INSERT OR IGNORE INTO inbound_seen (channel, key, seen_at) VALUES (?, ?, ?);

-- name: ReleaseInbound :exec
DELETE FROM inbound_seen WHERE channel = ? AND key = ?;

-- name: PruneInbound :execrows
DELETE FROM inbound_seen WHERE seen_at < ?;
