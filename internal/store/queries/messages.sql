-- name: GetLastPos :one
SELECT CAST(COALESCE(MAX(pos), '') AS TEXT) FROM messages WHERE session_id = ? AND pending = 0;

-- name: InsertMessage :execrows
INSERT INTO messages (id, session_id, trace_id, role, text, body, pending, created_at, pos)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (id) DO NOTHING;

-- name: GetMessage :one
SELECT body, pos FROM messages WHERE id = ?;

-- name: GetMessageBody :one
SELECT body FROM messages WHERE id = ?;

-- name: SetMessageBody :exec
UPDATE messages SET body = ? WHERE id = ?;

-- A negative max is no limit.

-- name: ListMessages :many
SELECT body, pos FROM messages WHERE session_id = sqlc.arg(session_id) AND pending = 0
ORDER BY pos, id LIMIT sqlc.arg(max);

-- A cursor that is no stored message falls back to comparing ids.

-- name: ListMessagesAfter :many
SELECT messages.body, messages.pos FROM messages
WHERE messages.session_id = sqlc.arg(session_id) AND messages.pending = 0
  AND messages.pos > COALESCE((SELECT c.pos FROM messages c WHERE c.id = sqlc.arg(after)), sqlc.arg(after))
ORDER BY messages.pos, messages.id LIMIT sqlc.arg(max);

-- name: ListTraceMessages :many
SELECT body, pos FROM messages WHERE trace_id = ? ORDER BY pos, id;

-- name: ListPendingMessages :many
SELECT body FROM messages WHERE session_id = ? AND pending = 1 ORDER BY id;

-- name: TakeMessage :exec
UPDATE messages SET pending = 0, pos = ? WHERE id = ?;

-- name: ListSessionsWithPending :many
SELECT DISTINCT session_id FROM messages WHERE pending = 1 ORDER BY session_id;

-- name: RequeueLastUserMessage :execrows
UPDATE messages SET pending = 1
WHERE messages.id = (SELECT l.id FROM messages l WHERE l.session_id = ? ORDER BY l.pos DESC, l.id DESC LIMIT 1)
  AND messages.role = 'user' AND messages.pending = 0;

-- name: RependMessage :exec
UPDATE messages SET pending = 1 WHERE id = ? AND role = 'user';

-- The two statements below seek each session's transcript backwards along its
-- order (pos, then id, as ListMessages reads it) to the first message that
-- counts.

-- name: ListLastMessages :many
SELECT m.body, m.pos FROM sessions AS s JOIN messages AS m ON m.id = (
  SELECT l.id FROM messages l
   WHERE l.session_id = s.id AND l.pending = 0 AND l.role IN ('user', 'assistant')
   ORDER BY l.pos DESC, l.id DESC LIMIT 1);

-- name: ListLastMessagesOfSessions :many
SELECT m.body, m.pos FROM sessions AS s JOIN messages AS m ON m.id = (
  SELECT l.id FROM messages l
   WHERE l.session_id = s.id AND l.pending = 0 AND l.role IN ('user', 'assistant')
   ORDER BY l.pos DESC, l.id DESC LIMIT 1)
WHERE s.id IN (sqlc.slice('ids'));
