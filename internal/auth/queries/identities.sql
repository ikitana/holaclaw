-- name: GetOwner :one
SELECT id, name, role, created_at FROM identities WHERE role = 'owner' ORDER BY created_at, id LIMIT 1;

-- name: CountOwners :one
SELECT count(*) FROM identities WHERE role = 'owner';

-- name: InsertIdentity :exec
INSERT INTO identities (id, kind, name, role, status, created_at) VALUES (?, ?, ?, ?, ?, ?);

-- name: GetIdentityKind :one
SELECT kind FROM identities WHERE id = ?;

-- name: GetIdentityRoleStatus :one
SELECT role, status FROM identities WHERE id = ?;

-- name: ConfirmUser :exec
UPDATE identities SET name = ?, role = ?, status = 'confirmed' WHERE id = ?;

-- Confirming a room approves it, once: a room approved before keeps its first
-- approval. approver is NULL when nobody is known, as for the socket.

-- name: ConfirmRoom :exec
UPDATE identities SET name = sqlc.arg(name), status = 'confirmed',
  approved_at = COALESCE(approved_at, sqlc.arg(now)),
  approved_by = CASE WHEN approved_at IS NULL THEN sqlc.narg(approver) ELSE approved_by END
WHERE id = sqlc.arg(id);

-- name: SetIdentityStatus :exec
UPDATE identities SET status = ? WHERE id = ?;

-- name: UpdateIdentity :exec
UPDATE identities SET name = ?, role = ? WHERE id = ?;

-- name: DeleteIdentity :exec
DELETE FROM identities WHERE id = ?;

-- name: ListBindingsByIdentity :many
SELECT channel, alias, identity_id, display, platform, created_at FROM bindings
WHERE identity_id = ? ORDER BY created_at, channel, alias;

-- name: GetBindingHolder :one
SELECT identity_id FROM bindings WHERE channel = ? AND alias = ?;

-- name: CountBindingsByIdentity :one
SELECT count(*) FROM bindings WHERE identity_id = ?;

-- name: InsertBinding :exec
INSERT INTO bindings (channel, alias, identity_id, display, created_at) VALUES (?, ?, ?, ?, ?);

-- name: SetBindingDisplay :exec
UPDATE bindings SET display = ? WHERE channel = ? AND alias = ?;

-- name: DeleteBinding :exec
DELETE FROM bindings WHERE channel = ? AND alias = ?;
