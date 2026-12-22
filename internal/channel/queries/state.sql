-- name: GetState :one
SELECT value FROM channel_state WHERE channel = ? AND key = ?;

-- name: SetState :exec
INSERT INTO channel_state (channel, key, value, updated_at) VALUES (?, ?, ?, ?)
ON CONFLICT (channel, key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at;
