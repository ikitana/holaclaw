package session

import (
	"context"
	"errors"
	"testing"

	"holaclaw/internal/event"
	"holaclaw/internal/store"
)

// reply routes a message from alias 22 that answers target on its platform,
// and returns it as stored.
func (rr *reactionRig) reply(target string, mod func(*event.Envelope)) event.Message {
	rr.t.Helper()
	env := envelope(event.ConversationDM, "22", "does this fix it?")
	env.Origin.PlatformMsgID = "c9:" + string(event.NewID())
	env.ReplyToMsgID = target
	if mod != nil {
		mod(&env)
	}
	acc, err := rr.r.Route(context.Background(), env)
	if err != nil || acc.SessionID != rr.sess.ID {
		rr.t.Fatalf("route: %+v, %v", acc, err)
	}
	m, err := rr.st.GetMessage(context.Background(), acc.MessageID)
	if err != nil {
		rr.t.Fatalf("stored message: %v", err)
	}
	return m
}

// A reply on a channel to a message the bot sent names that message, so the
// prompt quotes it: with two bot messages in a row, it is what tells the
// model which one the person means.
func TestReplyOnAChannelNamesTheBotMessage(t *testing.T) {
	t.Parallel()
	rr := newReactionRig(t, event.ConversationDM)
	if m := rr.reply("c9:100", nil); m.ReplyTo != rr.botMsg.ID || m.Text != "does this fix it?" {
		t.Fatalf("message = %+v, want a reply to %s", m, rr.botMsg.ID)
	}
	// A message that replies to nothing names nothing.
	if m := rr.reply("", nil); m.ReplyTo != "" {
		t.Fatalf("reply_to = %s without a target", m.ReplyTo)
	}
	// A reply_to the envelope already carries (the API) is kept.
	own := event.NewID()
	if m := rr.reply("c9:100", func(e *event.Envelope) { e.Message.ReplyTo = own }); m.ReplyTo != own {
		t.Fatalf("reply_to = %s, want the envelope's own %s", m.ReplyTo, own)
	}
}

// failingSent is a store whose lookups fail.
type failingSent struct{ store.SentStore }

func (failingSent) GetSent(context.Context, string, string) (store.Sent, error) {
	return store.Sent{}, errors.New("disk on fire")
}

// A target core cannot name is left out, and the message is routed all the
// same: one core never sent, an approval prompt, a message of another
// conversation or session, a lookup that fails, a router with no records.
func TestReplyTargetThatNamesNothing(t *testing.T) {
	t.Parallel()
	rr := newReactionRig(t, event.ConversationDM)
	ctx := context.Background()
	other, _, err := rr.st.EnsureSession(ctx, store.Session{
		Key: "main/other", Agent: "main", Kind: store.SessionChat, UserID: rr.identity.ID, Origin: rr.sess.Origin,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := rr.st.PutSent(ctx, []store.Sent{
		{Channel: "tg-main", Conversation: "c8", PlatformMsgID: "c8:5", SessionID: rr.sess.ID, MessageID: rr.botMsg.ID},
		{Channel: "tg-main", Conversation: "c9", PlatformMsgID: "c9:300", SessionID: other.ID, MessageID: rr.botMsg.ID},
	}); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{
		"never sent":            "c9:999",
		"a suffix of a sent id": "100",
		"an approval prompt":    "c9:200",
		"another conversation":  "c8:5",
		"another session":       "c9:300",
	} {
		if m := rr.reply(target, nil); m.ReplyTo != "" {
			t.Errorf("%s: reply_to = %s", name, m.ReplyTo)
		}
	}

	rr.r.Sent = failingSent{rr.st}
	if m := rr.reply("c9:100", nil); m.ReplyTo != "" {
		t.Errorf("a failed lookup: reply_to = %s", m.ReplyTo)
	}
	rr.r.Sent = nil
	if m := rr.reply("c9:100", nil); m.ReplyTo != "" {
		t.Errorf("no records: reply_to = %s", m.ReplyTo)
	}
}
