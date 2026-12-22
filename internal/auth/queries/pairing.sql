-- name: SetBindingPlatform :exec
UPDATE bindings SET platform = ? WHERE channel = ? AND alias = ?;

-- One statement reads the bindings with their tokens, so the counts always
-- match the list. last_used_at is the latest use of any of the binding's
-- tokens, revoked ones included.

-- name: ListDevices :many
SELECT b.alias, b.display, b.platform, b.created_at,
       count(CASE WHEN t.id IS NOT NULL AND t.revoked_at IS NULL THEN 1 END) AS tokens,
       max(t.last_used_at) AS last_used_at
FROM bindings b LEFT JOIN api_tokens t ON t.binding_id = b.alias
WHERE b.channel = ? AND b.identity_id = ?
GROUP BY b.alias ORDER BY b.created_at, b.alias;
