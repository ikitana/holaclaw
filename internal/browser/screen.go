package browser

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"holaclaw/internal/browser/proto"
	"holaclaw/internal/provider"
)

// A page with no text is not a page the model can read: a direct image URL, a
// chart, a scanned menu is observed as a URL, a title and nothing else. So a
// model that can look at a picture reads it off a screenshot, and what it saw
// goes into the conversation next to the page, fenced like the page itself:
// the pixels are the page's, and a sentence painted into an image is data like
// any other.
//
// Nothing happens without a model that can look, which is what keeps this off
// every run that has no reader. One read per page: a click that comes back to
// the same picture does not pay for a second screenshot.

// thinTextBytes is how little text a page has to render before it is read off
// the screen.
const thinTextBytes = 80

// thinPage reports whether the page rendered too little text for the model to
// work on: what is left of it once the whitespace is discounted is shorter
// than thinTextBytes.
func thinPage(obs proto.Observation) bool {
	n := 0
	for _, f := range strings.Fields(obs.Text) {
		if n += len(f); n >= thinTextBytes {
			return false
		}
	}
	return true
}

// reader is the model that looks at the screenshot: the `vision` role when
// there is one, else the `chat` model when it takes image parts.
func (e *Executor) reader() (provider.Model, provider.Provider, bool) {
	switch {
	case e.o.Vision != nil:
		return e.o.VisionModel, e.o.Vision, true
	case e.o.ChatModel.Vision:
		return e.o.ChatModel, e.o.Chat, true
	}
	return provider.Model{}, nil, false
}

// screenNotFound is what the conversation is told when the screen showed
// nothing the request asks for, in fixed words.
const screenNotFound = "the screen shows nothing the request asks for"

// screenRead reads a thin page off a screenshot and returns what to add to the
// page as the model is shown it, "" when nothing was read: a page with text,
// no reader, a screenshot or a call that failed. A page already read gets what
// was read of it before, with no second screenshot. The result is
// page-derived: the caller fences it.
func (e *Executor) screenRead(ctx context.Context, r *run, obs proto.Observation) string {
	model, prov, ok := e.reader()
	if !ok || !isHTTPURL(obs.URL) || !thinPage(obs) {
		return ""
	}
	fp := fingerprintOf(obs)
	if r.screenedAt == fp {
		return r.screened
	}
	r.screenedAt, r.screened = fp, ""
	shot := e.shoot(ctx, r, ShotThin, obs, "")
	if shot == nil {
		e.log(r).Info("browser: the page could not be read off the screen")
		return ""
	}
	e.emitShot(ctx, r, shot, shotKept)
	// Only the request and the two page-derived values the agent is told
	// about anyway reach the text part: what is to be read is in the image.
	msg := "request: " + oneLine(r.task.Intent, 4000) + "\n\n" +
		fencePage("url: "+oneLine(obs.URL, 300)+"\ntitle: "+oneLine(obs.Title, proto.MaxNameBytes)+"\n")
	resp, err := e.chat(ctx, model, prov, screenSystem, screenReserve,
		provider.Message{Role: provider.RoleUser, Parts: []provider.Part{
			{Image: &provider.Image{MIME: "image/jpeg", Data: shot.data}},
			{Text: msg},
		}})
	if err != nil {
		e.log(r).Info("browser: the page could not be read off the screen")
		return ""
	}
	r.stats.GenerativeCall++
	r.stats.ScreenReads++
	r.count(resp.Usage)
	text := strings.TrimSpace(resp.Text)
	r.screened = screenNotFound
	if text != "" && !notFound(text) {
		r.screened = capAnswer(text, e.o.MaxAnswerBytes)
	}
	return r.screened
}

// notFoundAnswers are the ways the screen read says "the page does not show
// it". The prompt asks for the first one exactly; the second is what a model
// reading a Spanish page answers often enough to be worth knowing.
var notFoundAnswers = []string{"not found", "no encontrado"}

// notFound reports whether a screen read answered with the sentinel rather
// than with something off the page.
func notFound(answer string) bool { return sentinel(answer, notFoundAnswers) }

// sentinel reports whether an answer is one of the fixed words a prompt asks
// for, rather than something off the page. The comparison is made on the
// answer stripped of the punctuation and quotes a model wraps a short reply in.
//
// A model asked for one word often gives the word and explains itself as
// well, before it or after it: "not found. The page has no image URL…". Both
// are the sentinel. The explanation has to be joined to the sentinel by
// punctuation, which is what separates it from "not found in stock, but 12
// EUR online": an answer that happens to begin with the words. Words in the
// middle of a sentence are never the sentinel.
func sentinel(answer string, words []string) bool {
	s := strings.ToLower(strings.TrimSpace(answer))
	s = strings.Trim(s, ` .!,;:"'“”‘’`)
	s = strings.Join(strings.Fields(s), " ")
	for _, w := range words {
		switch {
		case s == w:
			return true
		case strings.HasPrefix(s, w):
			rest := strings.TrimLeft(s[len(w):], " ")
			if r, _ := utf8.DecodeRuneInString(rest); strings.ContainsRune(sentinelJoins, r) {
				return true
			}
		}
		if strings.HasSuffix(s, w) {
			before := strings.TrimRight(s[:len(s)-len(w)], " ")
			if r, _ := utf8.DecodeLastRuneInString(before); strings.ContainsRune(sentinelJoins, r) {
				return true
			}
		}
	}
	return false
}

// sentinelJoins are the marks an explanation is hung off a sentinel with.
const sentinelJoins = `.,:;!—–-…()`

// capAnswer cuts s to max bytes on a rune boundary.
func capAnswer(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// lookAnswerBytes caps what look returns: a short answer, not a description of
// the screen.
const lookAnswerBytes = 1 << 10

// lookNotShown is what look returns when the screen does not show what was
// asked, in fixed words.
const lookNotShown = "the screen does not show it"

// lookCut goes before the answer about an element that is larger than the
// screen.
const lookCut = "only part of the element fits on the screen: scroll, and look at it again for the rest.\n"

// look is the look tool: the model's question about what the screen shows,
// answered off a screenshot by the reader. Only the answer comes back, never
// the image, and it is page content: fenced, and bound to the page it was
// asked on. With a ref the screenshot is of that element alone, enlarged. The
// calls after a look are not run: what they do depends on its answer. A
// screenshot or a reader call that failed fails the call, and the run goes on.
func (e *Executor) look(ctx context.Context, r *run, c *conv, cur *proto.Observation, question, ref string, out callOut) (callOut, error) {
	question = capAnswer(oneLine(question, 500), 500)
	if question == "" {
		out.text, out.stop = "failed: look needs a question", stopFailed
		return out, nil
	}
	// The screenshot is of the page as it is, which a person handing the
	// browser back or a page going on by itself may have changed. Ranked by
	// the question's words, as a find's read is, so the page the model holds
	// stays the one it was shown. A question of short words alone, "is it
	// on?", ranks by those.
	hints := hintsOf(question)
	if len(hints) == 0 {
		hints = strings.Fields(strings.ToLower(question))
		hints = hints[:min(len(hints), 8)]
	}
	obs, err := e.observeOnce(ctx, r, hints, "", 0)
	if ended(err) {
		res := r.result(OutcomeFailed, notesTime)
		out.end = &res
		return out, nil
	}
	if err != nil {
		return out, fmt.Errorf("browser: observe: %w", err)
	}
	if obs.URL != cur.URL {
		return e.elsewhere(ctx, r, cur, "not looked at", out)
	}
	*cur = obs
	// What the reader is told the screenshot is of: the element alone.
	element := ""
	if ref != "" {
		got, why, err := e.resolve(ctx, r, c, cur, ref)
		if ended(err) {
			res := r.result(OutcomeFailed, notesTime)
			out.end = &res
			return out, nil
		}
		if err != nil {
			return out, fmt.Errorf("browser: observe: %w", err)
		}
		if got == "" {
			out.text, out.stop = "failed: "+why, stopFailed
			return out, nil
		}
		ref, obs = got, *cur
		el, _ := candidateByRef(obs.Candidates, ref)
		element = el.Role + " " + quote(el.Name) + "\n"
		out.traced.Target = moveTarget(Move{Ref: ref}, obs)
	}
	model, prov, _ := e.reader()
	shot := e.shoot(ctx, r, ShotLook, obs, ref)
	if ref != "" {
		// The browser scrolled to the element, and what is on the screen goes
		// first on the shortlist: the next move is compared with the page as
		// it is now, or it would be told of changes it did not make.
		// A look is no move: one after another is not going in circles.
		fps, at := r.track.fps, r.track.at
		next, err := e.reobserve(ctx, r, "", 0)
		if ended(err) {
			res := r.result(OutcomeFailed, notesTime)
			out.end = &res
			return out, nil
		}
		if err != nil {
			return out, err
		}
		if next.URL == obs.URL {
			r.track.fps, r.track.at = fps, at
		}
		*cur, out.changed = next, next.URL != obs.URL
	}
	if shot == nil {
		e.log(r).Info("browser: the screen could not be photographed to look at it")
		out.text, out.stop = "failed: the screen could not be photographed", stopFailed
		return out, nil
	}
	e.emitShot(ctx, r, shot, shotKept)
	// The question alone, without the request: the reader answers it and
	// nothing else.
	switch {
	case element != "" && shot.cut:
		element = "the screenshot shows only a part of: " + element
	case element != "":
		element = "the screenshot shows only: " + element
	}
	msg := "question: " + question + "\n\n" +
		fencePage("url: "+oneLine(obs.URL, 300)+"\ntitle: "+oneLine(obs.Title, proto.MaxNameBytes)+"\n"+element)
	// A reader that hangs costs the call, not the run.
	cctx, cancel := context.WithTimeout(ctx, e.o.PlanTimeout)
	defer cancel()
	resp, err := e.chat(cctx, model, prov, lookSystem, screenReserve,
		provider.Message{Role: provider.RoleUser, Parts: []provider.Part{
			{Image: &provider.Image{MIME: "image/jpeg", Data: shot.data}},
			{Text: msg},
		}})
	if err != nil {
		if ctx.Err() != nil {
			res := r.result(OutcomeFailed, notesTime)
			out.end = &res
			return out, nil
		}
		e.log(r).Info("browser: the screen could not be looked at")
		out.text, out.stop = "failed: the screen could not be looked at", stopFailed
		return out, nil
	}
	r.stats.GenerativeCall++
	r.count(resp.Usage)
	out.pageBound, out.stop = true, stopLooked
	text := strings.TrimSpace(resp.Text)
	if text == "" || notFound(text) {
		out.text = lookNotShown
	} else {
		out.text = "the screen shows:\n" + fencePage(capAnswer(text, lookAnswerBytes))
	}
	if shot.cut {
		out.text = lookCut + out.text
	}
	return out, nil
}
