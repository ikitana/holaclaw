-- Memory goes as ForgetPartition has it: everything in the partition, in every
-- agent, except shared notes.

-- name: DeletePartitionMemory :execrows
DELETE FROM memory_items WHERE "partition" = ? AND NOT (layer = 'note' AND visibility = 'shared');

-- name: DeleteTaskGrantsByCreator :exec
DELETE FROM grants WHERE grants.scope = 'task' AND grants.task_id IN
  (SELECT t.id FROM tasks t WHERE t.created_by = ? AND t.status = 'active');

-- name: CancelTasksByCreator :exec
UPDATE tasks SET status = 'cancelled', next_run = NULL WHERE created_by = ? AND status = 'active';
