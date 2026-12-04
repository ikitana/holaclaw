package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"holaclaw/internal/api"
	"holaclaw/internal/app"
	"holaclaw/internal/approval"
	"holaclaw/internal/auth"
	"holaclaw/internal/browser"
	"holaclaw/internal/browser/client"
	"holaclaw/internal/browser/live"
	"holaclaw/internal/browser/proto"
	"holaclaw/internal/channel"
	"holaclaw/internal/config"
	"holaclaw/internal/event"
	"holaclaw/internal/provider"
	"holaclaw/internal/store"
	"holaclaw/internal/tool"
)

// The browser wiring the daemon adds: a risky step is a step approval, a
// blocker is a takeover request, and a chat channel gets it as one fixed
// sentence plus a screenshot. Nothing here needs a real Chromium — the
// sidecar is a fake socket, which is the only thing this file is about.

// --- harness -------------------------------------------------------------------

// browserDaemon is a Daemon with only the parts this file uses: a store, the
// approval service and whatever browser wiring the test asks for.
func browserDaemon(t *testing.T) *Daemon {
	t.Helper()
	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	a := &app.App{Store: st, Events: st}
	return &Daemon{
		App:       a,
		Auth:      auth.New(st),
		Approvals: approval.New(st.DB(), st, approval.WithTimeout(time.Minute)),
		log:       slog.New(slog.DiscardHandler),
	}
}

// fakeSidecar serves h on a unix socket and returns a client for it.
func fakeSidecar(t *testing.T, h http.Handler) *client.Client {
	t.Helper()
	path := shortSocket(t)
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := httptest.NewUnstartedServer(h)
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	return client.New(path, client.Options{})
}

// fakeChannel records what was sent to a conversation.
type fakeChannel struct {
	mu      sync.Mutex
	sent    []event.Message
	targets []event.Origin
}

func (*fakeChannel) Name() string           { return "fake" }
func (*fakeChannel) Type() string           { return "fake" }
func (*fakeChannel) Limits() channel.Limits { return channel.Limits{} }
func (*fakeChannel) Run(ctx context.Context, _ channel.Inbound, _ func(channel.State, string)) error {
	<-ctx.Done()
	return nil
}

func (f *fakeChannel) Send(_ context.Context, out channel.Outbound) (channel.Receipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, out.Message)
	f.targets = append(f.targets, out.Target)
	return channel.Receipt{PlatformMsgIDs: []string{"1"}}, nil
}

func (f *fakeChannel) messages() []event.Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]event.Message(nil), f.sent...)
}

// seedConversation creates an owner and a session on the fake channel.
func seedConversation(t *testing.T, d *Daemon, role store.Role) store.Session {
	t.Helper()
	ctx := context.Background()
	i := store.Identity{ID: event.NewID(), Name: "owner", Role: role, CreatedAt: time.Now().UTC()}
	if err := d.App.Store.CreateIdentity(ctx, i); err != nil {
		t.Fatalf("CreateIdentity: %v", err)
	}
	origin := event.Origin{Channel: "fake", ChannelType: "fake", Conversation: "c1", ConversationKind: event.ConversationDM}
	sess, _, err := d.App.Store.EnsureSession(ctx, store.Session{
		ID: event.NewID(), Key: "main/fake/c1", Agent: "main", Kind: store.SessionChat,
		UserID: i.ID, Origin: origin,
	})
	if err != nil {
		t.Fatalf("EnsureSession: %v", err)
	}
	return sess
}

// --- approvals -------------------------------------------------------------------

// stepTool stands in for browser.do: its run asks for each of steps in turn
// through humans, as the executor does, and records the answers.
type stepTool struct {
	h     humans
	steps []browser.RiskKind
	got   chan []bool
}

func (stepTool) Spec() provider.ToolSpec {
	return provider.ToolSpec{Name: "browser.do", Parameters: []byte(`{"type":"object"}`)}
}
func (stepTool) Risk() tool.Risk { return tool.RiskExternal }
func (s stepTool) Run(ctx context.Context, c tool.Call) (tool.Result, error) {
	var oks []bool
	for _, k := range s.steps {
		ok, err := s.h.Approve(ctx, browser.Task{Agent: c.Agent, Steps: c.Steps}, k, "browser: a step classified "+string(k))
		if err != nil {
			return tool.Result{}, err
		}
		oks = append(oks, ok)
	}
	s.got <- oks
	return tool.Result{Text: "done"}, nil
}

// stepGate is the daemon's gate over one tool, everything allowed: only the
// steps ask.
func stepGate(t *testing.T, d *Daemon, st tool.Tool) tool.Executor {
	t.Helper()
	reg := tool.NewRegistry()
	if err := reg.Register(st); err != nil {
		t.Fatal(err)
	}
	all := tool.Classes{Read: tool.Allow, Write: tool.Allow, External: tool.Allow, Exec: tool.Allow}
	ex, err := reg.Select([]string{"browser.do"})
	if err != nil {
		t.Fatal(err)
	}
	return tool.NewGate(ex, tool.GateConfig{
		Policy:   tool.Policy{Default: all, Guest: all, Task: all},
		Grants:   d.Approvals,
		Approver: d.Approvals,
	})
}

// stepCall is a browser.do call of u1's.
func stepCall() tool.Call {
	return tool.Call{
		CallID: "call-1", Name: "browser.do", Args: []byte(`{}`), Agent: "main",
		TraceID: "tr1", SessionID: "se1", UserID: "u1", Role: tool.RoleUser,
		Requesters: []event.ID{"u1"}, RunKind: tool.RunInteractive,
	}
}

// pendingApproval waits for an approval other than skip to be pending.
func pendingApproval(d *Daemon, skip event.ID) (tool.Approval, bool) {
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		list, _ := d.Approvals.List(context.Background(), approval.Filter{})
		if len(list) == 1 && list[0].ID != skip {
			return list[0], true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return tool.Approval{}, false
}

// TestBrowserStepApproval: a risky step files a step approval linked to its
// call, which takes once or deny and never becomes a grant; the next step
// asks again.
func TestBrowserStepApproval(t *testing.T) {
	d := browserDaemon(t)
	ctx := context.Background()
	st := stepTool{h: humans{d}, steps: []browser.RiskKind{browser.RiskPurchase, browser.RiskSend}, got: make(chan []bool, 1)}
	g := stepGate(t, d, st)
	done := make(chan error, 1)
	go func() {
		_, err := g.Execute(ctx, stepCall())
		done <- err
	}()

	a, ok := pendingApproval(d, "")
	if !ok {
		t.Fatal("no step approval was filed")
	}
	if a.Kind != tool.ApprovalStep || a.Tool != "browser.do" || a.CallID != "call-1" || a.StepKind != "purchase" ||
		a.TraceID != "tr1" || a.Args != "" || !slices.Equal(a.Requesters, []event.ID{"u1"}) ||
		!slices.Equal(a.Answers, []string{"once", "deny"}) || !strings.Contains(a.Summary, "purchase") {
		t.Fatalf("step approval = %+v", a)
	}
	for _, scope := range []tool.GrantScope{tool.GrantSession, tool.GrantAlways} {
		if _, err := d.Approvals.Resolve(ctx, a.ID, true, scope, "u1"); !errors.Is(err, approval.ErrAnswerNotOffered) {
			t.Fatalf("Resolve %s on a step = %v, want ErrAnswerNotOffered", scope, err)
		}
	}
	if _, err := d.Approvals.Resolve(ctx, a.ID, true, tool.GrantOnce, "u1"); err != nil {
		t.Fatalf("Resolve once: %v", err)
	}

	// The next step asks again: nothing above was a grant.
	next, ok := pendingApproval(d, a.ID)
	if !ok || next.StepKind != "send" {
		t.Fatalf("second step approval = %+v", next)
	}
	if _, err := d.Approvals.Resolve(ctx, next.ID, false, "", "u1"); err != nil {
		t.Fatalf("Resolve deny: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := <-st.got; !slices.Equal(got, []bool{true, false}) {
		t.Fatalf("step answers = %v, want [true false]", got)
	}
	if gs, _ := d.Approvals.ListGrants(ctx, "main"); len(gs) != 0 {
		t.Fatalf("a step left grants: %+v", gs)
	}
}

// TestBrowserStepNobodyToAsk: a task run's or a guest's step is denied at
// once and nothing is filed.
func TestBrowserStepNobodyToAsk(t *testing.T) {
	for name, edit := range map[string]func(*tool.Call){
		"task":           func(c *tool.Call) { c.RunKind, c.TaskID = tool.RunTask, "t1" },
		"guest":          func(c *tool.Call) { c.Role, c.Requesters = tool.RoleGuest, nil },
		"guest and user": func(c *tool.Call) { c.Role = tool.RoleGuest }, // a coalesced turn keeps the user
	} {
		t.Run(name, func(t *testing.T) {
			d := browserDaemon(t)
			st := stepTool{h: humans{d}, steps: []browser.RiskKind{browser.RiskDelete}, got: make(chan []bool, 1)}
			c := stepCall()
			edit(&c)
			if _, err := stepGate(t, d, st).Execute(context.Background(), c); err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if got := <-st.got; !slices.Equal(got, []bool{false}) {
				t.Fatalf("step answers = %v, want [false]", got)
			}
			if n, _ := d.Approvals.Count(context.Background(), approval.Filter{Status: approval.All}); n != 0 {
				t.Fatalf("%d approvals filed, want none", n)
			}
		})
	}
}

// earlyReturn asks for a step on a context of its own and returns while it
// is still pending.
type earlyReturn struct {
	d     *Daemon
	asked chan error
}

func (earlyReturn) Spec() provider.ToolSpec {
	return provider.ToolSpec{Name: "browser.do", Parameters: []byte(`{"type":"object"}`)}
}
func (earlyReturn) Risk() tool.Risk { return tool.RiskExternal }
func (e earlyReturn) Run(_ context.Context, c tool.Call) (tool.Result, error) {
	go func() {
		_, err := c.Steps.Ask(context.Background(), tool.Step{Kind: "send", Summary: "send"})
		e.asked <- err
	}()
	if _, ok := pendingApproval(e.d, ""); !ok {
		return tool.Result{}, errors.New("no step approval was filed")
	}
	return tool.Result{Text: "done"}, nil
}

// TestBrowserStepEndsWithItsCall: a step still pending when its call ends is
// closed, whatever context the tool asked with.
func TestBrowserStepEndsWithItsCall(t *testing.T) {
	d := browserDaemon(t)
	ctx := context.Background()
	asked := make(chan error, 1)
	if _, err := stepGate(t, d, earlyReturn{d: d, asked: asked}).Execute(ctx, stepCall()); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	select {
	case err := <-asked:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Ask = %v, want context.Canceled", err)
		}
	case <-time.After(wait):
		t.Fatal("the step outlived its call")
	}
	list, err := d.Approvals.List(ctx, approval.Filter{Status: approval.All})
	if err != nil || len(list) != 1 || list[0].Status != tool.ApprovalDenied || list[0].ResolvedBy != "system:cancelled" {
		t.Fatalf("approvals = %+v, %v", list, err)
	}
}

func TestHumansApproveWithoutSteps(t *testing.T) {
	d := browserDaemon(t)
	ok, err := humans{d}.Approve(context.Background(), browser.Task{Agent: "main"}, browser.RiskSend, "browser: a step classified send")
	if ok || err != nil {
		t.Fatalf("Approve with no Steps = %v, %v; want a deny", ok, err)
	}
}

// TestHumansTakeoverWithoutBrowser pins the answer when there is no live
// view: nobody can take over, so the run does not wait for one.
func TestHumansTakeoverWithoutBrowser(t *testing.T) {
	d := browserDaemon(t)
	ok, err := humans{d}.Takeover(context.Background(), browser.Task{Agent: "main"}, browser.BlockLogin)
	if ok || err != nil {
		t.Fatalf("Takeover with no browser = %v, %v", ok, err)
	}
}

// --- the chat-channel notice -----------------------------------------------------

func TestTakeoverText(t *testing.T) {
	for _, tc := range []struct {
		why  string
		want string
	}{
		{string(browser.BlockLogin), "log in"},
		{string(browser.BlockCaptcha), "captcha"},
		{string(browser.Block2FA), "two-factor"},
		{"something new", "on its own"},
	} {
		got := takeoverText("main", tc.why)
		if !strings.Contains(got, "main") || !strings.Contains(got, tc.want) {
			t.Fatalf("takeoverText(%q) = %q", tc.why, got)
		}
	}
}

// recordScreenshots puts a sink in front of the daemon's that keeps every
// browser.screenshot event.
func recordScreenshots(d *Daemon) *[]event.Event {
	var got []event.Event
	next := d.App.Events
	d.App.Events = event.SinkFunc(func(ctx context.Context, e event.Event) {
		if e.Type == event.BrowserScreenshot {
			got = append(got, e)
		}
		next.Emit(ctx, e)
	})
	return &got
}

func TestTakeoverNotice(t *testing.T) {
	newCS := func(t *testing.T, d *Daemon, ch *fakeChannel) *channels {
		t.Helper()
		return &channels{d: d, byName: map[string]channel.Channel{"fake": ch}}
	}
	notice := func(sess store.Session, why string) event.Event {
		return event.New(event.BrowserTakeoverRequest, "tr1", sess.ID, "",
			map[string]any{"agent": "main", "why": why, "requesters": []event.ID{sess.UserID}})
	}

	t.Run("with a screenshot", func(t *testing.T) {
		d := browserDaemon(t)
		mux := http.NewServeMux()
		mux.HandleFunc("POST /sessions/{agent}/screenshot", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write([]byte("\xff\xd8\xff not really a jpeg"))
		})
		d.browser = &browserWiring{client: fakeSidecar(t, mux)}
		sess := seedConversation(t, d, store.RoleOwner)
		ch := &fakeChannel{}
		shots := recordScreenshots(d)
		newCS(t, d, ch).takeoverNotice(context.Background(), notice(sess, string(browser.BlockLogin)))

		msgs := ch.messages()
		if len(msgs) != 1 {
			t.Fatalf("%d messages sent", len(msgs))
		}
		if !strings.Contains(msgs[0].Text, "log in") {
			t.Fatalf("text = %q", msgs[0].Text)
		}
		if len(msgs[0].Attachments) != 1 || msgs[0].Attachments[0].MIME != "image/jpeg" {
			t.Fatalf("attachments = %+v", msgs[0].Attachments)
		}
		// The screenshot is logged on the run's trace, without the image and
		// as one the agent did not get.
		if len(*shots) != 1 {
			t.Fatalf("%d browser.screenshot events, want 1", len(*shots))
		}
		e := (*shots)[0]
		if e.TraceID != "tr1" || e.SessionID != sess.ID {
			t.Errorf("event on trace %q, session %q", e.TraceID, e.SessionID)
		}
		var a browser.ScreenshotAttrs
		if err := json.Unmarshal(e.Attrs, &a); err != nil {
			t.Fatalf("attrs: %v", err)
		}
		if a.Why != browser.ShotTakeover || a.Attached || a.Size != len("\xff\xd8\xff not really a jpeg") {
			t.Errorf("attrs %+v", a)
		}
		if strings.Contains(string(e.Attrs), "not really a jpeg") {
			t.Errorf("the event carries the image: %s", e.Attrs)
		}
	})

	t.Run("screenshot unavailable", func(t *testing.T) {
		d := browserDaemon(t)
		mux := http.NewServeMux()
		mux.HandleFunc("POST /sessions/{agent}/screenshot", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"code":"internal","message":"no"}`))
		})
		d.browser = &browserWiring{client: fakeSidecar(t, mux)}
		sess := seedConversation(t, d, store.RoleOwner)
		ch := &fakeChannel{}
		shots := recordScreenshots(d)
		newCS(t, d, ch).takeoverNotice(context.Background(), notice(sess, string(browser.BlockCaptcha)))
		if len(*shots) != 0 {
			t.Errorf("a screenshot that was not taken was logged: %+v", *shots)
		}

		msgs := ch.messages()
		if len(msgs) != 1 || len(msgs[0].Attachments) != 0 {
			t.Fatalf("messages = %+v", msgs)
		}
	})

	// The requester takes over whatever their role; a run with none is
	// told nothing.
	t.Run("a plain user's run", func(t *testing.T) {
		d := browserDaemon(t)
		sess := seedConversation(t, d, store.RoleUser)
		ch := &fakeChannel{}
		newCS(t, d, ch).takeoverNotice(context.Background(), notice(sess, string(browser.BlockLogin)))
		if msgs := ch.messages(); len(msgs) != 1 || strings.Contains(msgs[0].Text, "to take over)") {
			t.Fatalf("messages = %+v, want one notice that names nobody in a DM", msgs)
		}
	})

	t.Run("no requesters", func(t *testing.T) {
		d := browserDaemon(t)
		sess := seedConversation(t, d, store.RoleOwner)
		ch := &fakeChannel{}
		e := event.New(event.BrowserTakeoverRequest, "tr1", sess.ID, "", map[string]any{"agent": "main", "why": "login"})
		newCS(t, d, ch).takeoverNotice(context.Background(), e)
		if msgs := ch.messages(); len(msgs) != 0 {
			t.Fatalf("a run nobody may take over was announced: %+v", msgs)
		}
	})

	t.Run("no such session", func(t *testing.T) {
		d := browserDaemon(t)
		ch := &fakeChannel{}
		e := event.New(event.BrowserTakeoverRequest, "tr1", event.NewID(), "",
			map[string]any{"agent": "main", "why": "login", "requesters": []event.ID{"u1"}})
		newCS(t, d, ch).takeoverNotice(context.Background(), e)
		if msgs := ch.messages(); len(msgs) != 0 {
			t.Fatalf("messages = %+v", msgs)
		}
	})

	t.Run("malformed attrs", func(t *testing.T) {
		d := browserDaemon(t)
		sess := seedConversation(t, d, store.RoleOwner)
		ch := &fakeChannel{}
		e := event.New(event.BrowserTakeoverRequest, "tr1", sess.ID, "", map[string]any{"why": "login"})
		newCS(t, d, ch).takeoverNotice(context.Background(), e)
		if msgs := ch.messages(); len(msgs) != 0 {
			t.Fatalf("messages = %+v", msgs)
		}
	})
}

// TestTakeoverNoticeNeverCarriesPageText is the rule of docs/browser.md as a test: the
// notice is built from the agent name and a closed-set label, so whatever the
// event carries beyond them cannot reach a person's screen.
func TestTakeoverNoticeNeverCarriesPageText(t *testing.T) {
	d := browserDaemon(t)
	d.browser = &browserWiring{client: fakeSidecar(t, http.NotFoundHandler())}
	sess := seedConversation(t, d, store.RoleOwner)
	ch := &fakeChannel{}
	cs := &channels{d: d, byName: map[string]channel.Channel{"fake": ch}}
	const marker = "SECRET-PAGE-TEXT"
	attrs, err := json.Marshal(map[string]any{"agent": "main", "why": marker, "title": marker, "requesters": []event.ID{sess.UserID}})
	if err != nil {
		t.Fatal(err)
	}
	e := event.New(event.BrowserTakeoverRequest, "tr1", sess.ID, "", nil)
	e.Attrs = attrs
	cs.takeoverNotice(context.Background(), e)

	msgs := ch.messages()
	if len(msgs) != 1 {
		t.Fatalf("%d messages", len(msgs))
	}
	if strings.Contains(msgs[0].Text, marker) {
		t.Fatalf("the notice quoted the event: %q", msgs[0].Text)
	}
}

// --- setup -----------------------------------------------------------------------

// TestSetupBrowser covers the two shapes of start: no [browser] table at all,
// and a table whose sidecar is not up yet — which is a warning, never a
// failure to start.
func TestSetupBrowser(t *testing.T) {
	t.Run("no browser table", func(t *testing.T) {
		d := browserDaemon(t)
		d.App.Config = &config.Config{}
		d.Backend = &api.Backend{}
		d.setupBrowser(context.Background())
		if d.browser != nil || d.Backend.Browser != nil {
			t.Fatal("a browser was wired with no [browser] table")
		}
	})
	t.Run("sidecar answers", func(t *testing.T) {
		d := browserDaemon(t)
		path := shortSocket(t)
		ln, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(proto.Health{Version: "dev", Binary: "/usr/bin/chromium", Browser: "145.0.0.1"})
		}))
		srv.Listener = ln
		srv.Start()
		defer srv.Close()

		d.App.Config = &config.Config{Browser: config.Browser{Enabled: true, Socket: path}}
		d.Backend = &api.Backend{}
		d.setupBrowser(context.Background())
		if d.browser == nil || d.browser.live == nil || d.Backend.Browser == nil {
			t.Fatal("the live view was not wired")
		}
	})
	t.Run("sidecar down", func(t *testing.T) {
		d := browserDaemon(t)
		d.App.Config = &config.Config{Browser: config.Browser{Enabled: true, Socket: shortSocket(t)}}
		d.Backend = &api.Backend{}
		d.setupBrowser(context.Background()) // a warning in the log, nothing more
		if d.browser == nil {
			t.Fatal("an unreachable sidecar stopped the wiring")
		}
	})
}

// A takeover for anything but a credential blocker is answered at once when
// nobody watches the live view: waiting on an empty viewer is a silent stall.
func TestHumansTakeoverErrorWithNoWatcherFailsFast(t *testing.T) {
	d := browserDaemon(t)
	start := time.Now()
	ok, err := humans{d}.Takeover(context.Background(), browser.Task{Agent: "main", Requesters: []event.ID{"u1"}}, browser.BlockError)
	if err != nil || ok {
		t.Fatalf("ok=%v err=%v, want false, nil", ok, err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("took %s; must not wait for a takeover", time.Since(start))
	}
}

// Driving needs a paired device. With none among the requesters, a login fails
// at once with ErrNoDriver, no request is made, and the chat gets why with a
// screenshot: a plain user is sent to an administrator, an admin to pair a
// device. One requester on a paired device and the request goes out.
func TestHumansTakeoverNeedsAPairedDevice(t *testing.T) {
	setup := func(t *testing.T, role store.Role) (*Daemon, store.Session, *fakeChannel, *int) {
		t.Helper()
		d := browserDaemon(t)
		mux := http.NewServeMux()
		mux.HandleFunc("POST /sessions/{agent}/screenshot", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write([]byte("\xff\xd8\xff"))
		})
		c := fakeSidecar(t, mux)
		reqs := 0
		var mu sync.Mutex
		d.App.Events = event.SinkFunc(func(_ context.Context, e event.Event) {
			if e.Type == event.BrowserTakeoverRequest {
				mu.Lock()
				reqs++
				mu.Unlock()
			}
		})
		d.browser = &browserWiring{client: c, live: live.New(live.Options{
			Sidecar: live.FromClient(c), Events: d.App.Events, TakeoverTimeout: 50 * time.Millisecond,
		})}
		sess := seedConversation(t, d, role)
		ch := &fakeChannel{}
		d.channels = &channels{d: d, byName: map[string]channel.Channel{"fake": ch}}
		return d, sess, ch, &reqs
	}
	task := func(sess store.Session) browser.Task {
		return browser.Task{Agent: "main", TraceID: "tr1", SessionID: sess.ID, Requesters: []event.ID{sess.UserID}}
	}
	notice := func(t *testing.T, ch *fakeChannel) event.Message {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for len(ch.messages()) == 0 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		msgs := ch.messages()
		if len(msgs) != 1 {
			t.Fatalf("%d messages, want 1", len(msgs))
		}
		if len(msgs[0].Attachments) != 1 {
			t.Errorf("the notice has no screenshot")
		}
		return msgs[0]
	}

	for _, tc := range []struct {
		role store.Role
		want string
	}{
		{store.RoleUser, "Ask your administrator"},
		{store.RoleAdmin, "Pair a device"},
	} {
		t.Run(string(tc.role)+" without a device", func(t *testing.T) {
			d, sess, ch, reqs := setup(t, tc.role)
			ok, err := humans{d}.Takeover(context.Background(), task(sess), browser.BlockLogin)
			if ok || !errors.Is(err, browser.ErrNoDriver) || *reqs != 0 {
				t.Fatalf("ok=%v err=%v requests=%d, want false, ErrNoDriver, 0", ok, err, *reqs)
			}
			if m := notice(t, ch); !strings.Contains(m.Text, "can't be controlled from this chat") || !strings.Contains(m.Text, tc.want) {
				t.Fatalf("text = %q", m.Text)
			}
		})
	}

	t.Run("with a paired device", func(t *testing.T) {
		d, sess, _, reqs := setup(t, store.RoleUser)
		ctx := context.Background()
		code, _, err := d.Auth.CreateInvite(ctx, auth.InviteSpec{
			Channel: event.ChannelHolaclaw, UserID: sess.UserID, CreatorRole: store.RoleOwner,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := d.Auth.Pair(ctx, code, "Phone", "ios", "192.0.2.1"); err != nil {
			t.Fatal(err)
		}
		ok, err := humans{d}.Takeover(ctx, task(sess), browser.BlockLogin)
		if ok || err != nil || *reqs != 1 {
			t.Fatalf("ok=%v err=%v requests=%d, want a request nobody took", ok, err, *reqs)
		}
	})
}

// A run nobody may take over, a guest's, fails at once even on a login: no
// request is made, so nothing waits for nobody.
func TestHumansTakeoverWithoutRequestersFailsFast(t *testing.T) {
	d := browserDaemon(t)
	reqs := 0
	d.App.Events = event.SinkFunc(func(_ context.Context, e event.Event) {
		if e.Type == event.BrowserTakeoverRequest {
			reqs++
		}
	})
	start := time.Now()
	ok, err := humans{d}.Takeover(context.Background(), browser.Task{Agent: "main"}, browser.BlockLogin)
	if err != nil || ok || reqs != 0 {
		t.Fatalf("ok=%v err=%v requests=%d, want false, nil, 0", ok, err, reqs)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("took %s; must not wait for a takeover", time.Since(start))
	}
}
