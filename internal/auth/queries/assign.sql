-- name: MoveBindings :execrows
UPDATE bindings SET identity_id = sqlc.arg(target) WHERE identity_id = sqlc.arg(source);

-- A recall summary the target already holds would break the dedupe index
-- on the move; the guest's copy is the one dropped.

-- name: DeleteDuplicateRecall :execrows
DELETE FROM memory_items AS g WHERE g."partition" = sqlc.arg(source) AND g.layer = 'recall' AND g.source_hash <> ''
  AND EXISTS (SELECT 1 FROM memory_items t WHERE t.agent = g.agent AND t."partition" = sqlc.arg(target)
              AND t.layer = 'recall' AND t.source_hash = g.source_hash);

-- Only the guest's own rows change author: a row someone else wrote into
-- the partition keeps its provenance.

-- name: MoveMemory :execrows
UPDATE memory_items SET "partition" = sqlc.arg(target),
  user_id = CASE WHEN user_id = sqlc.arg(source_user) THEN sqlc.arg(target_user) ELSE user_id END
WHERE "partition" = sqlc.arg(source);

-- name: EndSessionsByUser :execrows
UPDATE sessions SET ended_at = ? WHERE user_id = ? AND ended_at IS NULL;

-- name: GetBindingOwner :one
SELECT n.id, n.kind, n.status FROM bindings b JOIN identities n ON n.id = b.identity_id
WHERE b.channel = ? AND b.alias = ?;
