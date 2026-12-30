package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"holaclaw/internal/provider"
)

// The two places a run stops at in every turn.
const (
	stopAsk = "ask" // before the model is asked: what it is about to see
	stopAct = "act" // before its calls are run: what it decided
)

// What a person can do at a stop.
const (
	doStep  = "step"  // go on to the next stop
	doRun   = "run"   // go on to the end
	doAgain = "again" // ask the model the same thing again (act only)
	doUse   = "use"   // choose one of the model's answers (act only)
	doCalls = "calls" // answer in the model's place
)

// command is what a person answered a stop with. Stop is the id of the stop
// it answers: a second click must not answer the stop that comes next.
type command struct {
	Stop  int      `json:"stop"`
	Do    string   `json:"do"`
	Use   int      `json:"use"`
	Text  string   `json:"text"`
	Calls []callIn `json:"calls"`
}

// callIn is a tool call a person wrote.
type callIn struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

// waiting is a stop the run is at.
type waiting struct {
	ID   int    `json:"id"`
	Kind string `json:"kind"`
	Turn int    `json:"turn"`
}

var (
	errNotStopped = errors.New("the run is not at a stop")
	errOldStop    = errors.New("the run has moved on from that stop")
)

// gate stops a run and waits for a person.
type gate struct {
	clock  *clock
	notify func()

	mu    sync.Mutex
	step  bool // stop at the next stop
	n     int
	at    *waiting
	reply chan command
}

func newGate(c *clock, step bool, notify func()) *gate {
	return &gate{clock: c, step: step, notify: notify, reply: make(chan command, 1)}
}

// wait returns what to do at a stop: at once, unless the run is paused or
// goes step by step.
func (g *gate) wait(ctx context.Context, kind string, turn int) (command, error) {
	g.mu.Lock()
	if !g.step {
		g.mu.Unlock()
		return command{Do: doRun}, nil
	}
	g.n++
	g.at = &waiting{ID: g.n, Kind: kind, Turn: turn}
	g.mu.Unlock()

	g.clock.stop()
	defer g.clock.start()
	g.notify()
	select {
	case c := <-g.reply:
		return c, nil
	case <-ctx.Done():
		g.mu.Lock()
		g.at = nil
		g.mu.Unlock()
		return command{}, ctx.Err()
	}
}

// pause makes the run stop at its next stop.
func (g *gate) pause() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.step = true
}

// waiting is the stop the run is at, nil for none.
func (g *gate) waiting() *waiting {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.at == nil {
		return nil
	}
	w := *g.at
	return &w
}

// answer hands a person's command to the run. answers is how many answers the
// model has given to choose from.
func (g *gate) answer(c command, answers int) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case g.at == nil:
		return errNotStopped
	case g.at.ID != c.Stop:
		return errOldStop
	}
	switch c.Do {
	case doStep, doRun:
	case doAgain, doUse:
		if g.at.Kind != stopAct {
			return errors.New("the model has not answered yet")
		}
		if c.Do == doUse && (c.Use < 0 || c.Use >= answers) {
			return errors.New("there is no such answer")
		}
	case doCalls:
		if _, err := callsOf(c.Calls, 0); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown command %q", c.Do)
	}
	if c.Do == doRun {
		g.step = false
	}
	g.at = nil
	g.reply <- c // buffered: at was set, so nothing is in it
	return nil
}

// callsOf turns the calls a person wrote into the model's. The loop checks
// their names and arguments itself, as it does the model's.
func callsOf(in []callIn, turn int) ([]provider.ToolCall, error) {
	if len(in) == 0 {
		return nil, errors.New("at least one call is needed")
	}
	out := make([]provider.ToolCall, 0, len(in))
	for i, c := range in {
		if strings.TrimSpace(c.Name) == "" {
			return nil, errors.New("a call needs the name of a tool")
		}
		args := string(c.Args)
		if args == "" {
			args = "{}"
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(args), &obj); err != nil || obj == nil {
			return nil, fmt.Errorf("%s: the arguments must be a JSON object", c.Name)
		}
		out = append(out, provider.ToolCall{ID: fmt.Sprintf("lab_%d_%d", turn, i+1), Name: c.Name, Arguments: args})
	}
	return out, nil
}
