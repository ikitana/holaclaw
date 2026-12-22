package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"holaclaw/internal/event"
	"holaclaw/internal/store/storedb"
)

// fromSessionRow maps a generated row to a Session.
func fromSessionRow(r storedb.Session) (Session, error) {
	s := Session{
		ID:            event.ID(r.ID),
		Key:           r.Key,
		Agent:         r.Agent,
		Kind:          SessionKind(r.Kind),
		UserID:        fromNullID(r.UserID),
		Title:         r.Title,
		PrefixHash:    r.PrefixHash,
		SummaryMsgID:  event.ID(r.SummaryMsgID),
		CompactFails:  int(r.CompactFails),
		TurnToken:     r.TurnToken,
		RunGeneration: r.RunGeneration,
		CreatedAt:     fromMS(r.CreatedAt),
		UpdatedAt:     fromMS(r.UpdatedAt),
		EndedAt:       timePtr(r.EndedAt),
		ArchivedAt:    timePtr(r.ArchivedAt),
	}
	if r.Origin != "" {
		if err := json.Unmarshal([]byte(r.Origin), &s.Origin); err != nil {
			return Session{}, fmt.Errorf("decode origin: %w", err)
		}
	}
	return s, nil
}

// EnsureSession creates the session for s.Key if it does not exist and returns
// the stored row either way, in one transaction (docs/sessions.md: registry
// lookup and mailbox creation are one atomic operation).
func (s *SQLite) EnsureSession(ctx context.Context, in Session) (Session, bool, error) {
	if in.Key == "" {
		return Session{}, false, errors.New("store: ensure session: empty key")
	}
	if in.ID == "" {
		in.ID = event.NewID()
	}
	if in.Kind == "" {
		in.Kind = SessionChat
	}
	origin, err := json.Marshal(in.Origin)
	if err != nil {
		return Session{}, false, fmt.Errorf("store: ensure session: %w", err)
	}
	now := ms(in.CreatedAt)
	var out Session
	var created bool
	err = s.writeTx(ctx, func(tx *sql.Tx) error {
		q := storedb.New(tx)
		n, err := q.InsertSession(ctx, storedb.InsertSessionParams{
			ID:            string(in.ID),
			Key:           in.Key,
			Agent:         in.Agent,
			Kind:          string(in.Kind),
			UserID:        nullID(in.UserID),
			Origin:        string(origin),
			Title:         in.Title,
			PrefixHash:    in.PrefixHash,
			SummaryMsgID:  string(in.SummaryMsgID),
			CompactFails:  int64(in.CompactFails),
			TurnToken:     in.TurnToken,
			RunGeneration: in.RunGeneration,
			CreatedAt:     now,
			UpdatedAt:     now,
		})
		if err != nil {
			return err
		}
		created = n == 1
		row, err := q.GetSessionByKey(ctx, in.Key)
		if err != nil {
			return err
		}
		out, err = fromSessionRow(row)
		return err
	})
	if err != nil {
		return Session{}, false, fmt.Errorf("store: ensure session: %w", err)
	}
	return out, created, nil
}

// AdoptSession gives an ownerless session to owner: deleting a room identity
// leaves its sessions with no user and their keys unchanged, so the room's next
// identity finds them.
func (s *SQLite) AdoptSession(ctx context.Context, id, owner event.ID) (Session, error) {
	user := string(owner)
	err := s.write(func(q *storedb.Queries) error {
		return q.AdoptSession(ctx, storedb.AdoptSessionParams{UserID: &user, ID: string(id)})
	})
	if err != nil {
		return Session{}, fmt.Errorf("store: adopt session: %w", err)
	}
	return s.GetSession(ctx, id)
}

// SetSessionArchive archives or unarchives a session and returns the row.
// Nothing else changes, updated_at included: the conversation is the same. An
// archived session keeps the time it was first archived.
func (s *SQLite) SetSessionArchive(ctx context.Context, id event.ID, to SessionArchive) (Session, error) {
	var err error
	switch to {
	case SessionArchived:
		now := time.Now().UnixMilli()
		err = s.write(func(q *storedb.Queries) error {
			return q.ArchiveSession(ctx, storedb.ArchiveSessionParams{Now: &now, ID: string(id)})
		})
	case SessionUnarchived:
		err = s.write(func(q *storedb.Queries) error { return q.UnarchiveSession(ctx, string(id)) })
	default:
		err = fmt.Errorf("unknown state %d", to)
	}
	if err != nil {
		return Session{}, fmt.Errorf("store: set session archive: %w", err)
	}
	return s.GetSession(ctx, id)
}

func (s *SQLite) GetSession(ctx context.Context, id event.ID) (Session, error) {
	row, err := s.q().GetSession(ctx, string(id))
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrNotFound
	}
	if err != nil {
		return Session{}, fmt.Errorf("store: get session: %w", err)
	}
	sess, err := fromSessionRow(row)
	if err != nil {
		return Session{}, fmt.Errorf("store: get session: %w", err)
	}
	return sess, nil
}

func (s *SQLite) ListSessions(ctx context.Context) ([]Session, error) {
	rows, err := s.q().ListSessions(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: list sessions: %w", err)
	}
	var out []Session
	for _, r := range rows {
		sess, err := fromSessionRow(r)
		if err != nil {
			return nil, fmt.Errorf("store: list sessions: %w", err)
		}
		out = append(out, sess)
	}
	return out, nil
}

// UpdateSessionContext records the result of a context build or compaction.
func (s *SQLite) UpdateSessionContext(ctx context.Context, id event.ID, prefixHash string, summaryMsgID event.ID, compactFails int) error {
	n, err := s.writeRows(func(q *storedb.Queries) (int64, error) {
		return q.UpdateSessionContext(ctx, storedb.UpdateSessionContextParams{
			PrefixHash:   prefixHash,
			SummaryMsgID: string(summaryMsgID),
			CompactFails: int64(compactFails),
			UpdatedAt:    time.Now().UnixMilli(),
			ID:           string(id),
		})
	})
	if err != nil {
		return fmt.Errorf("store: update session context: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// BeginTurn claims the session for one turn. A session that already holds a
// token is left alone (ErrTurnActive); HealTurns clears tokens left by a crash.
func (s *SQLite) BeginTurn(ctx context.Context, id event.ID) (string, int64, error) {
	token := string(event.NewID())
	var generation int64
	err := s.writeTx(ctx, func(tx *sql.Tx) error {
		q := storedb.New(tx)
		turn, err := q.GetSessionTurn(ctx, string(id))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if turn.TurnToken != "" {
			return ErrTurnActive
		}
		generation = turn.RunGeneration + 1
		return q.BeginSessionTurn(ctx, storedb.BeginSessionTurnParams{
			TurnToken: token, RunGeneration: generation, UpdatedAt: time.Now().UnixMilli(), ID: string(id),
		})
	})
	if err != nil {
		if errors.Is(err, ErrNotFound) || errors.Is(err, ErrTurnActive) {
			return "", 0, err
		}
		return "", 0, fmt.Errorf("store: begin turn: %w", err)
	}
	return token, generation, nil
}

// EndTurn clears the turn token only if it still matches.
func (s *SQLite) EndTurn(ctx context.Context, id event.ID, token string) error {
	err := s.writeTx(ctx, func(tx *sql.Tx) error {
		q := storedb.New(tx)
		n, err := q.EndSessionTurn(ctx, storedb.EndSessionTurnParams{
			UpdatedAt: time.Now().UnixMilli(), ID: string(id), TurnToken: token,
		})
		if err != nil || n == 1 {
			return err
		}
		// Nothing updated: either the session is gone or another turn owns it.
		if _, err := q.SessionExists(ctx, string(id)); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		return ErrTurnMismatch
	})
	if err != nil {
		if errors.Is(err, ErrNotFound) || errors.Is(err, ErrTurnMismatch) {
			return err
		}
		return fmt.Errorf("store: end turn: %w", err)
	}
	return nil
}

// HealTurns clears turn tokens left behind by a crash and reports the sessions
// that held one (docs/sessions.md: self-heal on start).
func (s *SQLite) HealTurns(ctx context.Context) ([]event.ID, error) {
	var ids []event.ID
	err := s.writeTx(ctx, func(tx *sql.Tx) error {
		q := storedb.New(tx)
		held, err := q.ListSessionsInTurn(ctx)
		if err != nil {
			return err
		}
		ids = toIDs(held)
		if len(ids) == 0 {
			return nil
		}
		return q.ClearSessionTurns(ctx, time.Now().UnixMilli())
	})
	if err != nil {
		return nil, fmt.Errorf("store: heal turns: %w", err)
	}
	return ids, nil
}

// DeleteSession removes the session with its messages and events, and drops
// blobs that no message references any more (docs/traceability.md).
func (s *SQLite) DeleteSession(ctx context.Context, id event.ID) error {
	var orphans []string
	err := s.writeTx(ctx, func(tx *sql.Tx) error {
		q := storedb.New(tx)
		if _, err := q.SessionExists(ctx, string(id)); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		// Candidates: blobs attached to this session's messages.
		candidates, err := q.ListSessionBlobs(ctx, string(id))
		if err != nil {
			return err
		}
		if err := q.DeleteSessionEvents(ctx, string(id)); err != nil {
			return err
		}
		// messages and message_blobs cascade from the session row.
		if err := q.DeleteSession(ctx, string(id)); err != nil {
			return err
		}
		for _, b := range candidates {
			n, err := q.CountBlobRefs(ctx, b)
			if err != nil {
				return err
			}
			if n > 0 {
				continue
			}
			if err := q.DeleteBlob(ctx, b); err != nil {
				return err
			}
			orphans = append(orphans, b)
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return err
		}
		return fmt.Errorf("store: delete session: %w", err)
	}
	s.removeBlobFiles(orphans)
	return nil
}
