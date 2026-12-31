package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"holaclaw/internal/event"
)

// emitAt writes one event of a trace at a fixed instant, which is what the
// summaries are built out of.
func emitAt(t *testing.T, s *SQLite, sessionID, traceID event.ID, typ event.Type, at time.Time) {
	t.Helper()
	s.Emit(context.Background(), event.Event{
		ID:        event.NewIDAt(at),
		TraceID:   traceID,
		SpanID:    event.NewIDAt(at),
		SessionID: sessionID,
		Type:      typ,
		Time:      at,
	})
}

// mustMessage stores one transcript entry of a trace.
func mustMessage(t *testing.T, s *SQLite, sessionID, traceID event.ID, role event.Role, text string) {
	t.Helper()
	if _, err := s.AppendMessage(context.Background(), event.Message{
		ID: event.NewID(), SessionID: sessionID, TraceID: traceID, Role: role, Text: text,
	}, false); err != nil {
		t.Fatalf("append message: %v", err)
	}
}

func TestListTracesSummarisesEveryTraceOfTheSession(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	one := mustSession(t, s, "one")
	two := mustSession(t, s, "two")

	t0 := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	older, newer, elsewhere := event.NewIDAt(t0), event.NewIDAt(t0.Add(time.Minute)), event.NewIDAt(t0)

	emitAt(t, s, one.ID, older, event.RunStarted, t0)
	emitAt(t, s, one.ID, older, event.ToolCallEvent, t0.Add(time.Second))
	emitAt(t, s, one.ID, older, event.ToolCallEvent, t0.Add(2*time.Second))
	emitAt(t, s, one.ID, older, event.RunFinished, t0.Add(3*time.Second))

	emitAt(t, s, one.ID, newer, event.RunStarted, t0.Add(time.Minute))
	emitAt(t, s, one.ID, newer, event.ModelRequest, t0.Add(time.Minute+time.Second))

	emitAt(t, s, two.ID, elsewhere, event.RunStarted, t0)

	// The message that opened the older trace, and one the agent wrote back:
	// only the user's own text may become a preview.
	mustMessage(t, s, one.ID, older, event.RoleUser, "  what is\nthe deploy status?  ")
	mustMessage(t, s, one.ID, older, event.RoleUser, "and the second thing I asked")
	mustMessage(t, s, one.ID, older, event.RoleAssistant, "it is green")
	mustMessage(t, s, one.ID, older, event.RoleTool, "a page the agent fetched")

	got, err := s.ListTraces(ctx, one.ID)
	if err != nil {
		t.Fatalf("list traces: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d traces, want the session's two: %+v", len(got), got)
	}
	// Newest first, so the trace somebody is most likely looking for is the
	// one at the top of the list.
	if got[0].TraceID != newer || got[1].TraceID != older {
		t.Fatalf("order = %s, %s; want the newer trace first", got[0].TraceID, got[1].TraceID)
	}
	first := got[1]
	if first.Events != 4 || first.ToolCalls != 2 {
		t.Errorf("counts = %d events / %d tool calls, want 4 / 2", first.Events, first.ToolCalls)
	}
	if first.LastType != event.RunFinished {
		t.Errorf("last type = %q, want the last event of the trace", first.LastType)
	}
	if first.SessionID != one.ID {
		t.Errorf("session = %q, want %q", first.SessionID, one.ID)
	}
	if !first.StartedAt.Equal(t0) || !first.EndedAt.Equal(t0.Add(3*time.Second)) {
		t.Errorf("span = %s … %s, want %s … %s", first.StartedAt, first.EndedAt, t0, t0.Add(3*time.Second))
	}
	if first.Preview != "what is the deploy status?" {
		t.Errorf("preview = %q, want the first user message on one line", first.Preview)
	}
	// The other session's trace is not in this list, and a trace nobody typed
	// into has no preview to show.
	if got[0].Preview != "" {
		t.Errorf("preview = %q, want none for a trace with no user message", got[0].Preview)
	}
}

func TestListTracesClipsALongPreview(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	sess := mustSession(t, s, "long")
	trace := event.NewID()
	emitAt(t, s, sess.ID, trace, event.RunStarted, time.Now().UTC())
	mustMessage(t, s, sess.ID, trace, event.RoleUser, strings.Repeat("é", 400))

	got, err := s.ListTraces(ctx, sess.ID)
	if err != nil {
		t.Fatalf("list traces: %v", err)
	}
	if n := len([]rune(got[0].Preview)); n != tracePreviewRunes {
		t.Fatalf("preview is %d runes, want it clipped to %d", n, tracePreviewRunes)
	}
}

func TestListTracesIsEmptyForASessionWithNoEvents(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	sess := mustSession(t, s, "quiet")

	got, err := s.ListTraces(ctx, sess.ID)
	if err != nil {
		t.Fatalf("list traces: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("got %d traces, want none", len(got))
	}
	// And so is a session id that never existed: there is nothing to say
	// about it here, the API is what decides it is a not_found.
	got, err = s.ListTraces(ctx, event.NewID())
	if err != nil || len(got) != 0 {
		t.Fatalf("unknown session: %d traces, err %v", len(got), err)
	}
	if got, err := s.ListTraces(ctx, ""); err != nil || got != nil {
		t.Fatalf("empty session id: %v, %v", got, err)
	}
}

// The browser asks through this interface, never through *SQLite.
func TestSQLiteIsATraceLister(t *testing.T) {
	var _ TraceLister = (*SQLite)(nil)
}

// emitNow writes one event of a trace as the daemon does, with a fresh id:
// the order of the ids is what a status is read from.
func emitNow(t *testing.T, s *SQLite, sessionID, traceID event.ID, typ event.Type, attrs map[string]any) {
	t.Helper()
	s.Emit(context.Background(), event.New(typ, traceID, sessionID, "", attrs))
}

// mustSubmit stores one user message of a trace, in the mailbox or straight
// in the transcript, with the event its arrival leaves in the trace.
func mustSubmit(t *testing.T, s *SQLite, sessionID, traceID event.ID, pending bool) {
	t.Helper()
	emitNow(t, s, sessionID, traceID, event.ChannelReceived, nil)
	if _, err := s.AppendMessage(context.Background(), event.Message{
		ID: event.NewID(), SessionID: sessionID, TraceID: traceID, Role: event.RoleUser, Text: "hello",
	}, pending); err != nil {
		t.Fatalf("append message: %v", err)
	}
}

// traceStatuses lists the session's traces and keys their statuses by trace.
func traceStatuses(t *testing.T, s *SQLite, sessionID event.ID) map[event.ID]TraceStatus {
	t.Helper()
	got, err := s.ListTraces(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("list traces: %v", err)
	}
	out := map[event.ID]TraceStatus{}
	for _, tr := range got {
		out[tr.TraceID] = tr.Status
	}
	return out
}

func TestListTracesReportsEachStatus(t *testing.T) {
	s := newStore(t)
	sess := mustSession(t, s, "statuses")
	stop := func(reason string) map[string]any { return map[string]any{"stop": reason} }

	want := map[event.ID]TraceStatus{}
	trace := func(status TraceStatus) event.ID {
		id := event.NewID()
		want[id] = status
		return id
	}

	// Stored without a turn, as room chatter is.
	mustSubmit(t, s, sess.ID, trace(TraceSkipped), false)

	finished := trace(TraceFinished)
	emitNow(t, s, sess.ID, finished, event.RunStarted, nil)
	emitNow(t, s, sess.ID, finished, event.RunFinished, stop("final"))

	// A run that ran out of steps still ended with an answer.
	limited := trace(TraceFinished)
	emitNow(t, s, sess.ID, limited, event.RunStarted, nil)
	emitNow(t, s, sess.ID, limited, event.RunFinished, stop("step_limit"))

	// run.finished follows every run, a failed one too: its stop tells them
	// apart.
	failed := trace(TraceError)
	emitNow(t, s, sess.ID, failed, event.RunStarted, nil)
	emitNow(t, s, sess.ID, failed, event.ModelError, nil)
	emitNow(t, s, sess.ID, failed, event.RunFinished, stop("error"))

	aborted := trace(TraceAborted)
	emitNow(t, s, sess.ID, aborted, event.RunStarted, nil)
	emitNow(t, s, sess.ID, aborted, event.RunAborted, nil)
	emitNow(t, s, sess.ID, aborted, event.RunFinished, stop("aborted"))

	// A turn that panicked, or the turn of a disabled identity, leaves
	// run.aborted and no run.finished.
	dropped := trace(TraceAborted)
	emitNow(t, s, sess.ID, dropped, event.RunAborted, map[string]any{"reason": "identity_disabled"})

	running := trace(TraceRunning)
	emitNow(t, s, sess.ID, running, event.RunStarted, nil)
	emitNow(t, s, sess.ID, running, event.ModelRequest, nil)

	// Still in the mailbox.
	mustSubmit(t, s, sess.ID, trace(TraceNew), true)

	got := traceStatuses(t, s, sess.ID)
	if len(got) != len(want) {
		t.Fatalf("got %d traces, want %d: %v", len(got), len(want), got)
	}
	for id, status := range want {
		if got[id] != status {
			t.Errorf("trace %s is %q, want %q", id, got[id], status)
		}
	}
}

func TestListTracesStatusIgnoresEventsAfterTheRun(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	sess := mustSession(t, s, "after")
	trace := event.NewID()

	emitNow(t, s, sess.ID, trace, event.RunStarted, nil)
	emitNow(t, s, sess.ID, trace, event.Reply, nil)
	emitNow(t, s, sess.ID, trace, event.RunFinished, map[string]any{"stop": "final"})
	// What the daemon writes to a trace once its run is over. An attribute of
	// theirs named like the run's own is not the run's.
	for _, typ := range []event.Type{
		event.ContextCompacted, event.ChannelSent, event.DeliveryDegraded, event.TaskFinished,
		event.ApprovalResolved, event.MemoryEmbedded,
	} {
		emitNow(t, s, sess.ID, trace, typ, map[string]any{"stop": "error"})
	}

	got, err := s.ListTraces(ctx, sess.ID)
	if err != nil {
		t.Fatalf("list traces: %v", err)
	}
	if got[0].Status != TraceFinished {
		t.Errorf("status = %q, want the run's own ending", got[0].Status)
	}
	// last_type keeps its meaning: the last event, whatever it is.
	if got[0].LastType != event.MemoryEmbedded {
		t.Errorf("last type = %q, want the last event of the trace", got[0].LastType)
	}
}

func TestListTracesSkipsAMessageAnsweredInALaterTracesTurn(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	sess := mustSession(t, s, "burst")
	first, second := event.NewID(), event.NewID()
	check := func(when string, want map[event.ID]TraceStatus) {
		t.Helper()
		got := traceStatuses(t, s, sess.ID)
		for id, status := range want {
			if got[id] != status {
				t.Errorf("%s: trace %s is %q, want %q", when, id, got[id], status)
			}
		}
	}

	// Two messages sent in a burst wait for one turn.
	mustSubmit(t, s, sess.ID, first, true)
	mustSubmit(t, s, sess.ID, second, true)
	check("in the mailbox", map[event.ID]TraceStatus{first: TraceNew, second: TraceNew})

	// The turn takes both and runs in the trace of the last one. Until its
	// run starts, that trace is still waiting; the first one never gets a run.
	if _, err := s.TakePending(ctx, sess.ID, false); err != nil {
		t.Fatalf("take pending: %v", err)
	}
	token, _, err := s.BeginTurn(ctx, sess.ID)
	if err != nil {
		t.Fatalf("begin turn: %v", err)
	}
	check("turn taken", map[event.ID]TraceStatus{first: TraceSkipped, second: TraceNew})

	emitNow(t, s, sess.ID, second, event.RunStarted, nil)
	// A message stored without a turn while the run is on is not waiting for
	// this turn or any other.
	chatter := event.NewID()
	mustSubmit(t, s, sess.ID, chatter, false)
	check("run started", map[event.ID]TraceStatus{first: TraceSkipped, second: TraceRunning, chatter: TraceSkipped})

	emitNow(t, s, sess.ID, second, event.RunFinished, map[string]any{"stop": "final"})
	check("run finished", map[event.ID]TraceStatus{first: TraceSkipped, second: TraceFinished, chatter: TraceSkipped})
	if err := s.EndTurn(ctx, sess.ID, token); err != nil {
		t.Fatalf("end turn: %v", err)
	}
	check("turn ended", map[event.ID]TraceStatus{first: TraceSkipped, second: TraceFinished, chatter: TraceSkipped})
}

func TestListTracesFollowsATurnReplayedAfterAShutdown(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	sess := mustSession(t, s, "replay")
	trace := event.NewID()
	check := func(when string, want TraceStatus) {
		t.Helper()
		if got := traceStatuses(t, s, sess.ID)[trace]; got != want {
			t.Errorf("%s: trace is %q, want %q", when, got, want)
		}
	}
	takeTurn := func() string {
		t.Helper()
		if _, err := s.TakePending(ctx, sess.ID, false); err != nil {
			t.Fatalf("take pending: %v", err)
		}
		token, _, err := s.BeginTurn(ctx, sess.ID)
		if err != nil {
			t.Fatalf("begin turn: %v", err)
		}
		return token
	}

	mustSubmit(t, s, sess.ID, trace, true)
	token := takeTurn()
	emitNow(t, s, sess.ID, trace, event.RunStarted, nil)

	// The shutdown cuts the run short and puts its input back in the mailbox.
	emitNow(t, s, sess.ID, trace, event.RunAborted, nil)
	emitNow(t, s, sess.ID, trace, event.RunFinished, map[string]any{"stop": "aborted"})
	if err := s.EndTurn(ctx, sess.ID, token); err != nil {
		t.Fatalf("end turn: %v", err)
	}
	msgs, err := s.ListMessages(ctx, sess.ID, "", 0)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("list messages: %v, %d messages", err, len(msgs))
	}
	if err := s.Repend(ctx, []event.ID{msgs[0].ID}); err != nil {
		t.Fatalf("repend: %v", err)
	}
	// A run has started in this trace, so only the run's events speak for it,
	// the message back in the mailbox does not.
	check("shut down", TraceAborted)

	// The restart replays the message in the same trace.
	token = takeTurn()
	check("replay taken", TraceAborted)
	emitNow(t, s, sess.ID, trace, event.RunStarted, nil)
	check("replay running", TraceRunning)
	emitNow(t, s, sess.ID, trace, event.RunFinished, map[string]any{"stop": "final"})
	if err := s.EndTurn(ctx, sess.ID, token); err != nil {
		t.Fatalf("end turn: %v", err)
	}
	check("replayed", TraceFinished)
}

// The reply of a task run is delivered to a chat in the trace of that run, so
// the chat shows how the run ended. The run is not one of the chat's: a turn
// the chat is preparing still waits for its own.
func TestListTracesReadsTheRunOfATaskInItsChat(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	chat, task := mustSession(t, s, "chat"), mustSession(t, s, "task")

	waiting := event.NewID()
	mustSubmit(t, s, chat.ID, waiting, true)
	if _, err := s.TakePending(ctx, chat.ID, false); err != nil {
		t.Fatalf("take pending: %v", err)
	}
	if _, _, err := s.BeginTurn(ctx, chat.ID); err != nil {
		t.Fatalf("begin turn: %v", err)
	}

	done, failed := event.NewID(), event.NewID()
	for trace, stop := range map[event.ID]string{done: "final", failed: "error"} {
		emitNow(t, s, task.ID, trace, event.RunStarted, nil)
		emitNow(t, s, task.ID, trace, event.RunFinished, map[string]any{"stop": stop})
		emitNow(t, s, chat.ID, trace, event.Reply, nil)
	}

	got := traceStatuses(t, s, chat.ID)
	want := map[event.ID]TraceStatus{waiting: TraceNew, done: TraceFinished, failed: TraceError}
	for id, status := range want {
		if got[id] != status {
			t.Errorf("trace %s is %q in the chat, want %q", id, got[id], status)
		}
	}
	inTask := traceStatuses(t, s, task.ID)
	if len(inTask) != 2 || inTask[done] != TraceFinished || inTask[failed] != TraceError {
		t.Errorf("in the task's session: %v", inTask)
	}
}
