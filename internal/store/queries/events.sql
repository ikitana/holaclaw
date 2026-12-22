-- name: InsertEvent :exec
INSERT INTO events (id, trace_id, span_id, parent_id, session_id, type, time, duration_ns, message_id, attrs, schema)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (id) DO NOTHING;

-- name: ListTraceEvents :many
SELECT * FROM events WHERE trace_id = ? ORDER BY id;

-- Walks events newest first, so a message received recently is found without
-- reading the whole log.

-- name: GetReceivedTrace :one
SELECT trace_id FROM events
WHERE type = sqlc.arg(type)
  AND json_extract(attrs, '$.channel') = sqlc.arg(channel)
  AND json_extract(attrs, '$.platform_msg_id') = sqlc.arg(platform_msg_id)
ORDER BY id DESC LIMIT 1;

-- The four statements below are one page of events with each combination of
-- its two optional filters, so each one keeps its index. A negative max is no
-- limit.

-- name: ListEvents :many
SELECT * FROM events ORDER BY id LIMIT sqlc.arg(max);

-- name: ListEventsAfter :many
SELECT * FROM events WHERE id > sqlc.arg(after) ORDER BY id LIMIT sqlc.arg(max);

-- name: ListSessionEvents :many
SELECT * FROM events WHERE session_id = sqlc.arg(session_id) ORDER BY id LIMIT sqlc.arg(max);

-- name: ListSessionEventsAfter :many
SELECT * FROM events WHERE id > sqlc.arg(after) AND session_id = sqlc.arg(session_id)
ORDER BY id LIMIT sqlc.arg(max);

-- name: PruneEvents :execrows
DELETE FROM events WHERE time < ?;

-- name: DeleteSessionEvents :exec
DELETE FROM events WHERE session_id = ?;
