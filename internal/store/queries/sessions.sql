-- name: InsertSession :execrows
INSERT INTO sessions
  (id, key, agent, kind, user_id, origin, title, prefix_hash, summary_msg_id, compact_fails,
   turn_token, run_generation, created_at, updated_at, ended_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL)
ON CONFLICT (key) DO NOTHING;

-- name: GetSession :one
SELECT * FROM sessions WHERE id = ?;

-- name: GetSessionByKey :one
SELECT * FROM sessions WHERE key = ?;

-- name: ListSessions :many
SELECT * FROM sessions ORDER BY created_at, id;

-- name: SessionExists :one
SELECT 1 FROM sessions WHERE id = ?;

-- name: AdoptSession :exec
UPDATE sessions SET user_id = ? WHERE id = ? AND user_id IS NULL;

-- An archived session keeps the time it was first archived.

-- name: ArchiveSession :exec
UPDATE sessions SET archived_at = COALESCE(archived_at, sqlc.arg(now)) WHERE id = sqlc.arg(id);

-- name: UnarchiveSession :exec
UPDATE sessions SET archived_at = NULL WHERE id = ?;

-- name: UpdateSessionContext :execrows
UPDATE sessions
SET prefix_hash = ?, summary_msg_id = ?, compact_fails = ?, updated_at = ?
WHERE id = ?;

-- name: GetSessionTurn :one
SELECT turn_token, run_generation FROM sessions WHERE id = ?;

-- name: BeginSessionTurn :exec
UPDATE sessions SET turn_token = ?, run_generation = ?, updated_at = ? WHERE id = ?;

-- name: EndSessionTurn :execrows
UPDATE sessions SET turn_token = '', updated_at = ? WHERE id = ? AND turn_token = ?;

-- name: ListSessionsInTurn :many
SELECT id FROM sessions WHERE turn_token <> '' ORDER BY id;

-- name: ClearSessionTurns :exec
UPDATE sessions SET turn_token = '', updated_at = ? WHERE turn_token <> '';

-- messages and message_blobs cascade from the session row.

-- name: DeleteSession :exec
DELETE FROM sessions WHERE id = ?;
