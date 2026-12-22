-- name: InsertGrant :exec
INSERT INTO grants (id, agent, tool, pattern, scope, session_id, task_id, user_id, created_by, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: ListGrantsByAgent :many
SELECT * FROM grants WHERE agent = ? ORDER BY created_at DESC, id DESC;

-- The session and always grants are the personal ones. Those of one person
-- are their own statements: they go through the grants_user index.

-- name: ListPersonalGrants :many
SELECT * FROM grants WHERE scope IN ('session','always') ORDER BY created_at DESC, id DESC;

-- name: ListPersonalGrantsByUser :many
SELECT * FROM grants WHERE scope IN ('session','always') AND user_id = ?
ORDER BY created_at DESC, id DESC;

-- name: DeleteGrant :exec
DELETE FROM grants WHERE id = ?;

-- name: DeletePersonalGrants :execrows
DELETE FROM grants WHERE scope IN ('session','always');

-- name: DeletePersonalGrantsByUser :execrows
DELETE FROM grants WHERE scope IN ('session','always') AND user_id = ?;

-- The grants whose scope reaches one call, newest first. The scope and the
-- person are filtered here, so a newer grant of someone else never hides an
-- older one that matches.

-- name: ListMatchingGrants :many
SELECT * FROM grants
WHERE agent = sqlc.arg(agent) AND tool = sqlc.arg(tool) AND (
  (scope = 'always' AND user_id = sqlc.arg(user_id) AND sqlc.arg(user_id) != '') OR
  (scope = 'session' AND user_id = sqlc.arg(user_id) AND sqlc.arg(user_id) != ''
    AND session_id = sqlc.arg(session_id) AND sqlc.arg(session_id) != '') OR
  (scope = 'task' AND task_id = sqlc.arg(task_id) AND sqlc.arg(task_id) != ''))
ORDER BY created_at DESC, id DESC;
