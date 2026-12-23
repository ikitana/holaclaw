package agent

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"holaclaw/internal/event"
	"holaclaw/internal/provider"
	"holaclaw/internal/store"
	"holaclaw/internal/tool"
)

// An image a tool result showed is still there when the session is read back
// from the real store, and stage 1 of compaction drops it like an image
// someone sent: the stub stays.
func TestToolResultImageSurvivesReloadAndCompacts(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	sess, _, err := st.EnsureSession(ctx, store.Session{
		ID: event.NewID(), Key: "cli:image", Agent: "test", Kind: store.SessionChat,
		Origin: event.Origin{Channel: "cli", ChannelType: "cli", Conversation: "c", ConversationKind: event.ConversationDM},
	})
	if err != nil {
		t.Fatalf("ensure session: %v", err)
	}
	user := event.Message{
		Schema: event.SchemaVersion, ID: event.NewID(), SessionID: sess.ID, TraceID: event.NewID(),
		Role: event.RoleUser, Text: "what does the chart show?",
	}
	if _, err := st.AppendMessage(ctx, user, false); err != nil {
		t.Fatalf("append: %v", err)
	}

	exec := newExec(spec("files.read", objectSchema))
	exec.fn = func(tool.Call) (tool.Result, error) {
		return tool.Result{Text: "chart.png is an image", Images: []tool.Image{
			{Name: "chart.png", MIME: "image/png", Data: []byte("PNG bytes")},
		}}, nil
	}
	model := provider.Model{Name: "main", Provider: "fake", ID: "m1", Context: 8192, Tools: true, Vision: true}
	r := &Runner{
		Def:   Definition{Name: "test"},
		Model: model,
		Provider: &fakeProvider{name: "fake", steps: []step{
			callStep(call("c1", "files.read", `{"path":"chart.png"}`)), textStep("sales went up"),
		}},
		Tools:      exec,
		Builder:    NewBuilder(),
		Transcript: st,
		Events:     event.Discard,
		Blobs: func(ctx context.Context, data []byte, mime string) (string, error) {
			b, err := st.PutBlob(ctx, bytes.NewReader(data), mime)
			return b.ID, err
		},
	}
	if _, err := r.Turn(ctx, TurnInput{
		SessionID: sess.ID, TraceID: user.TraceID, History: []event.Message{user},
		Call: tool.Call{Agent: "test", Role: tool.RoleOwner, RunKind: tool.RunInteractive},
	}); err != nil {
		t.Fatalf("Turn: %v", err)
	}

	// Reload: only what the store holds.
	msgs, err := st.ListMessages(ctx, sess.ID, "", 0)
	if err != nil || len(msgs) != 4 {
		t.Fatalf("ListMessages: %d messages, %v", len(msgs), err)
	}
	if tm := msgs[2]; tm.Role != event.RoleTool || len(tm.Attachments) != 1 || tm.Attachments[0].Kind != event.KindImage {
		t.Fatalf("reloaded tool message = %+v", tm)
	}
	if len(msgs[3].Attachments) != 0 {
		t.Errorf("the reply carries the image: %+v", msgs[3].Attachments)
	}
	p, err := NewBuilder().Build(ctx, BuildInput{
		Def: Definition{Name: "test"}, Model: model, History: msgs,
		Images: func(ctx context.Context, a event.Attachment) ([]byte, error) {
			rc, _, err := st.OpenBlob(ctx, a.BlobID)
			if err != nil {
				return nil, err
			}
			defer func() { _ = rc.Close() }()
			return io.ReadAll(rc)
		},
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	var shown []byte
	for _, part := range p.Messages[2].Parts {
		if part.Image != nil {
			shown = part.Image.Data
		}
	}
	if string(shown) != "PNG bytes" {
		t.Fatalf("image after reload = %q", shown)
	}

	// Two newer user messages push the result out of the image window.
	older := append(append([]event.Message(nil), msgs...),
		cpAt(100, event.RoleUser, "thanks"), cpAt(101, event.RoleUser, "one more thing"))
	out := Mechanical(ctx, older, MechanicalOpts{})
	// The stub carries no id: attachment.open would not find it.
	if tm := out[2]; len(tm.Attachments) != 0 || !strings.Contains(tm.Text, "[attachment: chart.png (image, image/png") ||
		strings.Contains(tm.Text, "id=") {
		t.Errorf("compacted tool message = %q, attachments %+v", tm.Text, tm.Attachments)
	}
	if len(msgs[2].Attachments) != 1 {
		t.Error("stage 1 rewrote the stored row")
	}
}
