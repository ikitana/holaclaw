-- Every search carries the partition rule of items.sql, and an optional filter
-- on who the item is about. The layer filter is optional too. It is a second
-- statement, because SQLite picks another index when the layer is bound. Two
-- of those are in handwritten_sql.go.

-- name: ListRecentItems :many
SELECT id, layer, text, about, visibility, agent, "partition", user_id, role, session_id, trace_id, created_at, tainted
FROM memory_items
WHERE agent = sqlc.arg(agent)
  AND ("partition" = sqlc.arg(partition) OR (layer = 'note' AND visibility = 'shared'))
  AND (CAST(sqlc.narg(about) AS TEXT) IS NULL OR lower(about) = lower(CAST(sqlc.narg(about) AS TEXT)))
ORDER BY created_at DESC, id DESC LIMIT sqlc.arg(k);

-- The BM25 top-K. memory_fts(?) is FTS5's table-valued form of
-- `memory_fts MATCH ?`: sqlc does not know the hidden column the operator
-- form names.

-- name: MatchItems :many
SELECT i.id, i.layer, i.text, i.about, i.visibility, i.agent, i."partition", i.user_id, i.role,
  i.session_id, i.trace_id, i.created_at, i.tainted, bm25(memory_fts) AS score
FROM memory_fts(CAST(sqlc.arg(match) AS TEXT)) JOIN memory_items i ON i.rowid = memory_fts.rowid
WHERE i.agent = sqlc.arg(agent)
  AND (i."partition" = sqlc.arg(partition) OR (i.layer = 'note' AND i.visibility = 'shared'))
  AND (CAST(sqlc.narg(about) AS TEXT) IS NULL OR lower(i.about) = lower(CAST(sqlc.narg(about) AS TEXT)))
ORDER BY score LIMIT sqlc.arg(k);

-- The visible items that have a vector of the given model.

-- name: ListEmbeddedItems :many
SELECT i.id, i.layer, i.text, i.about, i.visibility, i.agent, i."partition", i.user_id, i.role,
  i.session_id, i.trace_id, i.created_at, i.tainted
FROM memory_items i JOIN memory_vectors v ON v.item_id = i.id
WHERE v.model = sqlc.arg(model) AND i.agent = sqlc.arg(agent)
  AND (i."partition" = sqlc.arg(partition) OR (i.layer = 'note' AND i.visibility = 'shared'))
  AND (CAST(sqlc.narg(about) AS TEXT) IS NULL OR lower(i.about) = lower(CAST(sqlc.narg(about) AS TEXT)));

-- The layers come last: sqlc binds a slice without numbers, so SQLite numbers
-- it after the highest parameter before it, and a numbered one after it would
-- be bound to a layer.

-- name: ListEmbeddedItemsInLayers :many
SELECT i.id, i.layer, i.text, i.about, i.visibility, i.agent, i."partition", i.user_id, i.role,
  i.session_id, i.trace_id, i.created_at, i.tainted
FROM memory_items i JOIN memory_vectors v ON v.item_id = i.id
WHERE v.model = sqlc.arg(model) AND i.agent = sqlc.arg(agent)
  AND (i."partition" = sqlc.arg(partition) OR (i.layer = 'note' AND i.visibility = 'shared'))
  AND (CAST(sqlc.narg(about) AS TEXT) IS NULL OR lower(i.about) = lower(CAST(sqlc.narg(about) AS TEXT)))
  AND i.layer IN (sqlc.slice('layers'));
