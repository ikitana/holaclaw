package daemon

import (
	"strings"
	"testing"

	"holaclaw/internal/agent"
	"holaclaw/internal/api/gen"
	"holaclaw/internal/event"
	"holaclaw/internal/testmodel"
)

// A task that reports to a chat hands its reply to that chat as data: the
// chat's own turn tells the person about it. The run is told that nobody is
// there, and the chat turn that the message is a task's result.
func TestTaskResultIsRelayedByTheChatTurn(t *testing.T) {
	e := start(t, opts{},
		testmodel.Step{Text: "3 unread: two reviews, one mention"},
		testmodel.Step{Text: "Your notifications digest just ran: two reviews and a mention are waiting."},
	)
	chat := e.session("t-task")
	evs := e.watch(chat.Id)

	in := gen.TaskCreate{Name: ptrOf("digest"), Prompt: "Summarise my unread notifications."}
	in.Schedule.Kind = "now"
	in.Delivery = &struct {
		Kind      gen.TaskCreateDeliveryKind `json:"kind"`
		SessionId *string                    `json:"session_id,omitempty"`
	}{Kind: "session", SessionId: &chat.Id}
	task, err := e.daemon.Backend.Tasks.CreateTask(e.ctx, in, event.ID(e.ownerID()))
	if err != nil {
		t.Fatalf("create task: %v", err)
	}

	// An admin's stream carries the task session too: the run answers first,
	// then the chat.
	reply := evs.await(event.Reply)
	for reply.SessionId == nil || *reply.SessionId != chat.Id {
		reply = evs.await(event.Reply)
	}
	evs.await(event.RunFinished)

	msgs := e.history(chat.Id)
	if got := roles(msgs); len(got) != 2 || got[0] != "user" || got[1] != "assistant" {
		t.Fatalf("history roles = %v", got)
	}
	result := msgs[0]
	if result.Task == nil || result.Task.Id != task.Id || result.Task.Name == nil || *result.Task.Name != "digest" {
		t.Fatalf("result message task = %+v, want %s (digest)", result.Task, task.Id)
	}
	if got := text(result); got != "3 unread: two reviews, one mention" {
		t.Errorf("result text = %q", got)
	}
	if got := text(msgs[1]); !strings.HasPrefix(got, "Your notifications digest just ran") {
		t.Errorf("chat reply = %q", got)
	}
	if reply.MessageId == nil || *reply.MessageId != msgs[1].Id {
		t.Errorf("reply event points at %v, want the chat's answer %s", reply.MessageId, msgs[1].Id)
	}

	reqs := e.model.Requests()
	if len(reqs) != 2 {
		t.Fatalf("%d model calls, want the run and the chat turn", len(reqs))
	}
	run, relay := reqs[0].Text(), reqs[1].Text()
	if !strings.Contains(run, agent.TaskRunNote) || strings.Contains(run, agent.TaskResultNote) {
		t.Errorf("the run's prompt does not say it is a task run:\n%s", run)
	}
	if strings.Contains(relay, agent.TaskRunNote) || !strings.Contains(relay, agent.TaskResultNote) {
		t.Errorf("the chat turn's prompt does not say a task result came in:\n%s", relay)
	}
	if !strings.Contains(relay, "[task result: digest]\n3 unread: two reviews, one mention") {
		t.Errorf("the chat turn did not get the result as a task result:\n%s", relay)
	}
}
