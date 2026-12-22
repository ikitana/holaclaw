package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"holaclaw/internal/event"
	"holaclaw/internal/store/storedb"
)

var _ SentStore = (*SQLite)(nil)

func (s *SQLite) PutSent(ctx context.Context, rows []Sent) error {
	if len(rows) == 0 {
		return nil
	}
	return s.writeTx(ctx, func(tx *sql.Tx) error {
		q := storedb.New(tx)
		for _, r := range rows {
			if r.Channel == "" || r.PlatformMsgID == "" || r.SessionID == "" {
				return errors.New("store: put sent: channel, platform id and session are required")
			}
			if err := q.PutSent(ctx, storedb.PutSentParams{
				Channel:       r.Channel,
				Conversation:  r.Conversation,
				PlatformMsgID: r.PlatformMsgID,
				SessionID:     string(r.SessionID),
				MessageID:     string(r.MessageID),
				ApprovalID:    string(r.ApprovalID),
				CreatedAt:     ms(r.CreatedAt),
			}); err != nil {
				return fmt.Errorf("store: put sent: %w", err)
			}
		}
		return nil
	})
}

func (s *SQLite) GetSent(ctx context.Context, channel, platformMsgID string) (Sent, error) {
	r, err := s.q().GetSent(ctx, storedb.GetSentParams{Channel: channel, PlatformMsgID: platformMsgID})
	if errors.Is(err, sql.ErrNoRows) {
		return Sent{}, ErrNotFound
	}
	if err != nil {
		return Sent{}, fmt.Errorf("store: get sent: %w", err)
	}
	return Sent{
		Channel:       channel,
		Conversation:  r.Conversation,
		PlatformMsgID: platformMsgID,
		SessionID:     event.ID(r.SessionID),
		MessageID:     event.ID(r.MessageID),
		ApprovalID:    event.ID(r.ApprovalID),
		CreatedAt:     fromMS(r.CreatedAt),
	}, nil
}

func (s *SQLite) PruneSent(ctx context.Context, before time.Time) (int64, error) {
	return s.writeRows(func(q *storedb.Queries) (int64, error) {
		return q.PruneSent(ctx, before.UnixMilli())
	})
}
