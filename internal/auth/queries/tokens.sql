-- Every read joins a token to its binding for the identity. A token whose
-- binding is gone has none. 'holaclaw' is event.ChannelHolaclaw.

-- name: GetToken :one
SELECT t.id, t.name, t.scope, t.binding_id, b.identity_id, t.origin, t.origin_ref, t.created_by,
  t.created_at, t.last_used_at, t.revoked_at, t.revoked_by
FROM api_tokens t LEFT JOIN bindings b ON b.channel = 'holaclaw' AND b.alias = t.binding_id
WHERE t.id = ?;

-- name: GetTokenByHash :one
SELECT t.hash, t.id, t.name, t.scope, t.binding_id, b.identity_id, t.origin, t.origin_ref, t.created_by,
  t.created_at, t.last_used_at, t.revoked_at, t.revoked_by
FROM api_tokens t LEFT JOIN bindings b ON b.channel = 'holaclaw' AND b.alias = t.binding_id
WHERE t.hash = ?;

-- ListTokens is one statement per combination of the identity and binding
-- filters, so each keeps its index: an optional filter written as
-- (? IS NULL OR col = ?) scans api_tokens. include_revoked = 1 keeps the
-- revoked tokens too.

-- name: ListTokens :many
SELECT t.id, t.name, t.scope, t.binding_id, b.identity_id, t.origin, t.origin_ref, t.created_by,
  t.created_at, t.last_used_at, t.revoked_at, t.revoked_by
FROM api_tokens t LEFT JOIN bindings b ON b.channel = 'holaclaw' AND b.alias = t.binding_id
WHERE (CAST(sqlc.arg(include_revoked) AS INTEGER) = 1 OR t.revoked_at IS NULL)
ORDER BY t.created_at, t.id;

-- name: ListTokensByIdentity :many
SELECT t.id, t.name, t.scope, t.binding_id, b.identity_id, t.origin, t.origin_ref, t.created_by,
  t.created_at, t.last_used_at, t.revoked_at, t.revoked_by
FROM api_tokens t LEFT JOIN bindings b ON b.channel = 'holaclaw' AND b.alias = t.binding_id
WHERE (CAST(sqlc.arg(include_revoked) AS INTEGER) = 1 OR t.revoked_at IS NULL)
  AND b.identity_id = sqlc.arg(identity_id)
ORDER BY t.created_at, t.id;

-- name: ListTokensByBinding :many
SELECT t.id, t.name, t.scope, t.binding_id, b.identity_id, t.origin, t.origin_ref, t.created_by,
  t.created_at, t.last_used_at, t.revoked_at, t.revoked_by
FROM api_tokens t LEFT JOIN bindings b ON b.channel = 'holaclaw' AND b.alias = t.binding_id
WHERE (CAST(sqlc.arg(include_revoked) AS INTEGER) = 1 OR t.revoked_at IS NULL)
  AND t.binding_id = sqlc.arg(binding_id)
ORDER BY t.created_at, t.id;

-- name: ListTokensByIdentityAndBinding :many
SELECT t.id, t.name, t.scope, t.binding_id, b.identity_id, t.origin, t.origin_ref, t.created_by,
  t.created_at, t.last_used_at, t.revoked_at, t.revoked_by
FROM api_tokens t LEFT JOIN bindings b ON b.channel = 'holaclaw' AND b.alias = t.binding_id
WHERE (CAST(sqlc.arg(include_revoked) AS INTEGER) = 1 OR t.revoked_at IS NULL)
  AND b.identity_id = sqlc.arg(identity_id) AND t.binding_id = sqlc.arg(binding_id)
ORDER BY t.created_at, t.id;

-- name: CountActiveTokensByBinding :many
SELECT b.alias, count(t.id) AS tokens FROM bindings b
LEFT JOIN api_tokens t ON t.binding_id = b.alias AND t.revoked_at IS NULL
WHERE b.channel = ? AND b.identity_id = ? GROUP BY b.alias;

-- name: InsertToken :exec
INSERT INTO api_tokens (id, name, scope, hash, binding_id, origin, origin_ref, created_by, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: SetTokenScope :exec
UPDATE api_tokens SET scope = ? WHERE id = ?;

-- name: TouchToken :exec
UPDATE api_tokens SET last_used_at = ? WHERE id = ?;

-- name: RevokeToken :execrows
UPDATE api_tokens SET revoked_at = ?, revoked_by = ? WHERE id = ? AND revoked_at IS NULL;

-- Follows the rotations of a revoked token to the one still active, if any.

-- name: GetActiveRotation :one
WITH RECURSIVE chain(id, revoked_at) AS (
  SELECT a.id, a.revoked_at FROM api_tokens a WHERE a.origin = 'rotate' AND a.origin_ref = ?
  UNION ALL
  SELECT t.id, t.revoked_at FROM api_tokens t JOIN chain c ON t.origin = 'rotate' AND t.origin_ref = c.id)
SELECT id FROM chain WHERE revoked_at IS NULL LIMIT 1;

-- The statements below come in pairs: the active tokens of a binding, or of an
-- identity, are read as they were and then changed, with the same match.

-- name: ListActiveTokensByBinding :many
SELECT t.id, t.name, t.scope, t.binding_id, b.identity_id, t.origin, t.origin_ref, t.created_by,
  t.created_at, t.last_used_at, t.revoked_at, t.revoked_by
FROM api_tokens t LEFT JOIN bindings b ON b.channel = 'holaclaw' AND b.alias = t.binding_id
WHERE t.revoked_at IS NULL AND t.binding_id = ?;

-- name: RevokeTokensByBinding :exec
UPDATE api_tokens SET revoked_at = sqlc.arg(revoked_at), revoked_by = sqlc.arg(revoked_by)
WHERE api_tokens.id IN (SELECT t.id FROM api_tokens t LEFT JOIN bindings b ON b.channel = 'holaclaw' AND b.alias = t.binding_id
  WHERE t.revoked_at IS NULL AND t.binding_id = sqlc.arg(binding_id));

-- name: ListActiveTokensByIdentity :many
SELECT t.id, t.name, t.scope, t.binding_id, b.identity_id, t.origin, t.origin_ref, t.created_by,
  t.created_at, t.last_used_at, t.revoked_at, t.revoked_by
FROM api_tokens t LEFT JOIN bindings b ON b.channel = 'holaclaw' AND b.alias = t.binding_id
WHERE t.revoked_at IS NULL AND b.identity_id = ?;

-- name: RevokeTokensByIdentity :exec
UPDATE api_tokens SET revoked_at = sqlc.arg(revoked_at), revoked_by = sqlc.arg(revoked_by)
WHERE api_tokens.id IN (SELECT t.id FROM api_tokens t LEFT JOIN bindings b ON b.channel = 'holaclaw' AND b.alias = t.binding_id
  WHERE t.revoked_at IS NULL AND b.identity_id = sqlc.arg(identity_id));

-- name: ListActiveAdminTokensByIdentity :many
SELECT t.id, t.name, t.scope, t.binding_id, b.identity_id, t.origin, t.origin_ref, t.created_by,
  t.created_at, t.last_used_at, t.revoked_at, t.revoked_by
FROM api_tokens t LEFT JOIN bindings b ON b.channel = 'holaclaw' AND b.alias = t.binding_id
WHERE t.revoked_at IS NULL AND t.scope = 'admin' AND b.identity_id = ?;

-- name: LowerAdminTokensByIdentity :exec
UPDATE api_tokens SET scope = 'client'
WHERE api_tokens.id IN (SELECT t.id FROM api_tokens t LEFT JOIN bindings b ON b.channel = 'holaclaw' AND b.alias = t.binding_id
  WHERE t.revoked_at IS NULL AND t.scope = 'admin' AND b.identity_id = ?);
