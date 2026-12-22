package store

import (
	"context"
	"time"

	"holaclaw/internal/store/storedb"
)

// PruneEvents deletes trace events older than the cutoff and reports how many
// went. Messages are never pruned here: they are the conversation, and they
// go with their session (docs/traceability.md: retention is configuration).
func (s *SQLite) PruneEvents(ctx context.Context, before time.Time) (int64, error) {
	return s.writeRows(func(q *storedb.Queries) (int64, error) {
		return q.PruneEvents(ctx, before.UnixMilli())
	})
}
