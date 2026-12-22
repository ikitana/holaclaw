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

// Emit persists one trace event. Ephemeral types (model.token) are streamed
// but never stored, and a write failure is logged rather than returned: a
// trace must never break the run (docs/traceability.md).
func (s *SQLite) Emit(ctx context.Context, e event.Event) {
	if e.Type.Ephemeral() {
		return
	}
	if e.ID == "" {
		e.ID = event.NewIDAt(e.Time)
	}
	if e.Schema == 0 {
		e.Schema = event.SchemaVersion
	}
	attrs := string(e.Attrs)
	if attrs == "" {
		attrs = "{}"
	}
	err := s.write(func(q *storedb.Queries) error {
		return q.InsertEvent(ctx, storedb.InsertEventParams{
			ID:         string(e.ID),
			TraceID:    string(e.TraceID),
			SpanID:     string(e.SpanID),
			ParentID:   string(e.ParentID),
			SessionID:  string(e.SessionID),
			Type:       string(e.Type),
			Time:       ms(e.Time),
			DurationNs: int64(e.Duration),
			MessageID:  string(e.MessageID),
			Attrs:      attrs,
			Schema:     int64(e.Schema),
		})
	})
	if err != nil {
		s.log.Error("store: emit event", "type", e.Type, "trace_id", e.TraceID, "err", err)
	}
}

// fromEventRows maps the result of a list query.
func fromEventRows(rows []storedb.Event, err error) ([]event.Event, error) {
	if err != nil {
		return nil, fmt.Errorf("store: list events: %w", err)
	}
	var out []event.Event
	for _, r := range rows {
		out = append(out, event.Event{
			ID:        event.ID(r.ID),
			TraceID:   event.ID(r.TraceID),
			SpanID:    event.ID(r.SpanID),
			ParentID:  event.ID(r.ParentID),
			SessionID: event.ID(r.SessionID),
			Type:      event.Type(r.Type),
			Time:      fromMS(r.Time),
			Duration:  time.Duration(r.DurationNs),
			MessageID: event.ID(r.MessageID),
			Attrs:     []byte(r.Attrs),
			Schema:    int(r.Schema),
		})
	}
	return out, nil
}

// ListEvents returns every event of a trace, in id order.
func (s *SQLite) ListEvents(ctx context.Context, traceID event.ID) ([]event.Event, error) {
	return fromEventRows(s.q().ListTraceEvents(ctx, string(traceID)))
}

// ReceivedTrace walks events newest first, so a message received recently is
// found without reading the whole log.
func (s *SQLite) ReceivedTrace(ctx context.Context, channel, platformMsgID string) (event.ID, error) {
	id, err := s.q().GetReceivedTrace(ctx, storedb.GetReceivedTraceParams{
		Type: string(event.ChannelReceived), Channel: channel, PlatformMsgID: platformMsgID,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("store: received trace: %w", err)
	}
	return event.ID(id), nil
}

// ListEventsAfter pages events in id order, optionally restricted to one
// session (SSE resume via Last-Event-ID).
func (s *SQLite) ListEventsAfter(ctx context.Context, after event.ID, sessionID event.ID, limit int) ([]event.Event, error) {
	q, n := s.q(), limitOrAll(limit)
	switch {
	case after == "" && sessionID == "":
		return fromEventRows(q.ListEvents(ctx, n))
	case sessionID == "":
		return fromEventRows(q.ListEventsAfter(ctx, storedb.ListEventsAfterParams{After: string(after), Max: n}))
	case after == "":
		return fromEventRows(q.ListSessionEvents(ctx, storedb.ListSessionEventsParams{SessionID: string(sessionID), Max: n}))
	}
	return fromEventRows(q.ListSessionEventsAfter(ctx, storedb.ListSessionEventsAfterParams{
		After: string(after), SessionID: string(sessionID), Max: n,
	}))
}
