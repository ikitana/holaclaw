-- Only `user` rows are read: a page a tool fetched is content the agent was
-- handed, and it has no business being quoted in a list of what somebody
-- asked for.

-- name: ListTracePreviews :many
SELECT trace_id, text FROM messages
WHERE session_id = ? AND role = 'user' AND text <> ''
ORDER BY id;
