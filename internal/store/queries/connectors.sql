-- name: PutConnector :exec
INSERT OR REPLACE INTO connectors (id, state, detail, server_name, server_version, session_id, client_id,
  cimd_refused, auth_meta, tools, scopes, last_check, failures, token_expiry, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetConnector :one
SELECT * FROM connectors WHERE id = ?;

-- name: ListConnectors :many
SELECT * FROM connectors ORDER BY id;

-- name: DeleteConnector :execrows
DELETE FROM connectors WHERE id = ?;
