package main

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"holaclaw/internal/browser/proto"
	"holaclaw/internal/provider"
)

func TestPartsOf(t *testing.T) {
	got := partsOf(`request: the price

the page:
<<page>>
url: https://shop.example/
title: Shop: beans
dialogs: "Cookies"
modal: "Cookies" — only its controls can be used
elements:
  g1r1: combobox "Weight (g)" = "250g" (collapsed, opens a menu) — How much
    g1r2: option "" (selected)
  g1r3: textbox "Password" = (hidden)
  a line nobody expected
the page says:
  "Sold: out"
text:
url: not an address
elements:
(the page has more text than this)

<</page>>`)
	want := []Part{
		{Kind: "text", Text: "request: the price\n\nthe page:"},
		{
			Kind: "page", URL: "https://shop.example/", Title: "Shop: beans",
			Notes: []string{`dialogs: "Cookies"`, `modal: "Cookies" — only its controls can be used`},
			Elements: []Element{
				{Ref: "g1r1", Role: "combobox", Name: "Weight (g)", Value: "250g", Flags: []string{"collapsed", "opens a menu"}, About: "How much"},
				{Ref: "g1r2", Role: "option", Flags: []string{"selected"}, Depth: 1},
				{Ref: "g1r3", Role: "textbox", Name: "Password", Value: "(hidden)"},
			},
			Alerts: []string{"Sold: out"}, Text: "url: not an address\nelements:", More: true,
			Other: []string{"  a line nobody expected"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("parts =\n%+v\nwant\n%+v", got, want)
	}

	got = partsOf("click g1r1: done\nwhat changed:\n<<page>>\n  a dialog opened: \"x\"\n  1 elements appeared: link \"y\"\n\n<</page>>\n\na page you have left, its first lines kept:\n<<page>>\nurl: u\ntitle: t\nit began: Hi: there\n\n<</page>>")
	if len(got) != 4 || !reflect.DeepEqual(got[1].Changes, []string{`a dialog opened: "x"`, `1 elements appeared: link "y"`}) || got[3].Kind != "stub" || got[3].Text != "Hi: there" {
		t.Errorf("a move = %+v", got)
	}
	for in, kind := range map[string]string{
		"saved:\n<<page>>\nbill.pdf\n<</page>>":                                            "other",
		"bytes 0 to 9 of 12; `read` from 9 goes on:\n<<page>>\nurl: page's own\n<</page>>": "read",
	} {
		if got := partsOf(in); len(got) != 2 || got[1].Kind != kind || got[1].Text == "" {
			t.Errorf("partsOf(%q) = %+v", in, got)
		}
	}
	if got := partsOf("cut <<page>>\nnever closed"); len(got) != 1 || got[0].Text != "cut <<page>>\nnever closed" {
		t.Errorf("an open fence = %+v", got)
	}
}

// The lab keeps older runs, and the loop has written its pages in other words.
func TestPartsOfBothWordings(t *testing.T) {
	for _, s := range []string{
		"the page:\n<<page>>\nelements of the open dialog:\n  g1r1: button \"A\"\nelements of the rest of the page:\n  g1r2: button \"B\"\n(the page has 9 more elements than these)\ntext:\nhi\n(the page has more text than this)\n\n<</page>>",
		"the page:\n<<page>>\nshortlist of elements (2 of 11 on the page), those in the open dialog:\n  g1r1: button \"A\"\nthe rest of the shortlist, outside the dialog:\n  g1r2: button \"B\"\ntext (only part of the page):\nhi\n\n<</page>>",
	} {
		got := partsOf(s)
		if len(got) != 2 || len(got[1].Elements) != 2 || got[1].Text != "hi" || !got[1].More || len(got[1].Other) != 0 {
			t.Errorf("partsOf(%q) = %+v", s, got)
		}
	}
	untitled := pagePart("page", "shortlist of elements (1 of 1 on the page):\n  section (no title):\n    g1r1: button \"\"")
	if want := []Element{{Role: "section"}, {Ref: "g1r1", Role: "button", Depth: 1}}; !reflect.DeepEqual(untitled.Elements, want) {
		t.Errorf("a section with no title = %+v", untitled.Elements)
	}
	for _, s := range []string{"found 0 element(s) and 1 line(s) of text:\n<<page>>\ntext, each line with the place `read` starts it from:\n  [from 7] hi\n\n<</page>>",
		"found 0 element(s) and 1 line(s) of text:\n<<page>>\ntext matches, each with its position:\n  [position 7] hi\n\n<</page>>"} {
		if got := partsOf(s); len(got) != 2 || !reflect.DeepEqual(got[1].Lines, []Line{{From: 7, Text: "hi"}}) {
			t.Errorf("partsOf(%q) = %+v", s, got)
		}
	}
}

// shop is a page with something of everything the loop writes about one.
type shop struct {
	*fakeBrowser
	clicked bool
}

func (s *shop) Observe(context.Context, string, proto.ObserveRequest) (proto.Observation, error) {
	yes := true
	o := proto.Observation{
		URL: "https://shop.example/", Title: "Shop", Total: 40, Text: "Beans 14 EUR", Truncated: true,
		Dialogs: []string{"Cookies"}, Alerts: []string{"Welcome"},
		Candidates: []proto.Candidate{
			{Ref: "e1", Role: "combobox", Name: "Weight", Value: "250g", Expanded: &yes, Description: "How much"},
			{Ref: "e2", Role: "option", Name: "1 kg", In: "e1", Offscreen: true},
			{Ref: "e3", Role: "link", Name: "Beans"},
			{Ref: "e4", Role: "button", Name: "Buy", Section: "Dark beans 14 EUR", SectionID: "s1"},
		},
	}
	if s.clicked {
		o.URL, o.Title, o.Candidates = "https://shop.example/beans", "Beans", o.Candidates[:2]
	}
	return o, nil
}

func (s *shop) Act(ctx context.Context, agent string, a proto.Action) (proto.ActResult, error) {
	s.clicked = s.clicked || a.Kind == proto.ActClick
	return s.fakeBrowser.Act(ctx, agent, a)
}

// The parts are read back from what the loop writes, so this fails when it
// starts to write something another way.
func TestPartsOfTheRealLoop(t *testing.T) {
	first := says("find", `{"query":"beans"}`)
	first.ToolCalls = append(first.ToolCalls, says("read", `{}`).ToolCalls...)
	// Without a decision model the plan model is asked what the click commits.
	risk := &provider.Response{Text: `{"risk":"none"}`, Finish: provider.FinishStop}
	b := newBench(t, &scripted{resp: []*provider.Response{first, says("click", `{"ref":"e3"}`), risk, says("finish", `{"outcome":"done","answer":"14"}`)}})
	b.lab.side = &shop{fakeBrowser: b.web}
	b.ok("/api/runs", startIn{Request: "Price of the beans", URL: "https://shop.example/"})
	v := b.ended(1)

	kinds := map[string]Part{}
	for _, turn := range v.Turns {
		for _, m := range turn.Messages {
			for _, p := range m.Parts {
				if len(p.Other) > 0 || p.Kind == "other" {
					t.Errorf("not understood: %+v", p)
				}
				if p.Kind == "text" && strings.Contains(p.Text, "<<page>>") {
					t.Errorf("a fence was left in: %q", p.Text)
				}
				if _, ok := kinds[p.Kind]; !ok {
					kinds[p.Kind] = p
				}
			}
		}
	}
	p := kinds["page"]
	if len(p.Elements) != 5 || !reflect.DeepEqual(p.Elements[3], Element{Role: "section", Name: "Dark beans 14 EUR"}) || p.Elements[4].Depth != 1 || p.Elements[4].Ref == "" || p.Elements[1].Depth != 1 || p.Title != "Shop" || p.Text != "Beans 14 EUR" || !p.More || len(p.Notes) == 0 || len(p.Alerts) != 1 {
		t.Errorf("page = %+v", p)
	}
	if f := kinds["found"]; len(f.Elements) == 0 || len(f.Lines) == 0 {
		t.Errorf("found = %+v", f)
	}
	if kinds["read"].Text == "" || len(kinds["changes"].Changes) == 0 || kinds["stub"].URL != "https://shop.example/" {
		t.Errorf("kinds = %+v", kinds)
	}
	if e := v.Refs[p.Elements[2].Ref]; e.Name != "Beans" || e.Role != "link" {
		t.Errorf("refs = %+v", v.Refs)
	}
	if raw, err := b.lab.store.loadTurns(v.Run.ID); err != nil || raw[0].Messages[0].Parts != nil {
		t.Errorf("the parts were saved: %v", err)
	}
}
