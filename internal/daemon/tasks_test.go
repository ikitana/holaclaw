package daemon

import (
	"strings"
	"testing"
	"time"

	"holaclaw/internal/agent"
	"holaclaw/internal/api/gen"
	"holaclaw/internal/event"
	"holaclaw/internal/testmodel"
	"holaclaw/internal/tool"
)

// A task that reports to a chat has its reply said there as the run wrote
// it: no model retells it. The run is told that nobody is there.
func TestTaskReplyIsDeliveredAsItIs(t *testing.T) {
	e := start(t, opts{}, testmodel.Step{Text: "3 unread: two reviews, one mention"})
	chat := e.session("t-task")
	evs := e.watch(chat.Id)

	// The task comes from the chat's agent, so the test calls what its tool calls.
	call := tool.Call{
		Agent: chat.Agent, SessionID: event.ID(chat.Id), UserID: event.ID(e.ownerID()),
		Role: "owner", RunKind: tool.RunInteractive,
	}
	taskID, _, err := e.daemon.App.Tasks.CreateFromTool(e.ctx, call, "digest", "Summarise my unread notifications.", "", time.Time{})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}

	// An admin's stream carries the task session too: the run answers first,
	// then the chat says the same.
	reply := evs.await(event.Reply)
	for reply.SessionId == nil || *reply.SessionId != chat.Id {
		reply = evs.await(event.Reply)
	}

	msgs := e.history(chat.Id)
	if got := roles(msgs); len(got) != 1 || got[0] != "assistant" {
		t.Fatalf("history roles = %v", got)
	}
	if got := text(msgs[0]); got != "3 unread: two reviews, one mention" {
		t.Errorf("chat message = %q, want the run's reply as it is", got)
	}
	if tk := msgs[0].Task; tk == nil || tk.Id != taskID || tk.Name == nil || *tk.Name != "digest" {
		t.Errorf("chat message task = %+v, want the task %s named digest", tk, taskID)
	}
	if reply.MessageId == nil || *reply.MessageId != msgs[0].Id {
		t.Errorf("reply event points at %v, want the chat's message %s", reply.MessageId, msgs[0].Id)
	}
	// The task's session shows the run's reply, not the prompt that started
	// it, and both sessions' messages are in the run's trace.
	run := e.history(taskID)
	if got := roles(run); len(got) != 1 || got[0] != "assistant" {
		t.Fatalf("task session roles = %v, want the run's reply alone", got)
	}
	if msgs[0].TraceId != run[0].TraceId {
		t.Errorf("chat message trace = %s, want the run's %s", msgs[0].TraceId, run[0].TraceId)
	}
	tr, err := e.client.GetTrace(e.ctx, run[0].TraceId)
	if err != nil {
		t.Fatalf("get trace: %v", err)
	}
	prompt := false
	for _, m := range tr.Messages {
		prompt = prompt || (m.Role == gen.MessageRoleUser && text(m) == "Summarise my unread notifications.")
	}
	if !prompt {
		t.Errorf("the run's trace does not have its prompt: %+v", tr.Messages)
	}

	reqs := e.model.Requests()
	if len(reqs) != 1 {
		t.Fatalf("%d model calls, want the run alone", len(reqs))
	}
	if !strings.Contains(reqs[0].Text(), agent.TaskRunNote) {
		t.Errorf("the run's prompt does not say it is a task run:\n%s", reqs[0].Text())
	}
}

// Two tasks report to a chat one after the other, and the person replies to
// the second. The chat's model gets the assistant's messages as one, since
// many models refuse two in a row, each result under the name of its task.
// Both are of one task, so that alone does not say which result "this" is.
// The reply on the channel does: the message opens with a quote of the one
// replied to.
func TestReplyToTheLastOfTwoTaskResults(t *testing.T) {
	e := startTG(t, tgOpts{},
		testmodel.Step{Text: "Done, I will tell you."},
		testmodel.Step{Text: "Version 1.0.1 is available"},
		testmodel.Step{Text: "Version 1.0.2 is available"},
		testmodel.Step{Text: "Yes, 1.0.2 fixes it."},
	)
	evs := e.watch("")
	e.linkOwner(angel, 1234)

	e.fake.pushDM(angel, 1234, "tell me about new versions")
	chat := evs.await(event.Reply).SessionId
	if chat == nil {
		t.Fatal("the reply names no session")
	}
	until(t, "the chat's answer", func() bool { return e.fake.sent("Done, I will tell you.") })

	call := tool.Call{
		Agent: "main", SessionID: event.ID(*chat), UserID: event.ID(e.ownerID()),
		Role: "owner", RunKind: tool.RunInteractive,
	}
	for _, result := range []string{"Version 1.0.1 is available", "Version 1.0.2 is available"} {
		if _, _, err := e.daemon.App.Tasks.CreateFromTool(e.ctx, call, "versions", "Check for a new version.", "", time.Time{}); err != nil {
			t.Fatalf("create task: %v", err)
		}
		until(t, result, func() bool { return e.fake.sent(result) })
	}
	last := e.fake.lastMsgID() // the second result, as Telegram numbered it

	// The transcript keeps the three assistant messages apart.
	if got := strings.Join(roles(e.history(*chat)), " "); got != "user assistant assistant assistant" {
		t.Fatalf("history roles = %s", got)
	}

	e.fake.push(tgUpdate{Message: &tgMessage{
		From: &angel, Chat: tgChat{ID: 1234, Type: "private"}, Text: "does this fix the crash?",
		ReplyToMessage: &tgMessage{MessageID: last, Chat: tgChat{ID: 1234, Type: "private"}},
	}})
	until(t, "the answer", func() bool { return e.fake.sent("Yes, 1.0.2 fixes it.") })

	reqs := e.model.Requests()
	if len(reqs) != 4 {
		t.Fatalf("%d model calls, want the chat, the two runs and the chat again", len(reqs))
	}
	var got []string
	for _, m := range reqs[3].Messages {
		got = append(got, m.Role)
	}
	if strings.Join(got, " ") != "system user assistant user" {
		t.Fatalf("request roles = %v, want them to alternate", got)
	}
	said := reqs[3].Messages[2].Content
	if said != "Done, I will tell you.\n\n[task result: versions]\nVersion 1.0.1 is available\n\n[task result: versions]\nVersion 1.0.2 is available" {
		t.Errorf("assistant message = %q", said)
	}
	asked := reqs[3].Last().Content
	if !strings.HasPrefix(asked, "[In reply to task result versions, ") || !strings.Contains(asked, `: "Version 1.0.2 is available"]`) ||
		strings.Contains(asked, "1.0.1") || !strings.Contains(asked, "does this fix the crash?") {
		t.Errorf("the reply does not quote the second result alone:\n%s", asked)
	}
}
