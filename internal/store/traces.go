package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"holaclaw/internal/event"
)

// Enumerating the traces of a session is not part of the Store contract: the
// agent path never needs it — a runner writes into the trace it already has —
// and a backend that cannot answer it still stores every event. It lives here
// as an optional interface instead, the way memory.PartitionLister does, so
// the one caller that needs it (a person browsing traces through the Control
// API) asks with a type assertion and is told `not implemented` when the
// backend cannot. Nothing is disclosed that getTrace would not already show
// the same principal: the summary counts a session's own events, and the
// preview is the user's own message.

// tracePreviewRunes is how much of the opening message a row carries. A list
// row is one line wide; the rest of it is one keystroke away in the trace.
const tracePreviewRunes = 120

// TraceSummary is one trace of a session as a list row.
type TraceSummary struct {
	TraceID   event.ID
	SessionID event.ID
	StartedAt time.Time // first event
	EndedAt   time.Time // last event
	Events    int
	ToolCalls int
	LastType  event.Type // type of the last event, which is how a running trace shows
	Preview   string     // first user message of the trace, clipped; may be empty
	// Usage is what the trace's model calls cost, summed under the one
	// accounting rule (event.UsageTypes).
	Usage event.Usage
}

// TraceLister is implemented by backends that can enumerate the traces of one
// session; the API answers 501 without it.
type TraceLister interface {
	ListTraces(ctx context.Context, sessionID event.ID) ([]TraceSummary, error)
}

// ListTraces summarises every trace of one session, newest first. It is one
// grouped pass over the session's events (the events_session index covers the
// lookup) plus one pass over its user messages for the previews, rather than
// a query per trace: a busy session holds thousands of events and a browser
// asks for this on every keystroke that moves the cursor.
func (s *SQLite) ListTraces(ctx context.Context, sessionID event.ID) ([]TraceSummary, error) {
	if sessionID == "" {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, listTracesSQL, string(event.ToolCallEvent), string(sessionID))
	if err != nil {
		return nil, fmt.Errorf("store: list traces: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []TraceSummary
	for rows.Next() {
		var (
			traceID, lastType string
			start, end        int64
			events, tools     int
			u                 event.Usage
		)
		dest := append([]any{&traceID, &start, &end, &events, &tools}, usageDest(&u)...)
		if err := rows.Scan(append(dest, &lastType)...); err != nil {
			return nil, fmt.Errorf("store: list traces: %w", err)
		}
		out = append(out, TraceSummary{
			TraceID:   event.ID(traceID),
			SessionID: sessionID,
			StartedAt: fromMS(start),
			EndedAt:   fromMS(end),
			Events:    events,
			ToolCalls: tools,
			LastType:  event.Type(lastType),
			Usage:     u,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list traces: %w", err)
	}
	if len(out) == 0 {
		return nil, nil
	}
	previews, err := s.tracePreviews(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Preview = previews[out[i].TraceID]
	}
	return out, nil
}

// tracePreviews reads the first user message of every trace of the session.
// Only `user` rows are read: a page a tool fetched is content the agent was
// handed, and it has no business being quoted in a list of what somebody
// asked for.
func (s *SQLite) tracePreviews(ctx context.Context, sessionID event.ID) (map[event.ID]string, error) {
	rows, err := s.q().ListTracePreviews(ctx, string(sessionID))
	if err != nil {
		return nil, fmt.Errorf("store: trace previews: %w", err)
	}
	out := map[event.ID]string{}
	for _, r := range rows {
		if r.TraceID == "" {
			continue
		}
		// Ordered by id, so the first row of a trace is the one that opened
		// it and every later one is left alone.
		if _, seen := out[event.ID(r.TraceID)]; !seen {
			out[event.ID(r.TraceID)] = clipRunes(oneLineText(r.Text), tracePreviewRunes)
		}
	}
	return out, nil
}

// oneLineText flattens a message for a row: a preview is one line wide, and a
// newline in it would break whatever is drawing the list.
func oneLineText(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func clipRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// UsageLister is implemented by backends that can total what a session's
// model calls cost. Like TraceLister it is optional: the API leaves the
// session totals out without it.
type UsageLister interface {
	// SessionUsage totals the given sessions — every session with events
	// when none is given — in one grouped pass. A session with no counted
	// events is absent from the map, which reads as zero.
	SessionUsage(ctx context.Context, ids ...event.ID) (map[event.ID]event.Usage, error)
}

// SessionUsage is one grouped pass over the events, keyed by session: the
// same rule, and the same SQL, as a trace summary's usage.
func (s *SQLite) SessionUsage(ctx context.Context, ids ...event.ID) (map[event.ID]event.Usage, error) {
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, string(id))
	}
	rows, err := s.db.QueryContext(ctx, sessionUsageSQL(len(ids)), args...)
	if err != nil {
		return nil, fmt.Errorf("store: session usage: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[event.ID]event.Usage{}
	for rows.Next() {
		var (
			id string
			u  event.Usage
		)
		if err := rows.Scan(append([]any{&id}, usageDest(&u)...)...); err != nil {
			return nil, fmt.Errorf("store: session usage: %w", err)
		}
		if !u.IsZero() {
			out[event.ID(id)] = u
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: session usage: %w", err)
	}
	return out, nil
}
