package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"holaclaw/internal/browser"
	"holaclaw/internal/browser/proto"
	"holaclaw/internal/event"
)

// maxQueued bounds the runs that may wait: a slip of the keyboard should not
// spend a day's credits.
const maxQueued = 200

// closeTimeout bounds closing a run's browser.
const closeTimeout = 30 * time.Second

// job is a run that waits for its turn.
type job struct {
	Case Case `json:"case"` // without a name for a request typed in the page
	Step bool `json:"step"`
	// Asked is what the agent called when it wrote the request.
	Asked []Call `json:"asked,omitempty"`
}

// lab runs one job at a time, on a browser and a profile of its own, so that
// a cookie one run accepted does not help the next.
type lab struct {
	store   *store
	models  models
	side    browser.Sidecar
	version string
	// profiles is where the browser keeps its profiles, "" for none to delete.
	profiles string
	// picture is where a turn's screenshot goes besides its file.
	picture func(jpeg []byte)
	log     *slog.Logger

	// deadline and planTimeout are the limits of the run and of one model
	// call: production's, on the run's own clock.
	deadline, planTimeout time.Duration

	mu    sync.Mutex
	queue []job
	cur   *active
	n     int // runs started, for their names
	rev   int // bumped on every change, for the pages to poll
	wake  chan struct{}
}

func newLab(s *store, m models, side browser.Sidecar, version string, log *slog.Logger) *lab {
	return &lab{
		store: s, models: m, side: engine{side}, version: version, log: log,
		deadline: browser.DefaultDeadline, planTimeout: browser.DefaultPlanTimeout,
		picture: func([]byte) {}, wake: make(chan struct{}, 1),
	}
}

func (l *lab) changed() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rev++
}

// add queues jobs.
func (l *lab) add(jobs []job) error {
	for _, j := range jobs {
		c := j.Case
		if c.Name == "" {
			c.Name = "request" // only its request and address are checked
		}
		if err := c.check(); err != nil {
			return err
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.queue)+len(jobs) > maxQueued {
		return fmt.Errorf("at most %d runs can wait", maxQueued)
	}
	l.queue = append(l.queue, jobs...)
	l.rev++
	select {
	case l.wake <- struct{}{}:
	default:
	}
	return nil
}

// current is the run in flight, nil for none.
func (l *lab) current() *active {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.cur
}

// stop ends the run in flight, and with all the ones that wait too.
func (l *lab) stop(all bool) {
	l.mu.Lock()
	if all {
		l.queue = nil
	}
	cur := l.cur
	l.rev++
	l.mu.Unlock()
	if cur != nil {
		cur.cancel()
	}
}

// work runs the queue until ctx ends.
func (l *lab) work(ctx context.Context) {
	for {
		l.mu.Lock()
		var next *job
		if len(l.queue) > 0 {
			next, l.queue = &l.queue[0], l.queue[1:]
		}
		l.mu.Unlock()
		if next != nil && ctx.Err() == nil {
			l.do(ctx, *next)
			continue
		}
		select {
		case <-l.wake:
		case <-ctx.Done():
			return
		}
	}
}

// do is one run, start to end.
func (l *lab) do(parent context.Context, j job) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	c := newClock()
	started := time.Now()
	name := j.Case.Name
	if name == "" {
		name = "request"
	}

	l.mu.Lock()
	l.n++
	n := l.n
	l.mu.Unlock()
	a := &active{
		store: l.store, clock: c, notify: l.changed, side: l.side, cancel: cancel,
		planTimeout: l.planTimeout, picture: l.picture,
		// A browser is named like an agent, and its profile after it.
		agent: fmt.Sprintf("lab-%d", n),
		run: Run{
			ID:   fmt.Sprintf("%s-%d-%s", started.Format("20060102-150405"), n, strings.TrimRight(name[:min(len(name), 50)], "-")),
			Case: j.Case.Name, Request: j.Case.Request, URL: j.Case.URL, Want: j.Case.Want,
			Chat: j.Case.Chat, Asked: j.Asked,
			Version: l.version, Plan: modelLabel(l.models.planModel), Decide: l.models.decideName(),
			Started: started, Status: statusRunning,
		},
	}
	a.gate = newGate(c, j.Step, l.changed)
	if err := l.store.saveRun(a.run); err != nil {
		l.log.Error("browserlab: the run cannot be saved and is not made", "err", err)
		return
	}
	l.mu.Lock()
	l.cur = a
	l.rev++
	l.mu.Unlock()

	begun := c.Now()
	res, err := l.execute(ctx, a, j.Case)
	took := c.Now().Sub(begun)

	a.shots.Wait()
	end, endCancel := context.WithTimeout(context.WithoutCancel(parent), closeTimeout)
	defer endCancel()
	if s, serr := l.side.Screenshot(end, a.agent, proto.ScreenshotRequest{}); serr == nil {
		l.store.logErr(l.store.saveFile(a.run.ID, "final.jpg", s.JPEG))
	} else {
		l.log.Warn("browserlab: no picture of the end", "err", serr)
	}
	_ = l.side.Close(end, a.agent)
	if l.profiles != "" {
		l.store.logErr(os.RemoveAll(filepath.Join(l.profiles, a.agent)))
	}

	a.update(func(*Turn) {
		r := &a.run
		r.TookMS = took.Milliseconds()
		switch {
		case err == nil:
			r.Status, r.Outcome = statusFinished, string(res.Outcome)
			r.Answer, r.Notes, r.EndURL = res.Answer, res.Notes, res.URL
			r.Auto = j.Case.judge(r.Outcome, r.Answer)
		case ctx.Err() != nil:
			r.Status = statusStopped
		default:
			r.Status, r.Error = statusError, err.Error()
		}
	})
	l.mu.Lock()
	l.cur = nil
	l.rev++
	l.mu.Unlock()
}

// execute hands the request to the executor production runs.
func (l *lab) execute(ctx context.Context, a *active, c Case) (browser.Result, error) {
	ctx, cancel := withLimit(ctx, a.clock, l.deadline)
	defer cancel()
	plan := &model{a: a, inner: l.models.plan}
	o := browser.Options{
		Sidecar: &recorded{a}, Humans: nobody{},
		Chat: plan, ChatModel: l.models.planModel,
		Plan: plan, PlanModel: l.models.planModel,
		Events: event.SinkFunc(func(_ context.Context, e event.Event) {
			l.store.logErr(l.store.appendJSON(a.run.ID, "events.jsonl", e))
		}),
		Logger: l.log, Now: a.clock.Now,
		Deadline: 2 * distant, PlanTimeout: distant,
	}
	if l.models.decide != nil {
		o.Decider, o.DecideModel = &decider{a: a, inner: l.models.decide}, l.models.decideModel
	}
	ex, err := browser.NewExecutor(o)
	if err != nil {
		return browser.Result{}, err
	}
	allow := c.Allow
	if len(allow) == 0 {
		allow = l.models.allow
	}
	return ex.Run(ctx, browser.Task{
		Agent: a.agent, Intent: c.Request, URL: c.URL, Allow: allow, TraceID: event.NewID(),
	})
}

var errRunning = errors.New("the run has not ended yet")

// view is a run with everything a page shows of it.
type view struct {
	Run      Run                `json:"run"`
	Turns    []*Turn            `json:"turns"`
	Comments []Comment          `json:"comments"`
	Refs     map[string]Element `json:"refs"` // the elements the model was shown
	// Pictures is the turns there is a screenshot of, 0 for the end of the run.
	Pictures []int `json:"pictures"`
}

func (l *lab) view(id string) (view, error) {
	r, err := l.store.loadRun(id)
	if err != nil {
		return view{}, err
	}
	v := view{Run: r}
	if v.Turns, err = l.store.loadTurns(id); err != nil {
		return view{}, err
	}
	v.Refs = readable(v.Turns)
	v.Pictures = l.store.pictures(id, len(v.Turns))
	v.Comments, err = l.store.comments(id)
	return v, err
}

func (l *lab) running(id string) bool {
	cur := l.current()
	return cur != nil && cur.run.ID == id
}

func isHTTP(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}
