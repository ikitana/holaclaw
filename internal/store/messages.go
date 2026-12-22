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

// AppendMessage stores a message and links the blobs of its attachments.
// Re-storing the same id is a no-op (client ids are idempotency keys).
func (s *SQLite) AppendMessage(ctx context.Context, m event.Message, pending bool) (bool, error) {
	if m.SessionID == "" {
		return false, errors.New("store: append message: empty session id")
	}
	if m.ID == "" {
		m.ID = event.NewID()
	}
	if m.Schema == 0 {
		m.Schema = event.SchemaVersion
	}
	if m.CreatedAt.IsZero() {
		m.CreatedAt = m.ID.Time()
	}
	body, err := json.Marshal(m)
	if err != nil {
		return false, fmt.Errorf("store: append message: %w", err)
	}
	var pendingFlag int64
	if pending {
		pendingFlag = 1
	}
	var inserted bool
	err = s.writeTx(ctx, func(tx *sql.Tx) error {
		q := storedb.New(tx)
		pos := m.Pos
		if pos == "" && !pending {
			// Placed after the transcript's end even when the clock is behind
			// it: a taken mailbox entry can sit ahead of the clock, and the
			// answer to it must not sort before it.
			last, err := q.GetLastPos(ctx, string(m.SessionID))
			if err != nil {
				return err
			}
			pos = m.ID
			if pos <= event.ID(last) {
				pos = posAfter(event.ID(last))
			}
		}
		if pos == "" {
			pos = m.ID // a mailbox entry; TakePending places it
		}
		n, err := q.InsertMessage(ctx, storedb.InsertMessageParams{
			ID:        string(m.ID),
			SessionID: string(m.SessionID),
			TraceID:   string(m.TraceID),
			Role:      string(m.Role),
			Text:      m.Text,
			Body:      string(body),
			Pending:   pendingFlag,
			CreatedAt: ms(m.CreatedAt),
			Pos:       string(pos),
		})
		if err != nil {
			return err
		}
		inserted = n == 1
		if !inserted {
			return nil
		}
		// Attachments whose blob is already stored become message_blobs rows;
		// an attachment with no stored blob is simply not linked.
		for _, a := range m.Attachments {
			if a.BlobID == "" {
				continue
			}
			if _, err := q.BlobExists(ctx, a.BlobID); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					continue
				}
				return err
			}
			if err := q.LinkMessageBlob(ctx, storedb.LinkMessageBlobParams{MessageID: string(m.ID), BlobID: a.BlobID}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("store: append message: %w", err)
	}
	return inserted, nil
}

func decodeMessage(body string) (event.Message, error) {
	var m event.Message
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		return event.Message{}, fmt.Errorf("decode message: %w", err)
	}
	return m, nil
}

func (s *SQLite) GetMessage(ctx context.Context, id event.ID) (event.Message, error) {
	r, err := s.q().GetMessage(ctx, string(id))
	if errors.Is(err, sql.ErrNoRows) {
		return event.Message{}, ErrNotFound
	}
	if err != nil {
		return event.Message{}, fmt.Errorf("store: get message: %w", err)
	}
	m, err := decodeMessage(r.Body)
	m.Pos = event.ID(r.Pos)
	return m, err
}

// ListMessages returns the transcript of a session in transcript order (pos),
// excluding pending mailbox entries. after is a message id: the transcript
// resumes past that message's place.
func (s *SQLite) ListMessages(ctx context.Context, sessionID, after event.ID, limit int) ([]event.Message, error) {
	if after == "" {
		return fromMessageRows(s.q().ListMessages(ctx, storedb.ListMessagesParams{
			SessionID: string(sessionID), Max: limitOrAll(limit),
		}))
	}
	return fromMessageRows(s.q().ListMessagesAfter(ctx, storedb.ListMessagesAfterParams{
		SessionID: string(sessionID), After: string(after), Max: limitOrAll(limit),
	}))
}

// TakePending atomically un-marks and returns the session's mailbox entries,
// in id order. Each one takes a place after everything already in the
// transcript: a message that arrived while a turn ran sorts after that turn's
// answer, not before it. With perMention it stops at the first message that
// mentions the bot, so a room answers each request on its own; what follows
// stays pending for the next turn.
func (s *SQLite) TakePending(ctx context.Context, sessionID event.ID, perMention bool) ([]event.Message, error) {
	var out []event.Message
	err := s.writeTx(ctx, func(tx *sql.Tx) error {
		q := storedb.New(tx)
		last, err := q.GetLastPos(ctx, string(sessionID))
		if err != nil {
			return err
		}
		bodies, err := q.ListPendingMessages(ctx, string(sessionID))
		if err != nil {
			return err
		}
		for _, body := range bodies {
			m, err := decodeMessage(body)
			if err != nil {
				return err
			}
			out = append(out, m)
		}
		if perMention {
			for i, m := range out {
				if m.Mentioned {
					out = out[:i+1]
					break
				}
			}
		}
		pos := event.ID(last)
		for i := range out {
			pos = posAfter(pos)
			out[i].Pos = pos
			if err := q.TakeMessage(ctx, storedb.TakeMessageParams{Pos: string(pos), ID: string(out[i].ID)}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("store: take pending: %w", err)
	}
	return out, nil
}

// posAfter returns a new id that sorts after last: a fresh one, or one a
// millisecond past last when the clock is behind it.
func posAfter(last event.ID) event.ID {
	p := event.NewID()
	if p <= last {
		p = event.NewIDAt(last.Time().Add(time.Millisecond))
	}
	return p
}

// SessionsWithPending lists sessions holding unconsumed mailbox entries.
func (s *SQLite) SessionsWithPending(ctx context.Context) ([]event.ID, error) {
	ids, err := s.q().ListSessionsWithPending(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: sessions with pending: %w", err)
	}
	return toIDs(ids), nil
}

// ListTraceMessages returns every message of one trace, in transcript order.
func (s *SQLite) ListTraceMessages(ctx context.Context, traceID event.ID) ([]event.Message, error) {
	return fromMessageRows(s.q().ListTraceMessages(ctx, string(traceID)))
}

// messageRow is a row of any generated query that lists messages: each one
// gets a type of its own, all with the same two columns.
type messageRow interface {
	storedb.ListMessagesRow | storedb.ListMessagesAfterRow | storedb.ListTraceMessagesRow |
		storedb.ListLastMessagesRow | storedb.ListLastMessagesOfSessionsRow
}

// fromMessageRows maps the result of a list query.
func fromMessageRows[R messageRow](rows []R, err error) ([]event.Message, error) {
	if err != nil {
		return nil, fmt.Errorf("store: list messages: %w", err)
	}
	var out []event.Message
	for _, row := range rows {
		r := storedb.ListMessagesRow(row)
		m, err := decodeMessage(r.Body)
		if err != nil {
			return nil, fmt.Errorf("store: list messages: %w", err)
		}
		m.Pos = event.ID(r.Pos)
		out = append(out, m)
	}
	return out, nil
}

// RequeueLastUser marks the newest message of a session as pending again when
// it is a user message with no answer after it. The daemon calls it for
// sessions healed after a crash inside a turn, so the input is replayed
// instead of staying unanswered. It reports whether a message was requeued.
func (s *SQLite) RequeueLastUser(ctx context.Context, sessionID event.ID) (bool, error) {
	n, err := s.writeRows(func(q *storedb.Queries) (int64, error) {
		return q.RequeueLastUserMessage(ctx, string(sessionID))
	})
	return n > 0, err
}

// SetDerived records text derived from one attachment (transcript, image
// description) on its stored message. Messages are otherwise immutable.
func (s *SQLite) SetDerived(ctx context.Context, messageID, attachmentID event.ID, d event.Derived) error {
	return s.writeTx(ctx, func(tx *sql.Tx) error {
		q := storedb.New(tx)
		body, err := q.GetMessageBody(ctx, string(messageID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		var m event.Message
		if err := json.Unmarshal([]byte(body), &m); err != nil {
			return err
		}
		found := false
		for i := range m.Attachments {
			if m.Attachments[i].ID == attachmentID {
				m.Attachments[i].Derived = &d
				found = true
			}
		}
		if !found {
			return ErrNotFound
		}
		out, err := json.Marshal(m)
		if err != nil {
			return err
		}
		return q.SetMessageBody(ctx, storedb.SetMessageBodyParams{Body: string(out), ID: string(messageID)})
	})
}

// Repend puts messages back in the mailbox. The session manager calls it when
// a turn was cut short by a shutdown, so the restart replays the input
// instead of losing it (docs/sessions.md).
func (s *SQLite) Repend(ctx context.Context, ids []event.ID) error {
	return s.writeTx(ctx, func(tx *sql.Tx) error {
		q := storedb.New(tx)
		for _, id := range ids {
			if err := q.RependMessage(ctx, string(id)); err != nil {
				return err
			}
		}
		return nil
	})
}

// LastMessageLister is implemented by backends that can read the last
// message of many sessions at once. Optional like UsageLister: the API
// leaves the session preview out without it.
type LastMessageLister interface {
	// LastMessages returns the newest user or assistant message of the given
	// sessions — of every session when none is given — in one pass, skipping
	// mailbox entries. A session with no such message is absent from the map.
	LastMessages(ctx context.Context, ids ...event.ID) (map[event.ID]event.Message, error)
}

// LastMessages seeks each session's transcript backwards along its order
// (pos, then id, as ListMessages reads it) to the first message that counts.
func (s *SQLite) LastMessages(ctx context.Context, ids ...event.ID) (map[event.ID]event.Message, error) {
	var (
		msgs []event.Message
		err  error
	)
	if len(ids) == 0 {
		msgs, err = fromMessageRows(s.q().ListLastMessages(ctx))
	} else {
		msgs, err = fromMessageRows(s.q().ListLastMessagesOfSessions(ctx, fromIDs(ids)))
	}
	if err != nil {
		return nil, fmt.Errorf("store: last messages: %w", err)
	}
	out := make(map[event.ID]event.Message, len(msgs))
	for _, m := range msgs {
		out[m.SessionID] = m
	}
	return out, nil
}
