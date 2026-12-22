-- name: InsertIdentity :exec
INSERT INTO identities (id, kind, name, role, status, approved_at, approved_by, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetIdentity :one
SELECT * FROM identities WHERE id = ?;

-- name: ListIdentities :many
SELECT * FROM identities ORDER BY created_at, id;

-- name: DeleteIdentity :execrows
DELETE FROM identities WHERE id = ?;

-- name: ApproveIdentity :exec
UPDATE identities SET approved_at = ?, approved_by = ? WHERE id = ?;

-- name: InsertBinding :exec
INSERT INTO bindings (channel, alias, identity_id, display, created_at) VALUES (?, ?, ?, ?, ?);

-- name: GetBindingIdentity :one
SELECT sqlc.embed(i)
FROM bindings b JOIN identities i ON i.id = b.identity_id WHERE b.channel = ? AND b.alias = ?;

-- name: GetBindingIdentityID :one
SELECT identity_id FROM bindings WHERE channel = ? AND alias = ?;

-- sqlc expands the list to unnumbered parameters, so the one before it is
-- unnumbered too: a numbered one would share its slots.

-- name: ListAliasOwners :many
SELECT b.alias, b.identity_id, i.kind
FROM bindings b JOIN identities i ON i.id = b.identity_id
WHERE b.channel = ? AND b.alias IN (sqlc.slice('aliases'));

-- name: ListHeldAliases :many
SELECT alias FROM bindings WHERE channel = ? AND identity_id = ? ORDER BY alias;
