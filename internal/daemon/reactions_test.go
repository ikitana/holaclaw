package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"holaclaw/internal/approval"
	"holaclaw/internal/auth"
	"holaclaw/internal/channel"
	"holaclaw/internal/event"
	"holaclaw/internal/store"
	"holaclaw/internal/store/storetest"
	"holaclaw/internal/tool"
)

// reactChannel is a fakeChannel that takes reactions and numbers what it
// sends "c1:<n>", the way adapters qualify their ids.
type reactChannel struct {
	fakeChannel
	limits  []string
	reactMu sync.Mutex
	n       int
	reacted []event.Origin
	emoji   []string
	prompts int
	choices []string // of the last button prompt
}

func (c *reactChannel) Limits() channel.Limits { return channel.Limits{Reactions: c.limits} }

func (c *reactChannel) Send(ctx context.Context, out channel.Outbound) (channel.Receipt, error) {
	if _, err := c.fakeChannel.Send(ctx, out); err != nil {
		return channel.Receipt{}, err
	}
	c.reactMu.Lock()
	defer c.reactMu.Unlock()
	c.n++
	return channel.Receipt{PlatformMsgIDs: []string{fmt.Sprintf("c1:%d", c.n)}}, nil
}

func (c *reactChannel) React(_ context.Context, target event.Origin, emoji string) error {
	c.reactMu.Lock()
	defer c.reactMu.Unlock()
	c.reacted = append(c.reacted, target)
	c.emoji = append(c.emoji, emoji)
	return nil
}

// buttonChannel is a reactChannel with approval buttons.
type buttonChannel struct{ *reactChannel }

func (c buttonChannel) PromptApproval(_ context.Context, _ event.Origin, _ event.ID, _ string, choices []string) error {
	c.reactMu.Lock()
	defer c.reactMu.Unlock()
	c.prompts++
	c.choices = choices
	return nil
}

// reactRig is a daemon with one channel "fake", an owner linked as fake:1
// with a DM session on it, and a plain user linked as fake:2.
type reactRig struct {
	d    *Daemon
	cs   *channels
	ch   *reactChannel
	sess store.Session
	ev   *recSink
	user event.ID // nina, the plain user on fake:2
}

type recSink struct {
	mu  sync.Mutex
	evs []event.Event
}

func (r *recSink) Emit(_ context.Context, e event.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.evs = append(r.evs, e)
}

func (r *recSink) of(t event.Type) []event.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []event.Event
	for _, e := range r.evs {
		if e.Type == t {
			out = append(out, e)
		}
	}
	return out
}

func newReactRig(t *testing.T, ch channel.Channel, rc *reactChannel) *reactRig {
	t.Helper()
	d := browserDaemon(t)
	st := d.App.Store
	ev := &recSink{}
	d.App.Events = event.Multi(st, ev)
	d.Auth = auth.New(st)
	ctx := context.Background()
	sess := seedConversation(t, d, store.RoleOwner)
	storetest.Bind(t, st, "fake", []string{"fake:1"}, sess.UserID, "Owner")
	i := store.Identity{ID: event.NewID(), Name: "nina", Role: store.RoleUser, CreatedAt: time.Now().UTC()}
	if err := st.CreateIdentity(ctx, i); err != nil {
		t.Fatal(err)
	}
	storetest.Bind(t, st, "fake", []string{"fake:2"}, i.ID, "Nina")
	return &reactRig{d: d, cs: &channels{d: d, byName: map[string]channel.Channel{"fake": ch}}, ch: rc, sess: sess, ev: ev, user: i.ID}
}

// ask raises a tool approval of the owner in the session and shows its prompt.
func (rr *reactRig) ask(t *testing.T) tool.Approval {
	t.Helper()
	return rr.askFor(t, rr.sess.UserID)
}

// askFor is ask with the given requesters.
func (rr *reactRig) askFor(t *testing.T, requesters ...event.ID) tool.Approval {
	t.Helper()
	return rr.raise(t, tool.Approval{ID: event.NewID(), SessionID: rr.sess.ID, Agent: "main",
		TraceID: event.NewID(), Tool: "files.write", Summary: "write a.txt", Requesters: requesters})
}

// askStep raises a step approval of the owner's browser.do call.
func (rr *reactRig) askStep(t *testing.T) tool.Approval {
	t.Helper()
	return rr.raise(t, tool.Approval{ID: event.NewID(), Kind: tool.ApprovalStep, SessionID: rr.sess.ID, Agent: "main",
		TraceID: event.NewID(), Tool: "browser.do", CallID: "c1", StepKind: "purchase", Summary: "buy",
		Requesters: []event.ID{rr.sess.UserID}})
}

// raise files a and shows its prompt. The call it suspends gives up when
// the test ends.
func (rr *reactRig) raise(t *testing.T, a tool.Approval) tool.Approval {
	t.Helper()
	ctx := context.Background()
	waitCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = rr.d.Approvals.Request(waitCtx, a)
	}()
	t.Cleanup(func() { cancel(); <-done })
	until(t, "the approval to be pending", func() bool {
		_, err := rr.d.Approvals.Get(ctx, a.ID)
		return err == nil
	})
	attrs, _ := json.Marshal(map[string]any{"id": a.ID})
	rr.cs.prompt(ctx, event.Event{Type: event.ApprovalRequested, TraceID: a.TraceID, SessionID: rr.sess.ID, Attrs: attrs})
	return a
}

func (rr *reactRig) reaction(alias, target, emoji string, removed bool) {
	ctx := context.Background()
	sent, err := rr.d.App.Store.GetSent(ctx, "fake", target)
	if err != nil {
		panic(err)
	}
	env := event.Envelope{
		TraceID:  event.NewID(),
		Origin:   event.Origin{Channel: "fake", Conversation: "c1", ConversationKind: event.ConversationDM, PlatformMsgID: "c1:r" + emoji},
		Sender:   event.Sender{Aliases: []string{alias}},
		Reaction: &event.Reaction{TargetMsgID: target, Emoji: emoji, Removed: removed},
	}
	rr.cs.answerByReaction(ctx, env, sent)
}

func (rr *reactRig) status(t *testing.T, id event.ID) tool.Approval {
	t.Helper()
	a, err := rr.d.Approvals.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// On a channel with reactions and no buttons the prompt is text that says
// how to answer, and its ids are kept as the approval's prompt.
func TestApprovalPromptByReaction(t *testing.T) {
	rc := &reactChannel{}
	rr := newReactRig(t, rc, rc)
	a := rr.ask(t)
	sent := rc.messages()
	if len(sent) != 1 || !strings.HasSuffix(sent[0].Text, "\n\n"+reactToAnswer(tool.ApprovalTool.Answers())) || !strings.HasPrefix(sent[0].Text, "Allow: write a.txt?") {
		t.Fatalf("prompt = %+v", sent)
	}
	if rc.targets[0].PlatformMsgID != "" {
		t.Fatal("the prompt was sent as a reply")
	}
	row, err := rr.d.App.Store.GetSent(context.Background(), "fake", "c1:1")
	if err != nil || row.ApprovalID != a.ID || row.MessageID != "" || row.SessionID != rr.sess.ID {
		t.Fatalf("prompt row = %+v, %v", row, err)
	}
}

// Channels with buttons keep them: no text prompt.
func TestApprovalPromptKeepsButtons(t *testing.T) {
	rc := &reactChannel{}
	rr := newReactRig(t, buttonChannel{rc}, rc)
	rr.ask(t)
	if rc.prompts != 1 || len(rc.messages()) != 0 {
		t.Fatalf("buttons %d, texts %+v", rc.prompts, rc.messages())
	}
}

// Someone who did not ask, an unknown emoji, a removal and a stranger change nothing and
// get no answer. The owner's 👍🏽 approves once and is answered by name as a
// reply to the prompt; a later change finds it settled.
func TestApprovalByReactionRules(t *testing.T) {
	rc := &reactChannel{}
	rr := newReactRig(t, rc, rc)
	a := rr.ask(t)

	rr.reaction("fake:2", "c1:1", "👍", false) // a user who did not ask
	rr.reaction("fake:9", "c1:1", "👍", false) // a stranger
	rr.reaction("fake:1", "c1:1", "🦄", false) // answers nothing
	rr.reaction("fake:1", "c1:1", "", true)   // a removal
	if got := rr.status(t, a.ID); got.Status != tool.ApprovalPending {
		t.Fatalf("status = %s", got.Status)
	}
	if n := len(rc.messages()); n != 1 {
		t.Fatalf("%d messages sent, want only the prompt", n)
	}

	rr.reaction("fake:1", "c1:1", "👍🏽", false)
	got := rr.status(t, a.ID)
	if got.Status != tool.ApprovalApproved || got.Choice != tool.GrantOnce || got.ResolvedBy != rr.sess.UserID {
		t.Fatalf("approval = %+v", got)
	}
	msgs := rc.messages()
	if len(msgs) != 2 || msgs[1].Text != "Approved (once) by owner" || rc.targets[1].PlatformMsgID != "c1:1" {
		t.Fatalf("answer = %+v to %+v", msgs, rc.targets)
	}
	// The prompt and the answer are not transcript messages: no id, and the
	// answer's platform id points at nothing a reaction could quote.
	if msgs[0].ID != "" || msgs[1].ID != "" {
		t.Fatalf("ids = %q, %q", msgs[0].ID, msgs[1].ID)
	}
	if _, err := rr.d.App.Store.GetSent(context.Background(), "fake", "c1:2"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the answer's id was kept: %v", err)
	}

	rr.reaction("fake:1", "c1:1", "👎", false)
	rr.reaction("fake:1", "c1:1", "", true)
	if got := rr.status(t, a.ID); got.Status != tool.ApprovalApproved {
		t.Fatalf("a later reaction changed it: %s", got.Status)
	}
	if n := len(rc.messages()); n != 2 {
		t.Fatalf("%d messages, a later reaction was answered", n)
	}
}

// A plain user's approval is prompted in the chat and answered by that user;
// the owner's reaction to it changes nothing. The always grant is hers.
func TestApprovalAnsweredByItsRequester(t *testing.T) {
	rc := &reactChannel{}
	rr := newReactRig(t, rc, rc)
	a := rr.askFor(t, rr.user)
	if n := len(rc.messages()); n != 1 {
		t.Fatalf("%d messages, want the prompt", n)
	}
	rr.reaction("fake:1", "c1:1", "👍", false) // the owner did not ask
	if got := rr.status(t, a.ID); got.Status != tool.ApprovalPending {
		t.Fatalf("the owner answered someone else's approval: %s", got.Status)
	}
	rr.reaction("fake:2", "c1:1", "✅", false)
	if got := rr.status(t, a.ID); got.Status != tool.ApprovalApproved || got.ResolvedBy != rr.user {
		t.Fatalf("approval = %+v", got)
	}
	ctx := context.Background()
	if _, ok := rr.d.Approvals.MatchGrant(ctx, "main", "files.write", "", "", string(rr.user), ""); !ok {
		t.Fatal("the always grant is not the user's")
	}
	if _, ok := rr.d.Approvals.MatchGrant(ctx, "main", "files.write", "", "", string(rr.sess.UserID), ""); ok {
		t.Fatal("the user's always grant covers the owner")
	}
}

// A plain user's approval on a channel with buttons is prompted with them;
// a press by the owner or a stranger is refused, the user's resolves it.
func TestApprovalButtonAnsweredByItsRequester(t *testing.T) {
	rc := &reactChannel{}
	rr := newReactRig(t, buttonChannel{rc}, rc)
	a := rr.askFor(t, rr.user)
	if rc.prompts != 1 || len(rc.messages()) != 0 {
		t.Fatalf("buttons %d, texts %+v", rc.prompts, rc.messages())
	}
	ctx := context.Background()
	for _, from := range []string{"fake:1", "fake:9"} { // the owner, a stranger
		if rr.cs.resolveApproval(ctx, "fake", a.ID, "once", []string{from}) != channel.ApprovalRefused {
			t.Fatalf("a press from %s was accepted", from)
		}
	}
	if got := rr.status(t, a.ID); got.Status != tool.ApprovalPending {
		t.Fatalf("status = %s", got.Status)
	}
	if rr.cs.resolveApproval(ctx, "fake", a.ID, "once", []string{"fake:2"}) != channel.ApprovalAccepted {
		t.Fatal("the requester's press was refused")
	}
	if got := rr.status(t, a.ID); got.Status != tool.ApprovalApproved || got.ResolvedBy != rr.user {
		t.Fatalf("approval = %+v", got)
	}
}

// In a room, another member's reaction to someone's approval changes
// nothing and gets no answer; the requester's resolves it.
func TestApprovalInARoomIgnoresOtherMembers(t *testing.T) {
	rc := &reactChannel{}
	rr := newReactRig(t, rc, rc)
	ctx := context.Background()
	st := rr.d.App.Store
	room, _, err := st.EnsureRoom(ctx, "fake", "c1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE sessions SET user_id = ? WHERE id = ?`, string(room.ID), string(rr.sess.ID)); err != nil {
		t.Fatal(err)
	}
	bea := store.Identity{ID: event.NewID(), Name: "bea", Role: store.RoleUser, CreatedAt: time.Now().UTC()}
	if err := st.CreateIdentity(ctx, bea); err != nil {
		t.Fatal(err)
	}
	storetest.Bind(t, st, "fake", []string{"fake:3"}, bea.ID, "Bea")

	a := rr.askFor(t, rr.user)
	rr.reaction("fake:3", "c1:1", "👍", false) // another member
	if got := rr.status(t, a.ID); got.Status != tool.ApprovalPending {
		t.Fatalf("another member answered: %s", got.Status)
	}
	if n := len(rc.messages()); n != 1 {
		t.Fatalf("%d messages, want only the prompt", n)
	}
	rr.reaction("fake:2", "c1:1", "👍", false)
	if got := rr.status(t, a.ID); got.Status != tool.ApprovalApproved || got.ResolvedBy != rr.user {
		t.Fatalf("approval = %+v", got)
	}
	if msgs := rc.messages(); len(msgs) != 2 || msgs[1].Text != "Approved (once) by nina" {
		t.Fatalf("answer = %+v", msgs)
	}
}

// A merged turn's approval lists every sender: whichever answers first
// resolves it, and the other's later answer changes nothing.
func TestApprovalOfAMergedTurnAnsweredByAnySender(t *testing.T) {
	for _, tc := range []struct{ first, second, name string }{
		{"fake:1", "fake:2", "owner"},
		{"fake:2", "fake:1", "nina"},
	} {
		rc := &reactChannel{}
		rr := newReactRig(t, rc, rc)
		a := rr.askFor(t, rr.sess.UserID, rr.user)
		rr.reaction(tc.first, "c1:1", "👍", false)
		want := map[string]event.ID{"owner": rr.sess.UserID, "nina": rr.user}[tc.name]
		if got := rr.status(t, a.ID); got.Status != tool.ApprovalApproved || got.ResolvedBy != want {
			t.Fatalf("%s: approval = %+v", tc.name, got)
		}
		rr.reaction(tc.second, "c1:1", "👎", false)
		if got := rr.status(t, a.ID); got.Status != tool.ApprovalApproved {
			t.Fatalf("%s: the later answer changed it: %s", tc.name, got.Status)
		}
		if msgs := rc.messages(); len(msgs) != 2 || msgs[1].Text != "Approved (once) by "+tc.name {
			t.Fatalf("%s: answers = %+v", tc.name, msgs)
		}
	}
}

// An approval nobody may answer is denied at once and never prompted.
func TestApprovalWithoutRequestersIsNotPrompted(t *testing.T) {
	rc := &reactChannel{}
	rr := newReactRig(t, buttonChannel{rc}, rc)
	a := rr.askFor(t)
	if rc.prompts != 0 || len(rc.messages()) != 0 {
		t.Fatalf("prompted: buttons %d, texts %+v", rc.prompts, rc.messages())
	}
	if got := rr.status(t, a.ID); got.Status != tool.ApprovalDenied || got.ResolvedBy != approval.NoRequester {
		t.Fatalf("approval = %+v, want denied at once", got)
	}
}

// In a room everyone sees the prompt, so it names who may answer, cleaned
// like any label; in a DM it doesn't.
func TestApprovalPromptNamesTheRequestersInARoom(t *testing.T) {
	rc := &reactChannel{}
	rr := newReactRig(t, rc, rc)
	rr.askFor(t, rr.user)
	if got := rc.messages()[0].Text; strings.Contains(got, "to answer)") {
		t.Fatalf("a DM prompt names the requester: %q", got)
	}

	ctx := context.Background()
	st := rr.d.App.Store
	room, _, err := st.EnsureRoom(ctx, "fake", "c1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE sessions SET user_id = ? WHERE id = ?`, string(room.ID), string(rr.sess.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE identities SET name = ? WHERE id = ?`, "<b>Owner</b>", string(rr.sess.UserID)); err != nil {
		t.Fatal(err)
	}
	rr.askFor(t, rr.sess.UserID, rr.user)
	msgs := rc.messages()
	got := msgs[len(msgs)-1].Text
	if !strings.HasPrefix(got, "Allow: write a.txt? (for ") || !strings.Contains(got, "bOwner/b") ||
		!strings.Contains(got, "nina") || !strings.Contains(got, " or ") || !strings.Contains(got, " to answer)") {
		t.Fatalf("room prompt = %q, want both requesters named", got)
	}
}

// The answer names the identity as a cleaned label: no markup, one line.
func TestApprovalAnswerNameIsSanitised(t *testing.T) {
	rc := &reactChannel{}
	rr := newReactRig(t, rc, rc)
	if _, err := rr.d.App.Store.DB().Exec(`UPDATE identities SET name = ? WHERE id = ?`, "<b>Angel</b>\n# boss", string(rr.sess.UserID)); err != nil {
		t.Fatal(err)
	}
	rr.ask(t)
	rr.reaction("fake:1", "c1:1", "👍", false)
	if msgs := rc.messages(); len(msgs) != 2 || msgs[1].Text != "Approved (once) by bAngel/b boss" {
		t.Fatalf("answer = %+v", msgs)
	}
}

func TestApprovalByReactionDenyAndScopes(t *testing.T) {
	for emoji, want := range map[string]string{
		"👎":  "Denied by owner",
		"🔁":  "Approved (for this session) by owner",
		"✅":  "Approved (always) by owner",
		"👍️": "Approved (once) by owner", // with U+FE0F
	} {
		rc := &reactChannel{}
		rr := newReactRig(t, rc, rc)
		rr.ask(t)
		rr.reaction("fake:1", "c1:1", emoji, false)
		if msgs := rc.messages(); len(msgs) != 2 || msgs[1].Text != want {
			t.Errorf("%s: %+v", emoji, msgs)
		}
	}
}

// A step takes once or deny: its prompt offers only those, and a 🔁 or ✅
// settles nothing and gets no answer. 👍 approves it.
func TestStepApprovalByReaction(t *testing.T) {
	rc := &reactChannel{}
	rr := newReactRig(t, rc, rc)
	a := rr.askStep(t)
	if sent := rc.messages(); len(sent) != 1 ||
		!strings.HasSuffix(sent[0].Text, "\n\nReact to this message to answer: 👍 allow once · 👎 deny") {
		t.Fatalf("step prompt = %+v", sent)
	}
	for _, emoji := range []string{"🔁", "✅"} {
		rr.reaction("fake:1", "c1:1", emoji, false)
	}
	if got := rr.status(t, a.ID); got.Status != tool.ApprovalPending || len(rc.messages()) != 1 {
		t.Fatalf("after 🔁 and ✅: %+v, %+v", got, rc.messages())
	}
	rr.reaction("fake:1", "c1:1", "👍", false)
	if got := rr.status(t, a.ID); got.Status != tool.ApprovalApproved || got.Choice != tool.GrantOnce {
		t.Fatalf("after 👍: %+v", got)
	}
	if gs, _ := rr.d.Approvals.ListGrants(context.Background(), "main"); len(gs) != 0 {
		t.Fatalf("a step left grants: %+v", gs)
	}
}

// Buttons offer what the approval takes, and a forged always press on a step
// resolves nothing.
func TestStepApprovalButtons(t *testing.T) {
	rc := &reactChannel{}
	rr := newReactRig(t, buttonChannel{rc}, rc)
	rr.ask(t)
	if !slices.Equal(rc.choices, []string{"once", "session", "always", "deny"}) {
		t.Fatalf("tool approval buttons = %v", rc.choices)
	}
	a := rr.askStep(t)
	if !slices.Equal(rc.choices, []string{"once", "deny"}) {
		t.Fatalf("step buttons = %v", rc.choices)
	}
	for _, choice := range []string{"session", "always"} {
		if got := rr.cs.resolveApproval(context.Background(), "fake", a.ID, choice, []string{"fake:1"}); got != channel.ApprovalRefused {
			t.Fatalf("a %s press resolved a step", choice)
		}
	}
	if got := rr.cs.resolveApproval(context.Background(), "fake", a.ID, "once", []string{"fake:1"}); got != channel.ApprovalAccepted {
		t.Fatal("a once press did not resolve the step")
	}
	if gs, _ := rr.d.Approvals.ListGrants(context.Background(), "main"); len(gs) != 0 {
		t.Fatalf("a step left grants: %+v", gs)
	}
}

func TestReactionChoice(t *testing.T) {
	for in, want := range map[string]string{
		"👍": "once", "👍🏻": "once", "👍🏿": "once", "👍️": "once",
		"🔁": "session", "✅": "always", "👎🏼": "deny",
		"❤️": "", "": "", "👍👍": "", "ok": "",
	} {
		if got := reactionChoice(in); got != want {
			t.Errorf("reactionChoice(%q) = %q, want %q", in, got, want)
		}
	}
}

// The react backend: the target is the turn's inbound message, the emoji
// must be on the channel's list (emoji.Base compared, sent in the list's form), and
// the event names the stored message it lands under.
func TestReactBackend(t *testing.T) {
	rc := &reactChannel{limits: []string{"👍", "❤"}}
	rr := newReactRig(t, rc, rc)
	ctx := context.Background()
	st := rr.d.App.Store
	trace := event.NewID()
	call := tool.Call{TraceID: trace, SessionID: rr.sess.ID, Origin: rr.sess.Origin}

	if err := rr.cs.React(ctx, call, "👍"); err == nil || !strings.Contains(err.Error(), "no message to react to") {
		t.Fatalf("no inbound: err = %v", err)
	}

	st.Emit(ctx, event.New(event.ChannelReceived, trace, "", "", map[string]any{
		"channel": "fake", "conversation": "c1", "platform_msg_id": "c1:77",
	}))
	in := event.Message{Schema: event.SchemaVersion, ID: event.NewID(), SessionID: rr.sess.ID, TraceID: trace,
		Role: event.RoleUser, Text: "deployed?", CreatedAt: time.Now().UTC()}
	if _, err := st.AppendMessage(ctx, in, false); err != nil {
		t.Fatal(err)
	}

	if err := rr.cs.React(ctx, call, "🦄"); err == nil || !strings.Contains(err.Error(), "only these emoji: 👍 ❤") {
		t.Fatalf("outside the list: err = %v", err)
	}
	if len(rc.emoji) != 0 {
		t.Fatal("a refused emoji was sent")
	}
	if err := rr.cs.React(ctx, call, "❤️"); err != nil {
		t.Fatalf("react: %v", err)
	}
	if len(rc.emoji) != 1 || rc.emoji[0] != "❤" || rc.reacted[0].PlatformMsgID != "c1:77" || rc.reacted[0].Conversation != "c1" {
		t.Fatalf("reacted %q on %+v", rc.emoji, rc.reacted)
	}
	evs := rr.ev.of(event.ChannelReacted)
	if len(evs) != 1 || evs[0].SessionID != rr.sess.ID || evs[0].MessageID != in.ID {
		t.Fatalf("channel.reacted = %+v", evs)
	}
	var attrs map[string]any
	_ = json.Unmarshal(evs[0].Attrs, &attrs)
	if attrs["emoji"] != "❤" || attrs["platform_msg_id"] != "c1:77" {
		t.Fatalf("attrs = %v", attrs)
	}
	// A skin tone is matched to its base emoji on the list.
	if err := rr.cs.React(ctx, call, "👍🏽"); err != nil || rc.emoji[len(rc.emoji)-1] != "👍" {
		t.Fatalf("skin tone: err = %v, sent %q", err, rc.emoji)
	}

	// A channel without reactions refuses, and is never offered the tool.
	plain := &channels{d: rr.d, byName: map[string]channel.Channel{"fake": &fakeChannel{}}}
	if err := plain.React(ctx, call, "👍"); err == nil {
		t.Fatal("a channel without Reactor reacted")
	}
	if plain.canReact("fake") || !rr.cs.canReact("fake") || (*channels)(nil).canReact("fake") {
		t.Fatal("canReact")
	}
}

// Delivered replies keep their platform ids, pointing at the message;
// a send outside a session keeps none.
func TestSendKeepsPlatformIDs(t *testing.T) {
	rc := &reactChannel{}
	rr := newReactRig(t, rc, rc)
	ctx := context.Background()
	// The row is there by the time channel.sent goes out.
	atEvent := errors.New("no channel.sent")
	rr.d.App.Events = event.SinkFunc(func(ctx context.Context, e event.Event) {
		if e.Type == event.ChannelSent && atEvent != nil {
			_, atEvent = rr.d.App.Store.GetSent(ctx, "fake", "c1:1")
		}
	})
	msg := event.Message{ID: event.NewID(), SessionID: rr.sess.ID, Role: event.RoleAssistant, Text: "hi"}
	if err := rr.cs.send(ctx, rr.sess.Origin, "", "", msg); err != nil {
		t.Fatal(err)
	}
	if atEvent != nil {
		t.Fatalf("at channel.sent: %v", atEvent)
	}
	row, err := rr.d.App.Store.GetSent(ctx, "fake", "c1:1")
	if err != nil || row.MessageID != msg.ID || row.ApprovalID != "" || row.Conversation != "c1" {
		t.Fatalf("row = %+v, %v", row, err)
	}
	if err := rr.cs.send(ctx, rr.sess.Origin, "", "", event.Message{ID: event.NewID(), Text: "notice"}); err != nil {
		t.Fatal(err)
	}
	if _, err := rr.d.App.Store.GetSent(ctx, "fake", "c1:2"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a sessionless send was kept: %v", err)
	}
}
