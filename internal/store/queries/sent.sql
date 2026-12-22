-- name: PutSent :exec
INSERT OR REPLACE INTO sent_messages
  (channel, conversation, platform_msg_id, session_id, message_id, approval_id, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?);

-- name: GetSent :one
SELECT conversation, session_id, message_id, approval_id, created_at
FROM sent_messages WHERE channel = ? AND platform_msg_id = ?;

-- name: PruneSent :execrows
DELETE FROM sent_messages WHERE created_at < ?;
