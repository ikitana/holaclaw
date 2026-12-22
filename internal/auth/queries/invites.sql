-- name: InsertInvite :exec
INSERT INTO invites (id, hash, kind, channel, user_id, scope, created_by, created_at, expires_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: HasBindings :one
SELECT EXISTS (SELECT 1 FROM bindings WHERE identity_id = ?);

-- name: GetInviteByHash :one
SELECT id, kind, channel, user_id, scope, created_by, expires_at, used_at, revoked_at
FROM invites WHERE hash = ?;

-- name: IsIdentityDisabled :one
SELECT EXISTS (SELECT 1 FROM identities WHERE id = ? AND status = 'disabled');

-- The guard is the WHERE clause, not the read before it: a concurrent
-- redeem that committed first leaves no row to update.

-- name: UseInvite :execrows
UPDATE invites SET used_at = ? WHERE id = ? AND used_at IS NULL AND revoked_at IS NULL;

-- name: ListInvites :many
SELECT id, kind, channel, user_id, scope, created_by, created_at, expires_at, used_at, revoked_at
FROM invites ORDER BY created_at, id;

-- name: RevokeInvite :execrows
UPDATE invites SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL;

-- name: InviteExists :one
SELECT 1 FROM invites WHERE id = ?;
