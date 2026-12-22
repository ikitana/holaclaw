package sqlite

import (
	"context"
	"strings"

	"holaclaw/internal/memory"
	"holaclaw/internal/memory/sqlite/memdb"
)

// These are the statements sqlc cannot check. Both are the layer-filtered
// form of a statement in queries/search.sql, and both have a LIMIT after
// the list of layers. sqlc accepts them, and generates code that binds them
// wrong: it numbers every parameter but those of a sqlc.slice, so with two
// layers SQLite gives the second one the number of the parameter after the
// list. Here every parameter is a plain `?`, bound in the order it is written.

// listRecentItemsInLayers is ListRecentItems with the layer filter.
func (s *Store) listRecentItemsInLayers(ctx context.Context, q memory.Query, layers []string) ([]itemRow, error) {
	about := aboutFilter(q)
	args := []any{q.Agent, q.Partition}
	for _, l := range layers {
		args = append(args, l)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, layer, text, about, visibility, agent, "partition", user_id, role, session_id, trace_id, created_at, tainted
		   FROM memory_items
		  WHERE agent = ?
		    AND ("partition" = ? OR (layer = 'note' AND visibility = 'shared'))
		    AND layer IN (`+placeholders(len(layers))+`)
		    AND (CAST(? AS TEXT) IS NULL OR lower(about) = lower(CAST(? AS TEXT)))
		  ORDER BY created_at DESC, id DESC LIMIT ?`,
		append(args, about, about, candidateK)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	var out []itemRow
	for rows.Next() {
		var r itemRow
		if err := rows.Scan(itemDest(&r)...); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// matchItemsInLayers is MatchItems with the layer filter.
func (s *Store) matchItemsInLayers(ctx context.Context, q memory.Query, match string, layers []string) ([]memdb.MatchItemsRow, error) {
	about := aboutFilter(q)
	args := []any{match, q.Agent, q.Partition}
	for _, l := range layers {
		args = append(args, l)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT i.id, i.layer, i.text, i.about, i.visibility, i.agent, i."partition", i.user_id, i.role,
		        i.session_id, i.trace_id, i.created_at, i.tainted, bm25(memory_fts) AS score
		   FROM memory_fts(CAST(? AS TEXT)) JOIN memory_items i ON i.rowid = memory_fts.rowid
		  WHERE i.agent = ?
		    AND (i."partition" = ? OR (i.layer = 'note' AND i.visibility = 'shared'))
		    AND i.layer IN (`+placeholders(len(layers))+`)
		    AND (CAST(? AS TEXT) IS NULL OR lower(i.about) = lower(CAST(? AS TEXT)))
		  ORDER BY score LIMIT ?`,
		append(args, about, about, candidateK)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	var out []memdb.MatchItemsRow
	for rows.Next() {
		var r itemRow
		var score float64
		if err := rows.Scan(append(itemDest(&r), &score)...); err != nil {
			return nil, err
		}
		out = append(out, memdb.MatchItemsRow{
			ID: r.ID, Layer: r.Layer, Text: r.Text, About: r.About, Visibility: r.Visibility,
			Agent: r.Agent, Partition: r.Partition, UserID: r.UserID, Role: r.Role,
			SessionID: r.SessionID, TraceID: r.TraceID, CreatedAt: r.CreatedAt, Tainted: r.Tainted,
			Score: score,
		})
	}
	return out, rows.Err()
}

// itemDest is where a scan of the item columns goes, in their order.
func itemDest(r *itemRow) []any {
	return []any{
		&r.ID, &r.Layer, &r.Text, &r.About, &r.Visibility, &r.Agent, &r.Partition, &r.UserID, &r.Role,
		&r.SessionID, &r.TraceID, &r.CreatedAt, &r.Tainted,
	}
}

// placeholders is the `?,?,?` of an IN list of n values.
func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}
