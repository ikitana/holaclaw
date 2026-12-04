package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"time"

	"holaclaw/internal/auth"
	"holaclaw/internal/browser"
	"holaclaw/internal/browser/client"
	"holaclaw/internal/browser/live"
	"holaclaw/internal/event"
	"holaclaw/internal/store"
	"holaclaw/internal/tool"
)

// The daemon's half of the browser split (docs/browser.md): the executor and
// the sidecar client are assembled by internal/app, and the daemon adds the
// two things only it has — the approval framework and the live view. Nothing
// here ever sees page text: a takeover notice is built from the agent name and
// a closed-set blocker, and the screenshot travels as a blob, never as text.

// browserHealthTimeout bounds the one probe at start. A sidecar that is not
// up yet is a warning: the daemon serves everything else fine without it, and
// systemd will start the unit.
const browserHealthTimeout = 2 * time.Second

// browserWiring is what setupBrowser built, or nil when config.toml has no
// [browser] table.
type browserWiring struct {
	client *client.Client
	live   *live.Service
}

// setupBrowser wires the live view into the Control API and the approval
// framework into the executor, then says in the log what the sidecar found.
func (d *Daemon) setupBrowser(ctx context.Context) {
	c := d.App.BrowserClient()
	if c == nil {
		return
	}
	svc := live.New(live.Options{
		Sidecar: live.FromClient(c), Events: d.App.Events, Logger: d.log,
	})
	d.browser = &browserWiring{client: c, live: svc}
	d.Backend.Browser = svc
	d.App.SetBrowserHumans(humans{d})
	d.probeBrowser(ctx)
}

// probeBrowser asks the sidecar once what it found. A missing sidecar is
// never a start failure: the browser is one tool among many.
func (d *Daemon) probeBrowser(ctx context.Context) {
	hctx, cancel := context.WithTimeout(ctx, browserHealthTimeout)
	defer cancel()
	socket := d.App.Config.Browser.Socket
	h, err := d.browser.client.Health(hctx)
	switch {
	case err != nil:
		d.log.Warn("browser sidecar is not reachable", "socket", socket,
			"err", err, "fix", "systemctl start holaclaw-browser")
	case h.Problem != "":
		d.log.Warn("browser sidecar cannot run a browser", "socket", socket, "problem", h.Problem)
	default:
		d.log.Info("browser sidecar", "socket", socket, "version", h.Version,
			"binary", h.Binary, "browser", h.Browser, "headless", h.Headless)
	}
}

// humans is browser.Humans on the daemon's own machinery: a risky step is an
// ordinary tool approval, so every channel and client already shows it, and a
// blocker that needs a person is a takeover request on the live view.
type humans struct{ d *Daemon }

// Approve asks the run's requesters to allow one step. The summary is the
// executor's own fixed wording; kind is already part of it.
func (h humans) Approve(ctx context.Context, t browser.Task, _ browser.RiskKind, summary string) (bool, error) {
	a, err := h.d.Approvals.Request(ctx, tool.Approval{
		Tool:       "browser.do",
		Summary:    summary,
		Agent:      t.Agent,
		TraceID:    t.TraceID,
		SessionID:  t.SessionID,
		Requesters: t.Requesters,
	})
	if err != nil {
		return false, err
	}
	// Denied, expired and timed out are one answer: no.
	return a.Status == tool.ApprovalApproved, nil
}

// Takeover asks a person to get past a blocker in the live view. false means
// nobody took over and handed back in time, which fails the run
// (docs/browser.md).
func (h humans) Takeover(ctx context.Context, t browser.Task, why browser.Blocker) (bool, error) {
	// Only the requesters may take over: a run with none, a guest's, fails
	// at once instead of waiting for nobody.
	if h.d.browser == nil || len(t.Requesters) == 0 {
		return false, nil
	}
	// A person can only help through the live view. For a login, captcha
	// or 2FA the request is worth announcing and waiting for; for anything
	// else, waiting on an empty viewer is a silent stall — fail at once.
	switch why {
	case browser.BlockLogin, browser.BlockCaptcha, browser.Block2FA:
	default:
		if h.d.browser.live.Watchers(t.Agent) == 0 {
			return false, nil
		}
	}
	// Driving needs an app: with no requester on a paired device, nobody is
	// asked, and the chat hears why.
	if !h.d.anyDevice(ctx, t.Requesters) {
		if h.d.channels != nil {
			go h.d.channels.noDriverNotice(context.WithoutCancel(ctx), t, why)
		}
		return false, browser.ErrNoDriver
	}
	return h.d.browser.live.RequestTakeover(ctx, t.Agent, why, t.TraceID, t.SessionID, t.Requesters)
}

// anyDevice reports whether one of ids has a paired device to drive the live
// view from: a holaclaw binding with a platform and an active token. A failed
// lookup counts as one, so the run waits as it would have.
func (d *Daemon) anyDevice(ctx context.Context, ids []event.ID) bool {
	for _, id := range ids {
		devices, err := d.Auth.Devices(ctx, auth.Principal{UserID: id})
		if err != nil {
			return true
		}
		for _, dev := range devices {
			if dev.Platform != "" && dev.Tokens > 0 {
				return true
			}
		}
	}
	return false
}

// --- chat channels ---------------------------------------------------------------

// takeoverNotice shows a takeover request in the conversation the run came
// from, for the run's requesters to take over; in a room it names them.
// Driving needs the GUI — this is the nudge to open it.
func (cs *channels) takeoverNotice(ctx context.Context, e event.Event) {
	var attrs struct {
		Agent      string     `json:"agent"`
		Why        string     `json:"why"`
		Requesters []event.ID `json:"requesters"`
	}
	if json.Unmarshal(e.Attrs, &attrs) != nil || attrs.Agent == "" || len(attrs.Requesters) == 0 {
		return
	}
	cs.browserNotice(ctx, e.SessionID, e.TraceID, attrs.Agent, func(sess store.Session) string {
		return takeoverText(attrs.Agent, attrs.Why) + cs.forRequesters(ctx, sess, attrs.Requesters, "take over")
	})
}

// noDriverNotice tells the conversation the run came from that it stopped:
// nobody there can drive the browser. A plain user is sent to an
// administrator; owners and admins, to pair a device.
func (cs *channels) noDriverNotice(ctx context.Context, t browser.Task, why browser.Blocker) {
	admins := true
	for _, id := range t.Requesters {
		if i, err := cs.d.App.Store.GetIdentity(ctx, id); err != nil || (i.Role != store.RoleOwner && i.Role != store.RoleAdmin) {
			admins = false
		}
	}
	cs.browserNotice(ctx, t.SessionID, t.TraceID, t.Agent, func(store.Session) string {
		return noDriverText(t.Agent, string(why), admins)
	})
}

// browserNotice sends text with a screenshot of the agent's browser to the
// conversation a run came from, on a platform we have an adapter for.
func (cs *channels) browserNotice(ctx context.Context, sessionID, traceID event.ID, agentName string, text func(store.Session) string) {
	sess, err := cs.d.App.Store.GetSession(ctx, sessionID)
	if err != nil {
		return
	}
	if _, ok := cs.byName[sess.Origin.Channel]; !ok {
		return
	}
	msg := event.Message{
		Schema: event.SchemaVersion, ID: event.NewID(), SessionID: sess.ID, TraceID: traceID,
		Role: event.RoleAssistant, Text: text(sess), CreatedAt: time.Now().UTC(),
	}
	start := time.Now()
	if att, err := cs.d.browserShot(ctx, agentName); err == nil {
		msg.Attachments = []event.Attachment{att}
		// It goes to a person, not to the agent, and the event never carries it.
		cs.d.App.Events.Emit(ctx, event.New(event.BrowserScreenshot, traceID, sessionID, "",
			browser.ScreenshotAttrs{Why: browser.ShotTakeover, Size: int(att.Size), TookMS: time.Since(start).Milliseconds()}))
	}
	if err := cs.send(ctx, sess.Origin, "", traceID, msg); err != nil {
		cs.d.log.Warn("browser notice not delivered", "channel", sess.Origin.Channel, "err", err)
	}
}

// takeoverText is a fixed sentence over a closed set. Nothing the page said
// is in it — that is the whole point of naming the blocker by its label.
func takeoverText(agentName, why string) string {
	return fmt.Sprintf("The %s browser is waiting for a person: %s. Open the live view and take over, "+
		"then hand it back to let the run continue. Driving needs the GUI.", agentName, blockerPhrase(why))
}

// noDriverText is takeoverText for a run nobody here can take over.
func noDriverText(agentName, why string, admins bool) string {
	next := "Ask your administrator for help."
	if admins {
		next = "Pair a device with the app to take over next time."
	}
	return fmt.Sprintf("The %s browser stopped: %s, and it can't be controlled from this chat. %s",
		agentName, blockerPhrase(why), next)
}

func blockerPhrase(why string) string {
	switch browser.Blocker(why) {
	case browser.BlockLogin:
		return "a site is asking it to log in"
	case browser.BlockCaptcha:
		return "a captcha is in the way"
	case browser.Block2FA:
		return "a two-factor code is needed"
	default:
		return "it cannot get past the page on its own"
	}
}

// browserShot stores one screenshot of the agent's browser as a blob and
// returns it as an attachment. Every failure is the caller's cue to send the
// notice without a picture.
func (d *Daemon) browserShot(ctx context.Context, agentName string) (event.Attachment, error) {
	if d.browser == nil {
		return event.Attachment{}, errNoBrowserWiring
	}
	shot, err := d.browser.client.Screenshot(ctx, agentName)
	if err != nil {
		return event.Attachment{}, err
	}
	const mime = "image/jpeg"
	b, err := d.App.Store.PutBlob(ctx, bytes.NewReader(shot), mime)
	if err != nil {
		return event.Attachment{}, err
	}
	return event.Attachment{
		ID:     event.NewID(),
		BlobID: b.ID,
		SHA256: b.ID, // blob ids are content addresses: hex sha256
		MIME:   mime,
		Name:   agentName + "-browser.jpg",
		Size:   b.Size,
		Kind:   event.KindFromMIME(mime),
	}, nil
}

// errNoBrowserWiring is the internal "there is no browser here" of this file.
var errNoBrowserWiring = fmt.Errorf("daemon: no browser is configured")

// WaitReleased pauses the run while a person holds the takeover lock: the
// executor makes no observation until the browser is handed back.
func (h humans) WaitReleased(ctx context.Context, t browser.Task) error {
	if h.d.browser == nil {
		return nil
	}
	return h.d.browser.live.WaitReleased(ctx, t.Agent)
}
