-- name: GetItemText :one
SELECT text, trace_id, session_id FROM memory_items WHERE id = ?;

-- name: GetCachedEmbedding :one
SELECT dims, vec FROM embedding_cache WHERE provider = ? AND model = ? AND hash = ?;

-- name: PutCachedEmbedding :exec
INSERT OR REPLACE INTO embedding_cache (provider, model, hash, dims, vec, created_at) VALUES (?, ?, ?, ?, ?, ?);

-- name: PutVector :exec
INSERT OR REPLACE INTO memory_vectors (item_id, model, dims, vec) VALUES (?, ?, ?, ?);

-- Items without a vector of the given model are pending: never embedded, or
-- embedded by a model that was swapped out since.

-- name: CountPendingItems :one
SELECT COUNT(*) FROM memory_items i
  LEFT JOIN memory_vectors v ON v.item_id = i.id AND v.model = ?
WHERE i.agent = ? AND v.item_id IS NULL;

-- name: ListPendingItems :many
SELECT i.id, i.text FROM memory_items i
  LEFT JOIN memory_vectors v ON v.item_id = i.id AND v.model = ?
WHERE i.agent = ? AND v.item_id IS NULL
ORDER BY i.id LIMIT ?;

-- name: GetVectorDims :one
SELECT dims FROM memory_vectors WHERE model = ? LIMIT 1;

-- name: ListVectors :many
SELECT item_id, dims, vec FROM memory_vectors WHERE model = ? AND item_id IN (sqlc.slice('item_ids'));
