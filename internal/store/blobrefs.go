package store

import (
	"context"
	"fmt"

	"holaclaw/internal/event"
)

// BlobSessions returns the sessions whose transcript references a blob, in id
// order and without duplicates. It is the authorization side of GET
// /v1/blobs/{id}: a blob is only readable by a caller who may read a session
// that carries it (docs/security.md). A blob nothing references yet — a fresh
// upload — yields an empty list, never an error.
func (s *SQLite) BlobSessions(ctx context.Context, blobID string) ([]event.ID, error) {
	ids, err := s.q().ListBlobSessions(ctx, blobID)
	if err != nil {
		return nil, fmt.Errorf("store: blob sessions: %w", err)
	}
	return toIDs(ids), nil
}
