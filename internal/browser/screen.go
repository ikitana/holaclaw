package browser

import (
	"context"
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
	shot := e.shoot(ctx, r, ShotThin, obs)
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
