-- name: InsertTask :exec
INSERT INTO tasks (id, agent, name, prompt, schedule_kind, cron, at, delivery_kind, delivery,
  missed, max_steps, status, next_run, last_run, last_trace_id, parent_trace, created_by, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetTask :one
SELECT * FROM tasks WHERE id = ?;

-- name: ListTasks :many
SELECT * FROM tasks ORDER BY created_at DESC, id DESC;

-- name: ListActiveTasksByCreator :many
SELECT * FROM tasks WHERE status = 'active' AND created_by = ? ORDER BY created_at, id;

-- name: ListActiveTaskIDsByCreator :many
SELECT id FROM tasks WHERE created_by = ? AND status = 'active';

-- name: CountActiveTasksByCreator :one
SELECT COUNT(*) FROM tasks WHERE status = 'active' AND created_by = ?;

-- The tasks of a disabled creator are left out of the three statements below.
-- To the scheduler they are in the daemon's downtime: next_run stays where it
-- was, and RecoverCreator applies the missed-run policy when the creator is
-- back.

-- name: ListDueTasks :many
SELECT * FROM tasks
WHERE status = 'active' AND next_run IS NOT NULL AND next_run <= sqlc.arg(now)
  AND NOT EXISTS (SELECT 1 FROM identities i WHERE i.id = tasks.created_by AND i.status = 'disabled')
ORDER BY next_run, id;

-- name: EarliestNextRun :one
SELECT next_run FROM tasks
WHERE status = 'active' AND next_run IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM identities i WHERE i.id = tasks.created_by AND i.status = 'disabled')
ORDER BY next_run LIMIT 1;

-- name: ClaimTask :execrows
UPDATE tasks SET next_run = sqlc.narg(following), last_run = sqlc.arg(now)
WHERE tasks.id = sqlc.arg(id) AND tasks.status = 'active' AND tasks.next_run = sqlc.arg(read_next_run)
  AND NOT EXISTS (SELECT 1 FROM identities i WHERE i.id = tasks.created_by AND i.status = 'disabled');

-- name: ListLateTasksByCreator :many
SELECT * FROM tasks
WHERE status = 'active' AND next_run IS NOT NULL AND next_run <= sqlc.arg(now) AND created_by = sqlc.arg(created_by)
ORDER BY next_run, id;

-- name: SetTaskNextRun :exec
UPDATE tasks SET next_run = ? WHERE id = ?;

-- name: SetTaskStatus :exec
UPDATE tasks SET status = ?, next_run = NULL WHERE id = ?;

-- name: SetTaskLastTrace :exec
UPDATE tasks SET last_trace_id = ? WHERE id = ?;
