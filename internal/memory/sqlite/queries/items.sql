-- The partition rule is the same in every read: an item is readable from its
-- own partition, and a shared note is readable from every partition of the
-- agent. The partition is always a bound parameter.

-- name: GetRecallIDByHash :one
SELECT id FROM memory_items WHERE agent = ? AND "partition" = ? AND layer = 'recall' AND source_hash = ?;

-- name: InsertItem :exec
INSERT INTO memory_items
  (id, agent, layer, text, about, visibility, "partition", user_id, role, session_id, trace_id, created_at, tokens, source_hash, tainted)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: SumNoteTokens :one
SELECT CAST(COALESCE(SUM(tokens), 0) AS INTEGER) FROM memory_items WHERE agent = ? AND layer = 'note';

-- name: GetVisibleItem :one
SELECT id, layer, text, about, visibility, agent, "partition", user_id, role, session_id, trace_id, created_at, tainted
FROM memory_items
WHERE id = ? AND agent = ? AND ("partition" = ? OR (layer = 'note' AND visibility = 'shared'));

-- name: DeleteVisibleItem :execrows
DELETE FROM memory_items
WHERE id = ? AND agent = ? AND ("partition" = ? OR (layer = 'note' AND visibility = 'shared'));

-- name: CountItemsByLayer :many
SELECT layer, COUNT(*) AS items, CAST(COALESCE(SUM(tokens), 0) AS INTEGER) AS tokens
FROM memory_items WHERE agent = ? GROUP BY layer;

-- name: DeleteSessionRecall :execrows
DELETE FROM memory_items WHERE session_id = ? AND layer = 'recall';

-- name: DeletePartitionItems :execrows
DELETE FROM memory_items WHERE "partition" = ? AND NOT (layer = 'note' AND visibility = 'shared');

-- name: ListPartitions :many
SELECT "partition",
  COUNT(*) FILTER (WHERE layer = 'note')   AS notes,
  COUNT(*) FILTER (WHERE layer = 'recall') AS recall,
  CAST(MAX(created_at) AS INTEGER)         AS last_written
FROM memory_items
WHERE agent = ?
GROUP BY "partition"
ORDER BY last_written DESC, "partition";
